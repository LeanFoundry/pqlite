package sqlitex

import (
	"database/sql/driver"
	"fmt"
	"io"
	"strings"

	"github.com/LeanFoundry/pqlite/third_party/liustack-sqlite"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgnum"
)

// Dispatch runs the function with the given OID for pgi and pgv. The first SQL
// argument, a literal integer, is oid; args are the rest. c is the connection
// that is running the statement, so the function can use its settings and run
// nested statements on it. A returned error is stored in c's pending-error
// slot and comes back from the statement unchanged. A function that runs
// long must call c.CancelErr between steps.
type Dispatch func(c *Conn, oid int64, args []driver.Value) (driver.Value, error)

// Aggregate is one evaluation of the aggregate behind pga, for one group or one window. Step adds a
// row, Inverse removes the oldest row still in the window (the arguments are those of that row),
// and Value gives the result; SQLite calls Value once at the end of a group, or after each row of
// a window, and also during its cleanup after an error or an early Close, so Value must not
// consume the state and must tolerate a state that a failed Step left. The arguments are the SQL
// arguments after the OID. A returned error is stored as for Dispatch; the first one of a
// statement wins. An Aggregate that also has a method Final() gets one call to it when SQLite is done
// with it, after the last Value.
type Aggregate interface {
	Step(args []driver.Value) error
	Inverse(args []driver.Value) error
	Value() (driver.Value, error)
}

// AggDispatch creates the Aggregate with the given OID for pga. The first SQL argument, a literal
// integer, is oid. SQLite hands the arguments to the aggregate only at the first Step, so pga
// calls AggDispatch then: with no row, pga gives NULL and AggDispatch is not called. c is as for
// Dispatch.
type AggDispatch func(c *Conn, oid int64) (Aggregate, error)

// TableFunc is a set-returning function in FROM. Each connection gets a temp
// virtual table named after its key in Options.TableFuncs; its arguments are
// the hidden columns after Columns, in order.
type TableFunc struct {
	Columns []string // column definitions, e.g. "value INTEGER"
	NArgs   int
	Open    func(c *Conn, args []driver.Value) (RowSource, error)
}

// RowSource yields the rows of one call of a TableFunc. A RowSource that holds
// resources, such as a nested Rows, also implements io.Closer: it is closed when
// the cursor starts the next call or closes, even if the statement stopped early.
type RowSource interface {
	// Next returns the next row, or io.EOF after the last.
	Next() ([]driver.Value, error)
}

// callback is the body of pgi and pgv.
func (c *Conn) callback(args []driver.Value) (driver.Value, error) {
	if err := c.CancelErr(); err != nil {
		c.pending = err
		return nil, err
	}
	var oid int64
	if len(args) > 0 {
		oid, _ = args[0].(int64)
	}
	if oid == 0 || c.call == nil {
		c.pending = pgerr.New(pgerr.InternalError, "pgi/pgv: no function for first argument")
		return nil, c.pending
	}
	v, err := c.call(c, oid, args[1:])
	if err != nil {
		c.pending = err
		return nil, err
	}
	return v, nil
}

// Pinned reports whether the function that runs was called as pgg while a capture records: the dispatcher then runs
// it under the default settings of a new session, as another node does that applies what the capture recorded.
func (c *Conn) Pinned() bool { return c.pinned }

// pinnedCallback is the body of pgg, which the SQL of a STORED generated column calls in place of pgi. A changeset
// leaves the generated columns out, and the node that applies it computes them again, so while a capture records
// the call is pinned (see Pinned) and the stored value is the same on every node.
func (c *Conn) pinnedCallback(args []driver.Value) (driver.Value, error) {
	prev := c.pinned
	c.pinned = c.capture != nil
	defer func() { c.pinned = prev }()
	return c.callback(args)
}

// rowLock is the body of pqlite_rowlock.
func (c *Conn) rowLock(args []driver.Value) (driver.Value, error) {
	if err := c.CancelErr(); err != nil {
		c.pending = err
		return nil, err
	}
	if c.RowLock == nil {
		return int64(1), nil
	}
	table, _ := args[0].(string)
	row, _ := args[1].(int64)
	strength, _ := args[2].(int64)
	wait, _ := args[3].(int64)
	ok, err := c.RowLock(table, row, strength, wait)
	if err != nil {
		c.pending = err
		return nil, err
	}
	if ok {
		return int64(1), nil
	}
	return int64(0), nil
}

