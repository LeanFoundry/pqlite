package session

import (
	"context"
	"errors"
	"io"
	"os"
	"strconv"

	"github.com/LeanFoundry/pqlite/internal/advlock"
	"github.com/LeanFoundry/pqlite/internal/catalog"
	copycodec "github.com/LeanFoundry/pqlite/internal/copy"
	"github.com/LeanFoundry/pqlite/internal/dml"
	"github.com/LeanFoundry/pqlite/internal/exec"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
	"github.com/LeanFoundry/pqlite/internal/rewrite"
	"github.com/LeanFoundry/pqlite/internal/sqlitex"
	"github.com/LeanFoundry/pqlite/internal/wire"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

const (
	copyBatchRows  = 500     // rows of one INSERT (D2)
	copyMaxVars    = 32766   // SQLITE_MAX_VARIABLE_NUMBER of the driver, which sqlitex does not lower (U1)
	copyBatchBytes = 1 << 20 // bytes of field text that make a batch run before it has copyBatchRows rows (D9)
	copyKeepLine   = 101     // bytes of a line kept for CONTEXT: one more than the 100 that Clip shows
)

// copyFrom is COPY table [(columns)] FROM STDIN or a file (DoCopy, copy.c:62, and BeginCopyFrom and CopyFrom,
// copyfrom.c). The checks of DoCopy and BeginCopyFrom come first, in PostgreSQL's order, and a plan that needs the writer
// returns errNeedWriter before anything is sent or read. The relation kind is refused only after the source has
// opened (CopyFrom, copyfrom.c:805), so that STDIN has sent CopyInResponse by then.
func (s *Session) copyFrom(ctx context.Context, st stmt, n *nodes.CopyStmt, w wire.Results) (tag string, err error) {
	err = s.withSnapshot(ctx, func(x *stmtEnv) error {
		x.fctx.Sink = s.noticeTo(w) // the warnings of a function that a default calls
		relid, cl, err := s.copyRelation(ctx, x, n.Relation)
		if err != nil {
			return err
		}
		attrs, err := s.copyColumns(ctx, x, relid, cl, n.Attlist)
		if err != nil {
			return err
		}
		if err := s.refuseReadOnly("COPY FROM"); err != nil {
			return err
		}
		opts, err := copyOptions(st.sql, n)
		if err != nil {
			return err
		}
		kindErr := copyIntoKind(cl)
		var c *copyIn
		if kindErr == nil {
			if len(attrs) == 0 {
				return pgerr.Unsupported("COPY into a table without columns")
			}
			if s.write == nil {
				return errNeedWriter
			}
			if c, err = s.newCopyIn(ctx, x, st, n, cl, attrs, opts, w); err != nil {
				return err
			}
		}
		src, err := openCopySource(ctx, n, w, len(attrs))
		if err != nil {
			return err
		}
		defer src.close()
		if kindErr != nil {
			return kindErr
		}
		c.src = src
		if err := c.run(); err != nil {
			return err
		}
		tag = "COPY " + strconv.FormatInt(c.total, 10)
		return nil
	})
	return tag, err
}

// copyIntoKind is the check of CopyFrom (copyfrom.c:805) on the kind of the target.
func copyIntoKind(cl *catalog.Class) error {
	switch cl.Kind {
	case 'r', 'p':
		return nil
	case 'v':
		e := pgerr.New(pgerr.WrongObjectType, `cannot copy to view "%s"`, cl.Name)
		e.Hint = "To enable copying to a view, provide an INSTEAD OF INSERT trigger."
		return e
	case 'm':
		return pgerr.New(pgerr.WrongObjectType, `cannot copy to materialized view "%s"`, cl.Name)
	case 'S':
		return pgerr.New(pgerr.WrongObjectType, `cannot copy to sequence "%s"`, cl.Name)
	}
	return pgerr.New(pgerr.WrongObjectType, `cannot copy to non-table relation "%s"`, cl.Name)
}

// copySource is where the data of COPY FROM comes from: the messages of the client, or a file.
type copySource struct {
	ctx context.Context
	cr  wire.CopyReader // STDIN
	f   *os.File
	buf []byte
}

// openCopySource opens the source of COPY FROM, as BeginCopyFrom does (copyfrom.c:1840-1900): STDIN sends
// CopyInResponse for ncols columns; a file is opened for reading and may be a relative path, which is relative
// to the working directory of the server.
func openCopySource(ctx context.Context, n *nodes.CopyStmt, w wire.Results, ncols int) (*copySource, error) {
	switch {
	case n.IsProgram:
		return nil, pgerr.Unsupported("COPY PROGRAM")
	case n.Filename == "":
		cp, ok := copier(w)
		if !ok {
			return nil, pgerr.New(pgerr.FeatureNotSupported, "COPY from STDIN is not available on this connection")
		}
		cr, err := cp.CopyIn(ncols)
		if err != nil {
			return nil, err
		}
		return &copySource{ctx: ctx, cr: cr}, nil
	}
	f, err := os.Open(n.Filename)
	if err != nil {
		e := fileError(err, `could not open file "%s" for reading`, n.Filename)
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, os.ErrPermission) {
			e.Hint = "COPY FROM instructs the PostgreSQL server process to read a file. You may want a client-side facility such as psql's \\copy."
		}
		return nil, e
	}
	fi, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, fileError(err, `could not stat file "%s"`, n.Filename)
	}
	if fi.IsDir() {
		f.Close()
		return nil, pgerr.New(pgerr.WrongObjectType, `"%s" is a directory`, n.Filename)
	}
	return &copySource{ctx: ctx, f: f, buf: make([]byte, 64<<10)}, nil
}

