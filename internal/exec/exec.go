package exec

import (
	"context"
	"database/sql/driver"
	"errors"
	"io"
	"log"
	"strconv"
	"strings"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
	"github.com/LeanFoundry/pqlite/internal/rewrite"
	"github.com/LeanFoundry/pqlite/internal/sqlitex"
	"github.com/LeanFoundry/pqlite/internal/wire"
)

// Run executes the steps of p on x.Conn and sends the rows of the ExecSQL steps that return rows to
// out, as ExecutePlan (execMain.c:1676) does through printtup. The tag follows Plan.Tag
// (BuildQueryCompletionString, cmdtag.c:121): "INSERT 0 n", "UPDATE n" and "DELETE n" for the n rows that
// the Counts steps changed (the rows sent, for a step that returns rows), else "SELECT n" for the n rows
// sent. names is for the reg* columns; it may be nil.
//
// R21: Conn.Data holds x.Fn while the steps run, which the pgi, pgv and pga callbacks read, and is
// nil on every return, a panic too, so that no later statement finds this one's context.
//
// x.Ctx reaches SQLite: when it ends, the statement stops with 57014 (or the cause the context
// carries). A temporary table of a Materialize step is dropped before Run returns.
func Run(x *rewrite.ExecCtx, p *rewrite.Plan, out wire.Results, names Namer) (tag string, err error) {
	saved := x.Conn.Data
	x.Conn.Data = x.Fn
	if x.Fn != nil {
		x.Fn.Cancel = x.Conn.CancelErr // pg_sleep polls it
	}
	defer func() { x.Conn.Data = saved }()
	r := &run{x: x, p: p, out: out, names: names}
	defer func() {
		err = r.keepSpool(err)
		if derr := r.dropTemps(); err == nil {
			err = derr
		}
	}()
	for _, s := range p.Steps {
		if err := r.step(s); err != nil {
			return "", err
		}
	}
	if p.Tag == "INSERT" || p.Tag == "UPDATE" || p.Tag == "DELETE" {
		return Tag(p.Tag, r.counted), nil
	}
	return Tag(p.Tag, r.sent), nil
}

// Send sends the rows that a statement has returned, kept in res by something other than Run (dml.Driven), as Run
// would have, and returns the command tag: the description of the RETURNING list if the plan has one, a DataRow for
// each row and the count res.N.
func Send(x *rewrite.ExecCtx, p *rewrite.Plan, res Result, out wire.Results, names Namer) (string, error) {
	if len(p.Result) > 0 {
		var env *pgtypes.Env
		if x.Fn != nil {
			env = x.Fn.Env
		}
		enc, err := newEncoder(x.Ctx, p.Result, env, names, x.Formats)
		if err != nil {
			return "", err
		}
		out.RowDescription(RowDescription(p.Result))
		dest := make([]driver.Value, len(p.Result))
		for _, row := range res.Rows {
			for i, v := range row {
				dest[i] = v
			}
			values, err := enc.row(dest)
			if err != nil {
				return "", err
			}
			if err := out.DataRow(values); err != nil {
				return "", err
			}
		}
	}
	return Tag(p.Tag, res.N), nil
}

// Result is what Collect gathered: the rows that the plan returned, as the Datums that SQLite holds, and N, the
// number of rows that it returned or, for an INSERT, UPDATE or DELETE without RETURNING, changed.
type Result struct {
	Rows [][]pgtypes.Datum
	N    int64
}

// First is the first row of r, nil if it has none.
func (r Result) First() []pgtypes.Datum {
	if len(r.Rows) == 0 {
		return nil
	}
	return r.Rows[0]
}

// Row runs p, the plan of a SELECT that has no FROM, on x.Conn and returns the first row that it gives as the
// Datums that SQLite holds, which the parameters of another plan take. It is what EXECUTE does to evaluate the
// expressions of its arguments (EvaluateParams, prepare.c:360).
func Row(x *rewrite.ExecCtx, p *rewrite.Plan) (row []pgtypes.Datum, err error) {
	res, err := Collect(x, p, 1)
	return res.First(), err
}