// partCheck is the body of pqlite_partcheck(cond): a false condition ends the statement with a check constraint error
// (SQLITE_CONSTRAINT_CHECK, a ConstraintError, whose replay finds the row and the partition), a true or NULL one is 1.
func (c *Conn) partCheck(args []driver.Value) (driver.Value, error) {
	if args[0] != int64(0) {
		return int64(1), nil
	}
	pe := pgerr.New(pgerr.CheckViolation, "new row violates partition constraint")
	c.pending = &ConstraintError{Code: codeConstraintCheck, Text: "partition constraint", Err: pe}
	return nil, c.pending
}

// pgaAgg is one evaluation of pga: the driver creates it before the arguments are known, so the
// Aggregate behind it is created at the first Step or Inverse. Without a row it has none and the
// value is NULL. SQLite registers it as a window function too.
type pgaAgg struct {
	c      *Conn
	agg    Aggregate
	failed bool // a call failed: Final gives no value
}

// fail stores err in the pending-error slot and returns it, as callback does, unless the slot is
// taken: after a failed Step, SQLite still calls Value while it cleans up, and the error of that
// call must not replace the first one.
func (a *pgaAgg) fail(err error) error {
	a.failed = true
	if a.c.pending == nil {
		a.c.pending = err
	}
	return err
}

// rows checks for cancellation, creates the Aggregate if needed, and returns the arguments after
// the OID.
func (a *pgaAgg) rows(args []driver.Value) ([]driver.Value, error) {
	c := a.c
	if err := c.CancelErr(); err != nil {
		return nil, a.fail(err)
	}
	if a.agg == nil {
		var oid int64
		if len(args) > 0 {
			oid, _ = args[0].(int64)
		}
		if oid == 0 || c.agg == nil {
			return nil, a.fail(pgerr.New(pgerr.InternalError, "pga: no aggregate for first argument"))
		}
		agg, err := c.agg(c, oid)
		if err != nil {
			return nil, a.fail(err)
		}
		a.agg = agg
	}
	return args[1:], nil
}

func (a *pgaAgg) Step(args []driver.Value) error {
	rest, err := a.rows(args)
	if err != nil {
		return err
	}
	if err := a.agg.Step(rest); err != nil {
		return a.fail(err)
	}
	return nil
}

func (a *pgaAgg) Inverse(args []driver.Value) error {
	rest, err := a.rows(args)
	if err != nil {
		return err
	}
	if err := a.agg.Inverse(rest); err != nil {
		return a.fail(err)
	}
	return nil
}

func (a *pgaAgg) Value() (driver.Value, error) {
	if a.agg == nil {
		return nil, nil
	}
	v, err := a.agg.Value()
	if err != nil {
		return nil, a.fail(err)
	}
	return v, nil
}

// Final gives the value and ends the evaluation: an Aggregate that has a Final method is told, to
// release what it holds. After a failed call it gives no value.
func (a *pgaAgg) Final() (driver.Value, error) {
	var v driver.Value
	var err error
	if !a.failed {
		v, err = a.Value()
	}
	if f, ok := a.agg.(interface{ Final() }); ok {
		f.Final()
	}
	a.agg = nil
	return v, err
}

// funcOptions registers pgi, pgg, pgv and pqlite_partcheck, and pga when Options.Agg is set, bound to the slot, and the
// PGNUM collation, which compares the text of numerics by value.
func (s *slot) funcOptions() []sqlite.Option {
	scalar := func(args []driver.Value) (driver.Value, error) { return s.conn.callback(args) }
	opts := []sqlite.Option{
		sqlite.WithFunction("pgi", -1, scalar, sqlite.Deterministic),
		sqlite.WithFunction("pgg", -1, func(args []driver.Value) (driver.Value, error) { return s.conn.pinnedCallback(args) }, sqlite.Deterministic),
		sqlite.WithFunction("pgv", -1, scalar),
		sqlite.WithFunction("pqlite_partcheck", 1, func(args []driver.Value) (driver.Value, error) { return s.conn.partCheck(args) }),
		sqlite.WithFunction("pqlite_rowlock", 4, func(args []driver.Value) (driver.Value, error) { return s.conn.rowLock(args) }),
		sqlite.WithCollation("PGNUM", pgnum.CompareText),
	}
	if s.db.opts.Agg != nil {
		opts = append(opts, sqlite.WithWindow("pga", -1, func() sqlite.Window { return &pgaAgg{c: s.conn} }))
	}
	return opts
}