func (c *copySource) close() {
	if c.f != nil {
		c.f.Close()
	}
}

// next returns the next piece of the data, valid until the next call, or io.EOF at the end. The error of a
// client that has ended the COPY or a context that has ended is returned as it is.
func (c *copySource) next() ([]byte, error) {
	if c.cr != nil {
		return c.cr.Next(c.ctx)
	}
	for {
		if err := c.ctx.Err(); err != nil {
			return nil, context.Cause(c.ctx)
		}
		n, err := c.f.Read(c.buf)
		switch {
		case n > 0:
			return c.buf[:n], nil
		case err == io.EOF:
			return nil, io.EOF
		case err != nil:
			return nil, fileError(err, "could not read from COPY file")
		}
	}
}

// copyCol is a column that COPY FROM fills: the input function of its type and its type modifier (D5).
type copyCol struct {
	name   string
	typ    pgtypes.Type
	typmod int32
}

// copyLine is what a row of the batch remembers of its line: the number and the start of it, which the
// CONTEXT of an error shows.
type copyLine struct {
	no   uint64
	text []byte
}

// copyIn is a COPY FROM that is running: the lines are cut from the data, the fields converted and kept as the
// parameters of an INSERT of copyBatchRows rows (planN), or of one row (plan1) for the rest of the rows and for
// finding the error of a batch that failed (D1-D3).
type copyIn struct {
	s     *Session
	ctx   context.Context
	x     *stmtEnv
	w     wire.Results
	src   *copySource
	rel   string
	cols  []copyCol
	names []string
	opts  *copycodec.Options
	plan1 *rewrite.Plan
	// drv is what the triggers of the table need of the COPY, nil if none fires for the INSERT: its statement triggers
	// fire once, around all the lines, and its row triggers for each line (run), where plan1 has no row by row form. rowPlan is
	// the plan of one line, which dml.Driven runs.
	drv     *rewrite.Driven
	rowPlan *rewrite.Plan
	driven  *dml.Run
	single  bool // BEFORE ROW triggers keep PostgreSQL from inserting in batches: a unique violation has the line itself
	planN   *rewrite.Plan
	nrows   int // the rows of planN
	mk      func(rows int) (*rewrite.Plan, error)
	planK   *rewrite.Plan // the plan of the last batch of another size, which a COPY has at its end
	rowsK   int

	rd    copycodec.Reader
	split *copycodec.Splitter
	eof   bool // the source has ended

	params []pgtypes.Datum // len(cols) values for each row of the batch, nil for NULL
	lines  []copyLine      // a line for each row of the batch
	bytes  int             // field bytes of the batch
	held   int64           // what the statement accountant has for the data that the reader holds
	batch  int64           // and for the batch
	total  int64           // rows inserted

	send      func(*pgerr.Error) // the warnings of the functions that the rows call go to the client
	buffering bool               // a batch is running: its warnings wait in kept, for diagnose may find that they are those of rows that PostgreSQL never reaches
	counting  bool               // diagnose is running the rows one by one: sink counts their warnings
	kept      []*pgerr.Error
	counted   int
}