// Collect runs p on x.Conn like Row and keeps the first limit rows that it gives (all of them if limit is 0, and it
// stops reading after them with x.Early), which the caller reads once the statement has ended: nothing else may run on the connection while one is open.
func Collect(x *rewrite.ExecCtx, p *rewrite.Plan, limit int) (res Result, err error) {
	saved := x.Conn.Data
	x.Conn.Data = x.Fn
	if x.Fn != nil {
		x.Fn.Cancel = x.Conn.CancelErr // pg_sleep polls it
	}
	defer func() { x.Conn.Data = saved }()
	r := &run{x: x, p: p}
	defer func() {
		err = r.keepSpool(err)
		if derr := r.dropTemps(); err == nil {
			err = derr
		}
	}()
	var sent, held int64
	if x.Account && x.Fn != nil {
		// The rows are the caller's once Collect returns; what it counts is the growth while it reads.
		defer func() { x.Fn.Mem.Release(held) }()
	}
	for _, s := range p.Steps {
		q, ok := s.(rewrite.ExecSQL)
		if !ok || !q.Returns {
			if err := r.step(s); err != nil {
				return Result{}, err
			}
			continue
		}
		err := r.rows(q, nil, func(dest []driver.Value) error {
			sent++
			if limit > 0 && len(res.Rows) >= limit {
				return nil
			}
			if x.Account && x.Fn != nil {
				n := RowBytes(dest)
				if err := x.Fn.Mem.Reserve(n); err != nil {
					return err
				}
				held += n
			}
			res.Rows = append(res.Rows, copyRow(dest[:len(dest)-q.Hidden]))
			if x.Early && len(res.Rows) == limit {
				return errEnough
			}
			return nil
		})
		if err != nil && err != errEnough {
			return Result{}, err
		}
	}
	res.N = r.counted
	if sent > 0 {
		res.N = sent
	}
	return res, nil
}

// RowBytes is about what a row holds in Go, which statement_mem counts.
func RowBytes[T any](row []T) int64 {
	n := int64(24 + 16*len(row))
	for _, v := range row {
		switch v := any(v).(type) {
		case string:
			n += int64(len(v))
		case []byte:
			n += int64(len(v))
		}
	}
	return n
}

// errEnough ends the reading of a query that Collect has the rows of that it wants (ExecCtx.Early).
var errEnough = errors.New("enough rows")

// SpoolRows is the error of a statement whose Spool table, or the tables of its user functions, were read by the
// statement that failed on a constraint: the rows of the tables, which the rollback of the statement takes away, for the
// replay that diagnoses the failure.
type SpoolRows struct {
	Tables []KeptTable
	Err    error
}

// KeptTable is the name of a temporary table, its number of columns and its rows.
type KeptTable struct {
	Name  string
	NCols int
	Rows  [][]pgtypes.Datum
}

func (e *SpoolRows) Error() string { return e.Err.Error() }
func (e *SpoolRows) Unwrap() error { return e.Err }

// TakeSpool splits an error that SpoolRows wraps into the rows and the error. Any other error comes back as it is.
func TakeSpool(err error) (*SpoolRows, error) {
	if sr, ok := err.(*SpoolRows); ok {
		return sr, sr.Err
	}
	return nil, err
}

// keepSpool wraps a constraint error of a statement that has a replay of the rows of a Spool, or of the tables of
// its user functions, in them, if the caller asked (ExecCtx.KeepSpool), before the temporary tables are dropped.
func (r *run) keepSpool(err error) error {
	var ce *sqlitex.ConstraintError
	if err == nil || !r.x.KeepSpool || r.p.Replay == nil || !errors.As(err, &ce) {
		return err
	}
	tables := r.p.Replay.Temps
	if r.p.Replay.Spool != "" {
		tables = append([]rewrite.TempTable{{Name: r.p.Replay.Spool, NCols: r.p.Replay.SpoolCols}}, tables...)
	}
	if len(tables) == 0 {
		return err
	}
	sr := &SpoolRows{Err: err}
	for _, t := range tables {
		kept := KeptTable{Name: t.Name, NCols: t.NCols}
		read := rewrite.ExecSQL{SQL: "SELECT * FROM temp." + t.Name + " ORDER BY rowid"}
		if r.rows(read, nil, func(dest []driver.Value) error {
			kept.Rows = append(kept.Rows, copyRow(dest))
			return nil
		}) != nil {
			return err
		}
		sr.Tables = append(sr.Tables, kept)
	}
	return sr
}

// Tag is the command tag of a plan whose Plan.Tag is planTag and that handled n rows: "INSERT 0 n", "UPDATE n",
// "DELETE n" and "MERGE n", else "SELECT n".
func Tag(planTag string, n int64) string {
	switch planTag {
	case "INSERT":
		return "INSERT 0 " + strconv.FormatInt(n, 10)
	case "UPDATE", "DELETE", "MERGE":
		return planTag + " " + strconv.FormatInt(n, 10)
	}
	return "SELECT " + strconv.FormatInt(n, 10)
}