// pgs: one vtab module per table function, bound to the slot.

type pgsModule struct {
	s    *slot
	name string
	f    TableFunc
}

type pgsTable struct{ pgsModule }

func (t *pgsTable) Schema() string {
	cols := append([]string(nil), t.f.Columns...)
	for i := 0; i < t.f.NArgs; i++ {
		cols = append(cols, fmt.Sprintf("arg%d HIDDEN", i))
	}
	return "CREATE TABLE x(" + strings.Join(cols, ", ") + ")"
}

func (t *pgsTable) BestIndex(info *sqlite.IndexInfo) error {
	first := len(t.f.Columns)
	n := 0
	for h := 0; h < t.f.NArgs; h++ {
		for i, k := range info.Constraints {
			if k.Op == sqlite.IndexEQ && k.Usable && k.Column == first+h {
				n++
				info.Usage[i] = sqlite.IndexUsage{ArgvIndex: n, Omit: true}
				break
			}
		}
	}
	if n < t.f.NArgs {
		// Arguments not all usable in this join order: make the plan very expensive.
		info.EstimatedCost = 1e12
		info.EstimatedRows = 1 << 40
		return nil
	}
	info.EstimatedCost = 10
	info.EstimatedRows = 1000
	return nil
}

func (t *pgsTable) Open() (sqlite.VCursor, error) {
	return &pgsCursor{c: t.s.conn, name: t.name, f: t.f}, nil
}
func (t *pgsTable) Disconnect() error { return nil }

type pgsCursor struct {
	c     *Conn
	name  string
	f     TableFunc
	src   RowSource
	row   []driver.Value
	rowid int64
	done  bool
}

func (cur *pgsCursor) Filter(_ int, _ string, vals []driver.Value) error {
	cur.done = false // SQLite reuses the cursor for each row of an outer table
	if err := cur.closeSource(); err != nil {
		cur.done = true
		return err
	}
	if len(vals) != cur.f.NArgs {
		cur.done = true
		cur.c.pending = pgerr.New(pgerr.InternalError, "wrong number of arguments to table function %s", cur.name)
		return cur.c.pending
	}
	src, err := cur.f.Open(cur.c, vals)
	if err != nil {
		cur.c.pending = err
		cur.done = true
		return err
	}
	cur.src, cur.rowid = src, 0
	return cur.advance()
}

func (cur *pgsCursor) advance() error {
	if err := cur.c.CancelErr(); err != nil {
		cur.c.pending = err
		cur.done = true
		return err
	}
	row, err := cur.src.Next()
	if err == io.EOF {
		cur.done = true
		return nil
	}
	if err != nil {
		cur.c.pending = err
		cur.done = true
		return err
	}
	cur.row = row
	cur.rowid++
	return nil
}

func (cur *pgsCursor) Next() error { return cur.advance() }
func (cur *pgsCursor) EOF() bool   { return cur.done }

func (cur *pgsCursor) Column(i int) (driver.Value, error) {
	if i < len(cur.row) {
		return cur.row[i], nil
	}
	return nil, nil
}

func (cur *pgsCursor) RowID() (int64, error) { return cur.rowid, nil }
func (cur *pgsCursor) Close() error          { return cur.closeSource() }

// closeSource closes the current RowSource if it has a Close method. An error
// goes to the pending-error slot like any callback error.
func (cur *pgsCursor) closeSource() error {
	c, ok := cur.src.(io.Closer)
	cur.src = nil
	if !ok {
		return nil
	}
	if err := c.Close(); err != nil {
		cur.c.pending = err
		return err
	}
	return nil
}