// sink is the Sink of the function context of the COPY.
func (c *copyIn) sink(e *pgerr.Error) {
	switch {
	case c.buffering:
		c.kept = append(c.kept, e)
	case c.counting:
		c.counted++
	default:
		c.send(e)
	}
}

// release sends the first n of the warnings that the batch kept, and forgets the rest.
func (c *copyIn) release(n int) {
	replay := c.s.replay // diagnose is a replay, and the warnings of the batch are the ones to send
	c.s.replay = false
	for _, e := range c.kept[:min(n, len(c.kept))] {
		c.send(e)
	}
	c.s.replay = replay
	c.kept = c.kept[:0]
}

// newCopyIn plans the INSERTs of the COPY, which are not cached.
func (s *Session) newCopyIn(ctx context.Context, x *stmtEnv, st stmt, n *nodes.CopyStmt, cl *catalog.Class, attrs []*catalog.Attribute, opts *copycodec.Options, w wire.Results) (*copyIn, error) {
	c := &copyIn{s: s, ctx: ctx, x: x, w: w, rel: cl.Name, opts: opts, split: copycodec.NewSplitter(opts), send: s.noticeTo(w)}
	x.fctx.Sink = c.sink
	for _, at := range attrs {
		t, ok, err := x.a.Cat.Codec(ctx, at.TypeID)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, unsupportedType(at.TypeID)
		}
		c.cols = append(c.cols, copyCol{at.Name, t, at.TypMod})
		c.names = append(c.names, at.Name)
	}
	c.nrows = max(1, min(copyBatchRows, copyMaxVars/len(attrs)))
	// The triggers are the COPY's, not those of each INSERT that it runs: only the plan of one line keeps its Driven.
	c.mk = func(rows int) (*rewrite.Plan, error) {
		p, err := s.copyPlan(ctx, x, st, n.Relation, attrs, rows)
		if err == nil && rows > 1 {
			p.Driven = nil
		}
		return p, err
	}
	var err error
	if c.plan1, err = c.mk(1); err != nil {
		return nil, err
	}
	if c.drv = c.plan1.Driven; c.drv != nil {
		if c.drv.Row {
			// The rows go in one by one, each when it is read, so that the code of the triggers sees the table as it is then.
			rp := *c.plan1
			c.rowPlan, c.nrows = &rp, 1
		}
		c.plan1.Driven = nil
	}
	if c.nrows > 1 {
		if c.planN, err = c.mk(c.nrows); err != nil {
			return nil, err
		}
	}
	return c, nil
}

// planFor is the plan of an INSERT of rows rows. The rows that a COPY has at its end, or when a batch reaches
// copyBatchBytes, are one INSERT too, so that PostgreSQL's order of checks holds: a foreign key is tested after the whole batch.
func (c *copyIn) planFor(rows int) (*rewrite.Plan, error) {
	switch {
	case rows == 1:
		return c.plan1, nil
	case rows == c.nrows:
		return c.planN, nil
	case rows == c.rowsK:
		return c.planK, nil
	}
	p, err := c.mk(rows)
	if err != nil {
		return nil, err
	}
	c.planK, c.rowsK = p, rows
	return p, nil
}