// run is the state of one call of Run.
type run struct {
	x     *rewrite.ExecCtx
	p     *rewrite.Plan
	out   wire.Results
	names Namer
	temps []string // names of the temporary tables to drop, in creation order
	sent  int64    // DataRows sent

	counted int64 // rows of the Counts steps, for the tag of INSERT, UPDATE and DELETE
}

func (r *run) step(s rewrite.Step) error {
	switch s := s.(type) {
	case rewrite.ExecSQL:
		if s.Returns {
			return r.returnRows(s)
		}
		args, err := r.args(s.Args)
		if err != nil {
			return err
		}
		n, err := r.x.Conn.Exec(r.x.Ctx, s.SQL, args...)
		if s.Counts {
			r.counted += n
		}
		return r.fail(s.SQL, err)
	case rewrite.Spool:
		return r.spool(s)
	case rewrite.FuncScan:
		return r.funcScan(s)
	case rewrite.Materialize:
		args, err := r.args(s.Args)
		if err != nil {
			return err
		}
		if s.Create != "" {
			if _, err = r.x.Conn.Exec(r.x.Ctx, s.Create); err != nil {
				return r.fail(s.Create, err)
			}
			r.temps = append(r.temps, s.Into)
			sql := "INSERT INTO temp." + s.Into + " " + s.SQL
			if _, err = r.x.Conn.Exec(r.x.Ctx, sql, args...); err != nil {
				return r.fail(sql, err)
			}
			for _, sql := range s.Indexes {
				if _, err = r.x.Conn.Exec(r.x.Ctx, sql); err != nil {
					return r.fail(sql, err)
				}
			}
			return nil
		}
		if s.Cols != "" {
			sql := "CREATE TEMP TABLE " + s.Into + " (" + s.Cols + ")"
			if _, err = r.x.Conn.Exec(r.x.Ctx, sql); err != nil {
				return r.fail(sql, err)
			}
			r.temps = append(r.temps, s.Into)
			sql = "INSERT OR IGNORE INTO temp." + s.Into + " " + s.SQL
			_, err = r.x.Conn.Exec(r.x.Ctx, sql, args...)
			return r.fail(sql, err)
		}
		sql := "CREATE TEMP TABLE " + s.Into + " AS " + s.SQL
		if _, err = r.x.Conn.Exec(r.x.Ctx, sql, args...); err != nil {
			return r.fail(sql, err)
		}
		r.temps = append(r.temps, s.Into)
		return nil
	case rewrite.RowLoop:
		// One row slice for every row: Each must not keep it (plan.go, RowLoop).
		var row []pgtypes.Datum
		return r.rows(s.Source, nil, func(dest []driver.Value) error {
			if row == nil {
				row = make([]pgtypes.Datum, len(dest))
			}
			for i, v := range dest {
				row[i] = v
			}
			return s.Each(r.x, row)
		})
	case rewrite.PartRun:
		return r.partRun(s.Part)
	case rewrite.PartEnd:
		if r.x.Parts == nil {
			return nil // partRun has refused
		}
		return r.x.Parts.End(r.x, s.Part)
	case rewrite.GoStep:
		return s.Run(r.x)
	}
	return pgerr.New(pgerr.InternalError, "unknown plan step %T", s)
}

// spool makes the table of s and fills it with the rows of its source, one INSERT per row. The statement of the source
// does its changes in its first step, and SQLite keeps the rows of its RETURNING, so the inserts run beside it.
func (r *run) spool(s rewrite.Spool) error {
	insert, err := r.spoolTable(s.Into, s.NCols)
	if err != nil {
		return err
	}
	return r.rows(s.Source, nil, func(dest []driver.Value) error {
		_, err := r.x.Conn.Exec(r.x.Ctx, insert, dest...)
		return r.fail(insert, err)
	})
}

