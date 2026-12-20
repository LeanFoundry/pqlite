//go:build pqlite_regress

package session

import (
	"context"
	"database/sql/driver"
	"fmt"
	"io"
	"runtime"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/LeanFoundry/pqlite/internal/exec"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/sqlitex"
	"github.com/LeanFoundry/pqlite/internal/wire"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// The functions the tests of the scheduler, the connection limits and the
// memory budget need, in the build with the pqlite_regress tag only:
//
//	pqlite_test_read(ms)   holds a read slot for ms milliseconds
//	pqlite_test_write(ms)  holds the writer for ms milliseconds, in a row of pqlite_test_writes
//	pqlite_test_alloc(n)   holds n bytes of memory until the statement ends

// fnWait is the pgi function that waits for its argument in milliseconds.
const fnWait = 1

// Dispatch is the function behind pgi and pgv: fnWait, and every other id goes to exec.Dispatch.
var Dispatch sqlitex.Dispatch = func(c *sqlitex.Conn, oid int64, args []driver.Value) (driver.Value, error) {
	if oid != fnWait {
		return exec.Dispatch(c, oid, args)
	}
	if len(args) != 1 {
		return nil, pgerr.New(pgerr.InternalError, "no test function %d", oid)
	}
	ms, _ := args[0].(int64)
	end := time.Now().Add(time.Duration(ms) * time.Millisecond)
	for {
		if err := c.CancelErr(); err != nil {
			return nil, err
		}
		d := time.Until(end)
		if d <= 0 {
			return nil, nil
		}
		time.Sleep(min(d, time.Millisecond))
	}
}

var (
	epoch        = time.Now() // the time base of pqlite_test_writes
	testSessions atomic.Int64
)

const testWritesQuery = "SELECT session, started_us, ended_us FROM pqlite_test_writes"

// CreateTestTables creates pqlite_test_writes on the writer.
func CreateTestTables(ctx context.Context, w *sqlitex.Conn) error {
	_, err := w.Exec(ctx, "CREATE TABLE IF NOT EXISTS pqlite_test_writes (session INTEGER, started_us INTEGER, ended_us INTEGER)")
	return err
}

// Type OIDs of the values of the test functions.
const (
	typInt8 = 20
	typVoid = 2278
)

// value is the result of a test function: void, or an int8 in i.
type value struct {
	oid uint32
	i   int64
}

// column describes the value's type to the client.
func (v value) column(name string) wire.Column {
	size := int16(4)
	if v.oid == typInt8 {
		size = 8
	}
	return wire.Column{Name: []byte(name), DataTypeOID: v.oid, DataTypeSize: size, TypeModifier: -1}
}

// text is the value in the text format.
func (v value) text() []byte {
	if v.oid == typVoid {
		return []byte{}
	}
	return strconv.AppendInt(nil, v.i, 10)
}

// testSelect runs the statements of the test build that no catalog describes, recognized by their
// syntax before analysis: a SELECT whose target list is only calls of pqlite_test_read,
// pqlite_test_write and pqlite_test_alloc with one integer literal each, and the query on
// pqlite_test_writes of testWritesQuery. handled is false for any other statement, which goes through
// analysis.
func (s *Session) testSelect(ctx context.Context, n *nodes.SelectStmt, w wire.Results) (tag string, handled bool, err error) {
	if n.Op != nodes.SETOP_NONE || n.DistinctClause != nil || n.IntoClause != nil || n.WhereClause != nil ||
		n.GroupClause != nil || n.HavingClause != nil || n.WindowClause != nil || n.ValuesLists != nil ||
		n.SortClause != nil || n.LimitOffset != nil || n.LimitCount != nil || n.LockingClause != nil ||
		n.WithClause != nil {
		return "", false, nil
	}
	if n.FromClause != nil {
		if !readsTestWrites(n) {
			return "", false, nil
		}
		tag, err := s.execTestTable(ctx, w)
		return tag, true, err
	}
	calls, ok := testCalls(n.TargetList)
	if !ok {
		return "", false, nil
	}
	var cols []wire.Column
	var row [][]byte
	for _, c := range calls {
		v, err := s.testCall(ctx, c.fn, c.arg)
		if err != nil {
			return "", true, err
		}
		cols = append(cols, v.column(c.name))
		row = append(row, v.text())
	}
	w.RowDescription(cols)
	if err := w.DataRow(row); err != nil {
		return "", true, err
	}
	return "SELECT 1", true, nil
}

// testCallSpec is one entry of the target list of a test SELECT: the function, its argument and the
// name of the column.
type testCallSpec struct {
	fn, name string
	arg      int64
}

// testCalls reads a target list that is only test function calls with an integer literal argument.
func testCalls(list *nodes.List) ([]testCallSpec, bool) {
	if list == nil || len(list.Items) == 0 {
		return nil, false
	}
	var calls []testCallSpec
	for _, item := range list.Items {
		rt, ok := item.(*nodes.ResTarget)
		if !ok || rt.Indirection != nil && len(rt.Indirection.Items) > 0 {
			return nil, false
		}
		f, ok := rt.Val.(*nodes.FuncCall)
		if !ok || f.Funcname == nil || len(f.Funcname.Items) != 1 || f.AggOrder != nil || f.AggFilter != nil ||
			f.Over != nil || f.AggWithinGroup || f.AggStar || f.AggDistinct || f.FuncVariadic ||
			f.Args == nil || len(f.Args.Items) != 1 {
			return nil, false
		}
		fn, ok := f.Funcname.Items[0].(*nodes.String)
		if !ok || fn.Str != "pqlite_test_read" && fn.Str != "pqlite_test_write" && fn.Str != "pqlite_test_alloc" {
			return nil, false
		}
		arg, ok := f.Args.Items[0].(*nodes.A_Const)
		if !ok || arg.Isnull {
			return nil, false
		}
		var n int64
		switch v := arg.Val.(type) {
		case *nodes.Integer:
			n = v.Ival
		case *nodes.Float: // an integer too big for int4
			var err error
			if n, err = strconv.ParseInt(v.Fval, 10, 64); err != nil {
				return nil, false
			}
		default:
			return nil, false
		}
		name := rt.Name
		if name == "" {
			name = fn.Str
		}
		calls = append(calls, testCallSpec{fn.Str, name, n})
	}
	return calls, true
}

// testCall is pqlite_test_read, pqlite_test_write and pqlite_test_alloc.
func (s *Session) testCall(ctx context.Context, name string, n int64) (value, error) {
	switch name {
	case "pqlite_test_read":
		return value{oid: typVoid}, s.testRead(ctx, n)
	case "pqlite_test_write":
		return value{oid: typVoid}, s.testWrite(ctx, n)
	case "pqlite_test_alloc":
		if n < 0 || n > s.intVal(index("pqlite.memory_limit"))<<10 {
			e := pgerr.New(pgerr.OutOfMemory, "out of memory")
			e.Detail = fmt.Sprintf("Failed on request of size %d.", n)
			return value{}, e
		}
		b := make([]byte, n)
		for i := 0; i < len(b); i += 4096 {
			b[i] = 1
		}
		context.AfterFunc(ctx, func() { runtime.KeepAlive(b) }) // b stays reachable until the statement's context ends
		return value{oid: typInt8, i: n}, nil
	}
	return value{}, errUnsupported
}

// testRead waits ms on a read connection.
func (s *Session) testRead(ctx context.Context, ms int64) error {
	budget, _ := s.lockWait()
	l, err := s.sched.AcquireRead(ctx, budget)
	if err != nil {
		return err
	}
	defer s.sched.Release(l)
	_, err = l.Conn.Exec(ctx, "SELECT pgi(1, ?)", ms)
	return err
}

// testWrite waits ms with the writer held and records the interval.
func (s *Session) testWrite(ctx context.Context, ms int64) error {
	w, err := s.writer(ctx)
	if err != nil {
		return err
	}
	if s.testID == 0 {
		s.testID = testSessions.Add(1)
	}
	started := time.Since(epoch).Microseconds()
	if _, err := w.Exec(ctx, "SELECT pgi(1, ?)", ms); err != nil {
		return err
	}
	ended := time.Since(epoch).Microseconds()
	_, err = w.Exec(ctx, "INSERT INTO pqlite_test_writes VALUES (?, ?, ?)", s.testID, started, ended)
	return err
}

// execTestTable runs the one query on pqlite_test_writes, on the writer if the
// session holds it, so that it sees the rows of its own transaction.
func (s *Session) execTestTable(ctx context.Context, w wire.Results) (string, error) {
	var conn *sqlitex.Conn
	if s.write != nil {
		conn = s.write.Conn
	} else {
		budget, _ := s.lockWait()
		l, err := s.sched.AcquireRead(ctx, budget)
		if err != nil {
			return "", err
		}
		defer s.sched.Release(l)
		conn = l.Conn
	}
	rows, err := conn.Query(ctx, testWritesQuery)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var cols []wire.Column
	for _, name := range rows.Columns() {
		cols = append(cols, value{oid: typInt8}.column(name))
	}
	w.RowDescription(cols)
	dest := make([]driver.Value, len(cols))
	count := 0
	for {
		if err := rows.Next(dest); err == io.EOF {
			break
		} else if err != nil {
			return "", err
		}
		row := make([][]byte, len(dest))
		for i, d := range dest {
			v, _ := d.(int64)
			row[i] = strconv.AppendInt(nil, v, 10)
		}
		if err := w.DataRow(row); err != nil {
			return "", err
		}
		count++
	}
	return "SELECT " + strconv.Itoa(count), nil
}

// readsTestWrites reports whether n is testWritesQuery.
func readsTestWrites(n *nodes.SelectStmt) bool {
	if len(n.FromClause.Items) != 1 || n.TargetList == nil || len(n.TargetList.Items) != 3 {
		return false
	}
	rv, ok := n.FromClause.Items[0].(*nodes.RangeVar)
	if !ok || rv.Catalogname != "" || rv.Schemaname != "" || rv.Relname != "pqlite_test_writes" || rv.Alias != nil {
		return false
	}
	for i, want := range []string{"session", "started_us", "ended_us"} {
		rt, ok := n.TargetList.Items[i].(*nodes.ResTarget)
		if !ok || rt.Name != "" || rt.Indirection != nil && len(rt.Indirection.Items) > 0 {
			return false
		}
		ref, ok := rt.Val.(*nodes.ColumnRef)
		if !ok || len(ref.Fields.Items) != 1 {
			return false
		}
		if name, ok := ref.Fields.Items[0].(*nodes.String); !ok || name.Str != want {
			return false
		}
	}
	return true
}