// copyPlan is the plan of INSERT INTO table (columns) OVERRIDING SYSTEM VALUE VALUES ($1, ...), ... of rows rows, whose
// parameters have the types of the columns. COPY does not check GENERATED ALWAYS, and OVERRIDING SYSTEM VALUE does not
// either.
func (s *Session) copyPlan(ctx context.Context, x *stmtEnv, st stmt, rv *nodes.RangeVar, attrs []*catalog.Attribute, rows int) (*rewrite.Plan, error) {
	into := *rv
	ins := &nodes.InsertStmt{Relation: &into, Cols: &nodes.List{}, SelectStmt: &nodes.SelectStmt{ValuesLists: &nodes.List{}, Loc: nodes.NoLoc()},
		Override: nodes.OVERRIDING_SYSTEM_VALUE, Loc: nodes.NoLoc()}
	types := make([]uint32, 0, rows*len(attrs))
	for _, at := range attrs {
		ins.Cols.Items = append(ins.Cols.Items, &nodes.ResTarget{Name: at.Name, Loc: nodes.NoLoc()})
	}
	for range rows {
		row := &nodes.List{}
		for _, at := range attrs {
			types = append(types, at.TypeID)
			row.Items = append(row.Items, &nodes.ParamRef{Number: len(types), Loc: nodes.NoLoc()})
		}
		ins.SelectStmt.(*nodes.SelectStmt).ValuesLists.Items = append(ins.SelectStmt.(*nodes.SelectStmt).ValuesLists.Items, row)
	}
	plan, err := s.buildPlan(ctx, x, stmt{sql: st.sql, node: ins}, types, nil)
	if err == nil {
		anonymous(plan)
	}
	return plan, err
}

// anonymous writes the parameters ?1, ?2 and so on of the steps of plan as ?. modernc.org/sqlite asks SQLite for the
// name of every parameter when it binds, and SQLite finds a numbered parameter's name by a search of the list of them, so
// that the bind of the 5000 parameters of a batch of 500 rows takes as long as the rest of the COPY. A ? has no name and
// is found at once. The ?n of a step are in order (ExecSQL.Args: Args[i] is ?(i+1)); a step whose ?n are not stays as it is.
func anonymous(plan *rewrite.Plan) {
	for i, st := range plan.Steps {
		switch st := st.(type) {
		case rewrite.ExecSQL:
			if sql, ok := unnumber(st.SQL); ok {
				st.SQL = sql
				plan.Steps[i] = st
			}
		case rewrite.Materialize:
			if sql, ok := unnumber(st.SQL); ok {
				st.SQL = sql
				plan.Steps[i] = st
			}
		}
	}
}

// unnumber is sql with each ?n, outside quotes, as ?, if the n are 1, 2, 3 and so on in the order of the text.
func unnumber(sql string) (string, bool) {
	var out []byte
	next, quote := 1, byte(0)
	for i := 0; i < len(sql); i++ {
		c := sql[i]
		switch {
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '\'' || c == '"' || c == '`':
			quote = c
		case c == '[':
			quote = ']'
		case c == '?':
			j := i + 1
			for j < len(sql) && sql[j] >= '0' && sql[j] <= '9' {
				j++
			}
			if n, err := strconv.Atoi(sql[i+1 : j]); err != nil || n != next {
				return sql, false
			}
			if out == nil {
				out = append(make([]byte, 0, len(sql)), sql[:i]...)
			}
			out = append(out, '?')
			next++
			c, i = 0, j-1
		}
		if out != nil && c != 0 {
			out = append(out, c)
		}
	}
	if out == nil {
		return sql, false
	}
	return string(out), true
}

// run reads the data, converts it and inserts it, to the end of the data. Its errors have the CONTEXT of
// CopyFromErrorCallback (copyfrom.c:254).
func (c *copyIn) run() error {
	if c.drv != nil {
		return c.triggered()
	}
	return c.readLines()
}

// triggered is run for a table with triggers: the statement is one, whose savepoint takes all the lines back if a trigger
// or a check at its end fails (CopyFrom, copyfrom.c:1105). The notices that the triggers raise go to the client as they are
// raised.
func (c *copyIn) triggered() error {
	s := c.s
	prevW := s.runW
	s.runW = c.w
	defer func() { s.runW = prevW }()
	if err := s.stmtSavepoint(c.ctx); err != nil {
		return err
	}
	err := c.fire()
	if err == nil {
		err = s.checkImmediate(c.ctx, c.x.conn, c.x.fctx)
	}
	if err != nil {
		_ = s.stmtRollback(c.ctx)
		return err
	}
	return s.stmtRelease(c.ctx)
}