// funcScan makes the table of s and fills it with the rows of the function. The rows are held in Go, counted against
// statement_mem, until the function returns: a block of the function that rolls back to its savepoint takes back what
// was written to the table, but not the rows it gave. The arguments are read to the end before the function runs,
// which has statements of its own.
func (r *run) funcScan(s rewrite.FuncScan) error {
	if r.x.Fn == nil || r.x.Fn.UserSet == nil {
		return pgerr.New(pgerr.InternalError, "no active statement context for user function %d", s.Func)
	}
	var args []pgtypes.Datum
	if s.Select != "" {
		if err := r.rows(rewrite.ExecSQL{SQL: s.Select, Args: s.Args}, nil, func(dest []driver.Value) error {
			args = copyRow(dest)
			return nil
		}); err != nil {
			return err
		}
	}
	var held [][]driver.Value
	var size int64
	defer func() { r.x.Fn.Mem.Release(size) }()
	wrote, err := r.x.Fn.UserSet(s.Func, args, func(row []pgtypes.Datum) error {
		dest := make([]driver.Value, len(row))
		n := int64(24 + 16*len(row))
		for i, d := range row {
			v, err := value(d)
			if err != nil {
				return err
			}
			dest[i] = v
			switch v := v.(type) {
			case string:
				n += int64(len(v))
			case []byte:
				n += int64(len(v))
			}
		}
		if err := r.x.Fn.Mem.Reserve(n); err != nil {
			return err
		}
		size += n
		held = append(held, dest)
		return nil
	})
	if err != nil {
		return err
	}
	if wrote && s.Reads {
		return pgerr.Unsupported("a user function in FROM that writes, in a statement that reads a table,")
	}
	cols := make([]string, s.NCols)
	marks := make([]string, s.NCols)
	for i := range cols {
		cols[i], marks[i] = "c"+strconv.Itoa(i+1), "?"
	}
	sql := "CREATE TEMP TABLE " + s.Into + " (" + strings.Join(cols, ", ") + ")"
	if _, err := r.x.Conn.Exec(r.x.Ctx, sql); err != nil {
		return r.fail(sql, err)
	}
	r.temps = append(r.temps, s.Into)
	insert := "INSERT INTO temp." + s.Into + " VALUES (" + strings.Join(marks, ", ") + ")"
	for _, dest := range held {
		if _, err := r.x.Conn.Exec(r.x.Ctx, insert, dest...); err != nil {
			return r.fail(insert, err)
		}
	}
	return nil
}

// spoolTable makes the table into of ncols untyped columns, c1 to c<ncols>, and returns the INSERT of a row of it.
func (r *run) spoolTable(into string, ncols int) (string, error) {
	cols := make([]string, ncols)
	marks := make([]string, ncols)
	for i := range cols {
		cols[i], marks[i] = "c"+strconv.Itoa(i+1), "?"
	}
	sql := "CREATE TEMP TABLE " + into + " (" + strings.Join(cols, ", ") + ")"
	if _, err := r.x.Conn.Exec(r.x.Ctx, sql); err != nil {
		return "", r.fail(sql, err)
	}
	r.temps = append(r.temps, into)
	return "INSERT INTO temp." + into + " VALUES (" + strings.Join(marks, ", ") + ")", nil
}

// partRun runs a WITH item that fires triggers (rewrite.PartRun), whose rows the caller's PartRunner gives, and spools
// the rows of its RETURNING list as spool does.
func (r *run) partRun(p *rewrite.DrivenPart) error {
	if r.x.Parts == nil {
		return pgerr.Unsupported("a trigger on a table that a WITH item changes")
	}
	var insert string
	if p.Into != "" {
		var err error
		if insert, err = r.spoolTable(p.Into, len(p.Plan.Result)); err != nil {
			return err
		}
	}
	rows, err := r.x.Parts.Run(r.x, p)
	if err != nil {
		return err
	}
	dest := make([]driver.Value, len(p.Plan.Result))
	for _, row := range rows {
		if insert == "" {
			break
		}
		for i, v := range row {
			dest[i] = v
		}
		if _, err := r.x.Conn.Exec(r.x.Ctx, insert, dest...); err != nil {
			return r.fail(insert, err)
		}
	}
	return nil
}