// fire runs the lines between the statement triggers, which have no CONTEXT of the COPY: PostgreSQL fires them outside
// the callback that names the line. The AFTER ROW triggers of the lines that went in run when the lines have ended.
func (c *copyIn) fire() error {
	ctx, fctx := c.ctx, c.x.fctx
	t, err := c.s.newTrigRun(ctx, c.x.conn, fctx, c.drv.Rel, catalog.TriggerTypeInsert, "INSERT", nil, c.drv.Row)
	if err != nil {
		return err
	}
	c.single = t.BeforeRows()
	if err := t.BeforeStatement(ctx); err != nil {
		return err
	}
	if c.drv.Row {
		if err := t.deferKeys(ctx); err != nil {
			return err
		}
		defer t.releaseKeys(ctx)
		if c.driven, err = dml.Begin(ctx, t.rc, fctx, c.rowPlan, make([]pgtypes.Datum, len(c.cols)), t); err != nil {
			return err
		}
		defer c.driven.Close()
	}
	if err := c.readLines(); err != nil {
		return err
	}
	if c.driven != nil {
		if err := c.driven.End(ctx); err != nil {
			return err
		}
	}
	return t.AfterStatement(ctx)
}

// readLines reads the lines of the data and inserts them.
func (c *copyIn) readLines() error {
	if c.opts.Header != copycodec.HeaderOff {
		line, done, err := c.nextLine()
		if err != nil {
			return c.dataError(err, c.lineNumberContext())
		}
		if c.opts.Header == copycodec.HeaderMatch {
			fields, err := c.split.Split(line)
			if err == nil {
				err = c.opts.CheckHeader(fields, c.names)
			}
			if err != nil {
				return c.dataError(err, c.lineContext(line))
			}
		}
		if done {
			return c.finish()
		}
	}
	for {
		line, done, err := c.nextLine()
		if err != nil {
			return c.dataError(err, c.lineNumberContext())
		}
		if done && len(line) == 0 {
			break
		}
		if err := c.row(line); err != nil {
			return err
		}
		if done {
			break
		}
	}
	return c.finish()
}

// finish ends the data, which for STDIN means reading what the client still sends up to CopyDone (CopyReadLine,
// copyfromparse.c:1218), and inserts the rows left.
func (c *copyIn) finish() error {
	for c.src.cr != nil && !c.eof {
		if _, err := c.src.next(); err == io.EOF {
			c.eof = true
		} else if err != nil {
			return c.readError(err)
		}
	}
	return c.flush()
}

// nextLine is Reader.NextLine, feeding the reader with the data it asks for.
func (c *copyIn) nextLine() ([]byte, bool, error) {
	for {
		line, done, err := c.rd.NextLine()
		if err != copycodec.ErrNeedData {
			return line, done, err
		}
		p, err := c.src.next()
		switch {
		case err == io.EOF:
			c.eof = true
			c.rd.Close()
		case err != nil:
			return nil, false, &copyReadError{err}
		default:
			c.rd.Write(p)
			if err := c.hold(); err != nil {
				return nil, false, &copyReadError{err}
			}
		}
	}
}

// copyReadError is an error of the source, which dataError does not take for an error of the data.
type copyReadError struct{ err error }

func (e *copyReadError) Error() string { return e.err.Error() }

// hold makes the statement accountant hold what the reader's buffer takes.
func (c *copyIn) hold() error {
	n := int64(c.rd.Held())
	mem := c.x.fctx.Mem
	if n > c.held {
		if err := mem.Reserve(n - c.held); err != nil {
			return err
		}
	} else {
		mem.Release(c.held - n)
	}
	c.held = n
	return nil
}