// returnRows runs an ExecSQL step whose rows go to the client: RowDescription from Plan.Result, then a
// DataRow per row. The columns come from len(Plan.Result), not from SQLite: an empty target list runs
// SELECT NULL and sends zero-column rows (R24). The description goes first, before the statement is
// prepared, as PostgreSQL sends it when the executor starts (ExecutorStart, execMain.c:351, then
// printtup_startup, printtup.c:136): the statement can fail on its first row, which the driver steps
// inside Conn.Query. SQL that does not prepare is a bug of the rewriter (rule 7); the client then gets
// the description and the error. A Counts step is DML: PostgreSQL runs it to the end before it sends
// anything (FillPortalStore, pquery.c:764), and SQLite does its work in the first step, which Conn.Query
// takes, so its description goes after Query and a statement that fails sends the error alone.
func (r *run) returnRows(s rewrite.ExecSQL) error {
	var env *pgtypes.Env
	if r.x.Fn != nil {
		env = r.x.Fn.Env
	}
	var enc *encoder
	if r.x.Tap == nil {
		var err error
		if enc, err = newEncoder(r.x.Ctx, r.p.Result, env, r.names, r.x.Formats); err != nil {
			return err
		}
	}
	describe := func() { r.out.RowDescription(RowDescription(r.p.Result)) }
	if !s.Counts {
		describe()
		describe = nil
	}
	return r.rows(s, describe, func(dest []driver.Value) error {
		if s.Hidden > 0 {
			// The rowids of the rows that the statement locks: the session takes the locks, and the client does not see them.
			vis := len(dest) - s.Hidden
			if r.x.LockRow != nil {
				if err := r.x.LockRow(r.p.RowLocks, dest[vis:]); err != nil {
					return err
				}
			}
			dest = dest[:vis]
		}
		if r.x.Tap != nil {
			r.sent++
			return r.x.Tap(dest[:len(r.p.Result)])
		}
		values, err := enc.row(dest)
		if err != nil {
			return r.fail(s.SQL, err)
		}
		r.sent++
		if s.Counts {
			r.counted++
		}
		return r.out.DataRow(values)
	})
}

// rows runs s and calls each with every row. dest is the same slice for every row. An error of each is
// returned as it is; the errors of SQLite go through fail. started, if not nil, runs once the statement has
// been prepared and stepped to its first row.
func (r *run) rows(s rewrite.ExecSQL, started func(), each func(dest []driver.Value) error) (err error) {
	args, err := r.args(s.Args)
	if err != nil {
		return err
	}
	rows, err := r.x.Conn.Query(r.x.Ctx, s.SQL, args...)
	if err != nil {
		return r.fail(s.SQL, err)
	}
	if started != nil {
		started()
	}
	defer func() {
		if cerr := rows.Close(); err == nil {
			err = r.fail(s.SQL, cerr)
		}
	}()
	dest := make([]driver.Value, len(rows.Columns()))
	for {
		if err := rows.Next(dest); err != nil {
			if err == io.EOF {
				return nil
			}
			return r.fail(s.SQL, err)
		}
		if err := each(dest); err != nil {
			return err
		}
	}
}

// args returns the values of the parameters that refs name.
func (r *run) args(refs []rewrite.ArgRef) ([]driver.Value, error) { return Args(r.x.Params, refs) }

// Args returns the values of the parameters that refs name, for SQLite, out of params, the values of $1, $2 and so on.
func Args(params []pgtypes.Datum, refs []rewrite.ArgRef) ([]driver.Value, error) {
	args := make([]driver.Value, len(refs))
	for i, ref := range refs {
		if ref.Param < 1 || ref.Param > len(params) {
			return nil, pgerr.New(pgerr.InternalError, "parameter $%d of %d", ref.Param, len(params))
		}
		v, err := value(params[ref.Param-1])
		if err != nil {
			return nil, err
		}
		args[i] = v
	}
	return args, nil
}

// fail maps an error of SQLite, or of the encoder, to a *pgerr.Error; a *sqlitex.ConstraintError passes
// unchanged, for the caller that diagnoses it. Rule 7: XX000, a limit of SQLite and a function that it cannot rely on
// mean that the SQL the rewriter emitted is wrong, and the log gets the statement, which the client does not see. A nil error stays nil.
func (r *run) fail(sql string, err error) error {
	if err == nil {
		return nil
	}
	if ce, ok := err.(*sqlitex.ConstraintError); ok {
		return ce
	}
	pe := sqlitex.MapError(err)
	if sqlitex.EmittedSQLFault(pe) {
		log.Printf("pqlite: emitted SQL failed: %s: %v", sql, pe)
	}
	return pe
}

// dropTemps drops the temporary tables of the Materialize steps, whatever happened to the statement:
// a cancelled context must not keep the drop from running.
func (r *run) dropTemps() error {
	var first error
	ctx := context.WithoutCancel(r.x.Ctx)
	for _, name := range r.temps {
		sql := "DROP TABLE IF EXISTS temp." + name
		if _, err := r.x.Conn.Exec(ctx, sql); err != nil && first == nil {
			first = r.fail(sql, err)
		}
	}
	r.temps = nil
	return first
}