// row converts the fields of a line and adds the row to the batch, which runs when it is full.
func (c *copyIn) row(line []byte) error {
	if err := c.ctx.Err(); err != nil {
		return c.readError(context.Cause(c.ctx))
	}
	no := c.rd.LineNo()
	fields, err := c.split.Split(line)
	if err == nil {
		err = copycodec.CheckExtra(len(fields), len(c.cols))
	}
	if err != nil {
		return c.dataError(err, c.lineContext(line))
	}
	start, size := len(c.params), 0
	for i, f := range fields {
		var d pgtypes.Datum
		if !f.Null {
			col := c.cols[i]
			d, err = col.typ.In(string(f.Val), col.typmod, c.x.env)
			var nl *pgtypes.NameLookup
			if errors.As(err, &nl) {
				d, err = c.regName(nl)
			}
			if err != nil {
				c.params = c.params[:start]
				return c.dataError(err, copycodec.ColumnContext(c.rel, no, col.name, f.Val, false))
			}
			size += len(f.Val)
		}
		c.params = append(c.params, d)
	}
	if err := copycodec.CheckMissing(len(fields), c.names); err != nil {
		c.params = c.params[:start]
		return c.dataError(err, c.lineContext(line))
	}
	// What the row holds: its values, its start, and the Datum of each field.
	keep := line[:min(len(line), copyKeepLine)]
	res := int64(size + len(keep) + len(c.cols)*valueBytes + 32)
	if err := c.x.fctx.Mem.Reserve(res); err != nil {
		c.params = c.params[:start]
		return c.dataError(err, c.lineNumberContext())
	}
	c.batch += res
	c.bytes += size
	if len(c.lines) < cap(c.lines) {
		c.lines = c.lines[:len(c.lines)+1]
	} else {
		c.lines = append(c.lines, copyLine{})
	}
	l := &c.lines[len(c.lines)-1]
	l.no, l.text = no, append(l.text[:0], keep...)
	if len(c.lines) == c.nrows || c.bytes >= copyBatchBytes {
		return c.flush()
	}
	return nil
}

// regName resolves the name of a reg* value on the snapshot of the COPY, which Session.regName would open again.
func (c *copyIn) regName(nl *pgtypes.NameLookup) (pgtypes.Datum, error) {
	oid, err := regNameIn(c.ctx, c.x.a, nl)
	return int64(oid), err
}

func (c *copyIn) lineNumberContext() string {
	return copycodec.LineNumberContext(c.rel, c.rd.LineNo())
}

func (c *copyIn) lineContext(line []byte) string {
	return copycodec.LineContext(c.rel, c.rd.LineNo(), line)
}

// dataError is the error of a line, with the CONTEXT where. PostgreSQL has found the NOT NULL and CHECK errors of the rows
// before the line by now, and the errors of unique and foreign keys it finds only when it inserts, so the rows
// that wait are inserted first and an error of the first kind is the one to report.
func (c *copyIn) dataError(err error, where string) error {
	var re *copyReadError
	if errors.As(err, &re) {
		return c.readError(re.err)
	}
	if ferr := c.pending(); ferr != nil {
		return ferr
	}
	return withContext(sqlitex.MapError(err), where)
}

// pending inserts the rows that wait before an error of the data or of the source is reported. PostgreSQL has found the
// NOT NULL and CHECK errors of those rows by now (copyfrom.c:1361), and finds those of the unique and foreign keys only
// when it inserts, so an error of the first kind is returned and the other is not.
func (c *copyIn) pending() error {
	if ferr := c.flush(); ferr != nil {
		if pe, ok := ferr.(*pgerr.Error); !ok || !insertTimeCode(pe.Code) {
			return ferr
		}
	}
	return nil
}

// insertTimeCode says that the constraint of the code is one that PostgreSQL checks when it inserts the batch.
func insertTimeCode(code string) bool {
	return code == pgerr.UniqueViolation || code == pgerr.ExclusionViolation || code == pgerr.ForeignKeyViolation
}

// readError is the error of the source or of the end of the statement: the context's cause for a cancel, a
// timeout or the message of the client. It has the number of the line that was being read, and a FATAL has not.
func (c *copyIn) readError(err error) error {
	pe := sqlitex.MapError(err)
	if pe.Severity == "FATAL" {
		return pe
	}
	if c.ctx.Err() == nil {
		if ferr := c.pending(); ferr != nil {
			return ferr
		}
	}
	return withContext(pe, c.lineNumberContext())
}

// failed is the error of an INSERT that the context interrupted, or that could not be rolled back: the context's cause, with the
// line that the COPY has read, as PostgreSQL's callback shows it (a FATAL has no CONTEXT).
func (c *copyIn) failed(err error) error {
	pe := sqlitex.MapError(c.cause(err))
	if c.ctx.Err() == nil || pe.Severity == "FATAL" {
		return pe
	}
	return withContext(pe, c.lineNumberContext())
}

// flush inserts the rows of the batch, a full batch with one INSERT and the rest one by one. A batch that
// fails is rolled back and its rows are inserted one by one, which gives the error that PostgreSQL gives and
// the line it is on (D3).
func (c *copyIn) flush() error {
	rows := len(c.lines)
	if rows == 0 {
		return nil
	}
	err := c.insert(rows)
	clear(c.params)
	c.params, c.lines, c.bytes = c.params[:0], c.lines[:0], 0
	c.x.fctx.Mem.Release(c.batch)
	c.batch = 0
	return err
}

// insert runs the rows of the batch as one INSERT, or if there is one row, as that row.
func (c *copyIn) insert(rows int) error {
	if rows == 1 {
		return c.one(0)
	}
	plan, err := c.planFor(rows)
	if err != nil {
		return err
	}
	mark, at := c.s.seqMark(), c.s.handler.locks.Counts(&c.s.advisory)
	c.buffering = true
	retry, err := c.insertBatch(plan)
	c.buffering = false
	if err == nil {
		c.release(len(c.kept))
		c.total += int64(rows)
		return nil
	}
	if !retry || c.ctx.Err() != nil {
		c.release(len(c.kept))
		return c.failed(err)
	}
	c.s.seqRestore(mark) // the rows run again and draw their own values
	return c.diagnose(rows, plan, mark, at)
}

// one inserts row i of the batch with the plan of one row.
func (c *copyIn) one(i int) error {
	nc := len(c.cols)
	if c.driven != nil {
		before := c.driven.N()
		if err := c.driven.Row(c.ctx, c.params[i*nc:(i+1)*nc]); err != nil {
			return c.rowError(err, &c.lines[i])
		}
		c.total += c.driven.N() - before // a row that a BEFORE trigger skipped is not counted
		return nil
	}
	if _, err := c.s.runDML(c.ctx, c.x.conn, c.x.fctx, c.plan1, c.params[i*nc:(i+1)*nc], nil, c.w); err != nil {
		return c.rowError(err, &c.lines[i])
	}
	c.total++
	return nil
}

// diagnose finds the error of a batch that failed by running its rows one by one, in a savepoint that it rolls back if they
// all go in. A foreign key that a row breaks is no error until the end of the batch (PRAGMA defer_foreign_keys), so that
// it cannot hide the error of a later row, which is the one that PostgreSQL reports. If the rows all go in, the foreign key
// is the error, and the plan of the whole batch gives its message. mark is the state of the sequences at the start of the
// batch, and at the advisory locks of the session.
func (c *copyIn) diagnose(rows int, plan *rewrite.Plan, mark seqState, at advlock.Counts) error {
	conn := c.x.conn
	// The batch has run once, and its advisory locks and warnings stay as that run left them: PostgreSQL runs the
	// rows once. The lock functions answer from a copy of the locks that the batch began with.
	c.s.replay, c.s.replayAt = true, at.Clone()
	defer func() { c.s.replay, c.s.replayAt = false, nil }()
	if err := conn.DeferForeignKeys(c.ctx, true); err != nil {
		return c.failed(err)
	}
	defer conn.DeferForeignKeys(context.WithoutCancel(c.ctx), false)
	if err := c.s.stmtSavepoint(c.ctx); err != nil {
		return c.failed(err)
	}
	// The warnings of the batch that PostgreSQL has sent are those of the rows up to the one that fails (the rows
	// run again say how many there are), or all of them if the rows go in.
	c.counting, c.counted = true, 0
	for i := range rows {
		if err := c.one(i); err != nil {
			c.counting = false
			c.release(c.counted)
			if pe, ok := err.(*pgerr.Error); ok && (pe.Code == pgerr.UniqueViolation || pe.Code == pgerr.ExclusionViolation) {
				c.drawRest(i+1, rows)
			}
			return err
		}
	}
	c.counting = false
	c.release(len(c.kept))
	c.total -= int64(rows)
	if err := c.s.stmtRollback(c.ctx); err != nil {
		return c.failed(err)
	}
	c.s.seqRestore(mark)
	c.s.replayAt = at.Clone() // the whole batch is the first run again
	if err := conn.DeferForeignKeys(c.ctx, false); err != nil {
		return c.failed(err)
	}
	if _, err := c.s.runDML(c.ctx, conn, c.x.fctx, plan, c.params, nil, c.w); err != nil {
		return c.failed(err)
	}
	c.total += int64(rows)
	return nil
}

// drawRest draws the sequence values of rows from to rows-1, which PostgreSQL has drawn when it fails a batch at an
// earlier row: it computes the defaults of the rows that it buffers before it inserts them (U7). The rows are inserted and
// rolled back, and their errors do not matter. A rollback has taken the sequence rows of SQLite back to where they were
// and not the numbers that the statement has drawn, so each draw first writes the saved rows again.
func (c *copyIn) drawRest(from, rows int) {
	nc := len(c.cols)
	for i := from; i < rows && c.ctx.Err() == nil; i++ {
		last := frame{files: make(map[uint32]int, len(c.s.seqSaved))} // the last file of each sequence, which the draws save to
		for oid, sv := range c.s.seqSaved {
			last.files[oid] = len(sv.files)
		}
		c.s.rewriteSequences(c.ctx, last)
		if c.s.stmtSavepoint(c.ctx) != nil {
			return
		}
		exec.Run(&rewrite.ExecCtx{Ctx: c.ctx, Conn: c.x.conn, Fn: c.x.fctx, Params: c.params[i*nc : (i+1)*nc]}, c.plan1, c.w, c.s)
		if c.s.stmtRollback(c.ctx) != nil {
			return
		}
	}
}

// cause is err, or the cause of the context if that has ended: an interrupted statement has SQLite's error.
func (c *copyIn) cause(err error) error {
	if c.ctx.Err() != nil {
		return context.Cause(c.ctx)
	}
	return err
}

// copyBatchHook, if set, is called by tests after the savepoint of a batch and before its INSERT.
var copyBatchHook func()

// insertBatch runs plan inside a savepoint. retry says that err is the error of the INSERT and that the batch has been
// rolled back.
func (c *copyIn) insertBatch(plan *rewrite.Plan) (retry bool, err error) {
	if err := c.s.stmtSavepoint(c.ctx); err != nil {
		return false, err
	}
	if copyBatchHook != nil {
		copyBatchHook()
	}
	_, err = exec.Run(&rewrite.ExecCtx{Ctx: c.ctx, Conn: c.x.conn, Fn: c.x.fctx, Params: c.params}, plan, c.w, c.s)
	if err == nil {
		// The keys that SET CONSTRAINTS made immediate are tested for the batch (it rolls the batch back if one is broken).
		if err := c.s.checkImmediate(c.ctx, c.x.conn, c.x.fctx); err != nil {
			return false, err
		}
		return false, c.s.stmtRelease(c.ctx)
	}
	return c.s.stmtRollback(c.ctx) == nil, err
}

// rowError is the error of a row that runDML has found, with the CONTEXT of its kind (D4): a foreign key has
// none, a unique or exclusion constraint the line number, every other error the line.
func (c *copyIn) rowError(err error, l *copyLine) error {
	if c.ctx.Err() != nil {
		return c.failed(err)
	}
	pe := sqlitex.MapError(err)
	switch {
	case pe.Code == pgerr.ForeignKeyViolation:
		return pe
	case (pe.Code == pgerr.UniqueViolation || pe.Code == pgerr.ExclusionViolation) && !c.single:
		return withContext(pe, copycodec.LineNumberContext(c.rel, l.no))
	}
	return withContext(pe, copycodec.LineContext(c.rel, l.no, l.text))
}
