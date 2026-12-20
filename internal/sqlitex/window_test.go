package sqlitex

import (
	"database/sql/driver"
	"fmt"
	"strings"
	"testing"
)

// These tests assert what the SQL of window functions relies on in SQLite itself, with pga and pgv in the
// frames, keys and arguments: the frame modes and exclusions, what a frame offset may be, when the argument
// checks of ntile and nth_value run, what lag, lead, ntile and nth_value do with NULL and what with
// negative or zero, when SQLite calls Inverse or makes a new aggregate, and the order of tied rows.

// windowAgg is the aggregate behind pga here: it counts its rows and logs every call, with the number
// of the aggregate in the order that SQLite made them.
type windowAgg struct {
	log *[]string
	id  int
	n   int
}

func (a *windowAgg) Step(args []driver.Value) error {
	*a.log = append(*a.log, fmt.Sprintf("S%d(%v)", a.id, args[0]))
	a.n++
	return nil
}

func (a *windowAgg) Inverse(args []driver.Value) error {
	*a.log = append(*a.log, fmt.Sprintf("I%d(%v)", a.id, args[0]))
	a.n--
	return nil
}

func (a *windowAgg) Value() (driver.Value, error) { return int64(a.n), nil }
func (a *windowAgg) Final()                       { *a.log = append(*a.log, fmt.Sprintf("F%d", a.id)) }

// windowFixture opens a database with the table emp, and records the calls of pgv and the events of pga.
type windowFixture struct {
	w     *Conn
	log   []string // events of the aggregates
	calls int      // calls of pgv
	made  int      // aggregates made
}

func openWindow(t *testing.T) *windowFixture {
	wf := &windowFixture{}
	f := open(t, func(o *Options) {
		o.Agg = func(*Conn, int64) (Aggregate, error) {
			wf.made++
			wf.log = append(wf.log, fmt.Sprintf("new%d", wf.made))
			return &windowAgg{log: &wf.log, id: wf.made}, nil
		}
		o.Call = func(_ *Conn, _ int64, args []driver.Value) (driver.Value, error) {
			wf.calls++
			return args[0], nil
		}
	})
	wf.w = f.db.Writer()
	exec(t, wf.w, "CREATE TABLE emp(id INTEGER PRIMARY KEY, dept TEXT, bonus INTEGER, salary INTEGER)")
	exec(t, wf.w, "INSERT INTO emp VALUES (1,'eng',10,120),(2,'eng',NULL,100),(3,'eng',5,100),(4,'ops',3,80),(5,'ops',NULL,95),(6,'hr',1,70),(7,'eng',7,130)")
	return wf
}

// run runs sql and returns its rows joined, or the error text; it resets the records first.
func (wf *windowFixture) run(sql string, args ...driver.Value) string {
	wf.log, wf.calls, wf.made = nil, 0, 0
	rows, err := queryAll(wf.w, sql, args...)
	if err != nil {
		return "error: " + err.Error()
	}
	return strings.Join(rows, " ")
}

func TestWindowFrames(t *testing.T) {
	wf := openWindow(t)
	for _, c := range []struct{ name, sql, want string }{
		// golden lines 18 and 19: GROUPS with a preceding offset, and EXCLUDE CURRENT ROW
		{"groups and exclude current row", "SELECT id, sum(id) OVER (ORDER BY id GROUPS BETWEEN 1 PRECEDING AND CURRENT ROW), sum(id) OVER (ORDER BY id ROWS BETWEEN UNBOUNDED PRECEDING AND CURRENT ROW EXCLUDE CURRENT ROW) FROM emp ORDER BY id",
			"1|1|<nil> 2|3|1 3|5|3 4|7|6 5|9|10 6|11|15 7|13|21"},
		// RANGE with an offset over an integer key, ascending, and DESC NULLS LAST where a NULL key has only its peers
		{"range offset", "SELECT id, sum(id) OVER (ORDER BY bonus RANGE BETWEEN 2 PRECEDING AND 2 FOLLOWING) FROM emp WHERE bonus IS NOT NULL ORDER BY bonus",
			"6|10 4|13 3|14 7|10 1|1"},
		{"range offset desc nulls last", "SELECT id, sum(id) OVER (ORDER BY bonus DESC NULLS LAST RANGE BETWEEN 2 PRECEDING AND 2 FOLLOWING) FROM emp ORDER BY id",
			"1|1 2|7 3|14 4|13 5|7 6|10 7|10"},
		{"exclude group and ties", "SELECT id, sum(id) OVER (ORDER BY id ROWS BETWEEN UNBOUNDED PRECEDING AND CURRENT ROW EXCLUDE GROUP), sum(id) OVER (ORDER BY dept ROWS BETWEEN UNBOUNDED PRECEDING AND CURRENT ROW EXCLUDE TIES) FROM emp ORDER BY id",
			"1|<nil>|1 2|1|2 3|3|3 4|6|23 5|10|24 6|15|19 7|21|7"},
		// golden line 22: FILTER, with a native aggregate and with pga
		{"count filter", "SELECT id, count(*) FILTER (WHERE bonus > 4) OVER (ORDER BY id) FROM emp ORDER BY id",
			"1|1 2|1 3|2 4|2 5|2 6|2 7|3"},
		{"pga filter", "SELECT id, pga(1, id) FILTER (WHERE bonus > 4) OVER (ORDER BY id) FROM emp ORDER BY id",
			"1|1 2|1 3|2 4|2 5|2 6|2 7|3"},
	} {
		if got := wf.run(c.sql); got != c.want {
			t.Errorf("%s:\n got %s\nwant %s", c.name, got, c.want)
		}
	}
	// pga stepped only the rows that the FILTER lets in.
	if got, want := strings.Join(wf.log, " "), "new1 S1(1) S1(3) S1(7) F1"; got != want {
		t.Errorf("pga filter events %s, want %s", got, want)
	}
}

// TestWindowFrameOffsets: SQLite takes a literal, a constant expression and a bound parameter as a frame offset,
// and gives an error at once for a function call or a sub-select, so pgv cannot compute an offset: it is never
// called. A NULL or negative parameter is SQLite's own error.
func TestWindowFrameOffsets(t *testing.T) {
	wf := openWindow(t)
	const rows = "1|1 2|3 3|5 4|7 5|9 6|11 7|13"
	const sum = "SELECT id, sum(id) OVER (ORDER BY id ROWS BETWEEN %s PRECEDING AND CURRENT ROW) FROM emp ORDER BY id"
	if got := wf.run(fmt.Sprintf(sum, "1")); got != rows {
		t.Errorf("literal: %s", got)
	}
	if got := wf.run(fmt.Sprintf(sum, "?"), int64(1)); got != rows {
		t.Errorf("parameter: %s", got)
	}
	if got := wf.run(fmt.Sprintf(sum, "1+1")); got != "1|1 2|3 3|6 4|9 5|12 6|15 7|18" {
		t.Errorf("constant expression: %s", got)
	}
	if got := wf.run("SELECT id, sum(id) OVER (ORDER BY bonus RANGE BETWEEN ? PRECEDING AND ? FOLLOWING) FROM emp WHERE bonus IS NOT NULL ORDER BY bonus", int64(2), int64(2)); got != "6|10 4|13 3|14 7|10 1|1" {
		t.Errorf("RANGE parameters: %s", got)
	}
	const refused = "error: pqlite internal error: frame starting offset must be a non-negative"
	for _, c := range []struct {
		name, sql string
		args      []driver.Value
	}{
		{"pgv", fmt.Sprintf(sum, "pgv(7, 1)"), nil},
		{"pgv in RANGE", "SELECT id, sum(id) OVER (ORDER BY bonus RANGE BETWEEN pgv(7, 2) PRECEDING AND CURRENT ROW) FROM emp", nil},
		{"pgv in GROUPS", "SELECT id, sum(id) OVER (ORDER BY id GROUPS BETWEEN pgv(7, 1) PRECEDING AND CURRENT ROW) FROM emp", nil},
		{"abs", fmt.Sprintf(sum, "abs(1)"), nil},
		{"sub-select", fmt.Sprintf(sum, "(SELECT 1)"), nil},
		{"negative parameter", fmt.Sprintf(sum, "?"), []driver.Value{int64(-1)}},
		{"NULL parameter", fmt.Sprintf(sum, "?"), []driver.Value{nil}},
	} {
		if got := wf.run(c.sql, c.args...); !strings.HasPrefix(got, refused) {
			t.Errorf("%s: %s", c.name, got)
		}
		if wf.calls != 0 {
			t.Errorf("%s: pgv was called %d times", c.name, wf.calls)
		}
	}
}

// TestWindowArgumentChecks: ntile and nth_value take pgv in their argument, which runs once for every row
// and never for an empty input. SQLite checks the value itself with its own error for zero and NULL, where
// PostgreSQL gives NULL for a NULL argument; and for a NULL offset of lag and lead SQLite gives the default.
func TestWindowArgumentChecks(t *testing.T) {
	wf := openWindow(t)
	for _, c := range []struct {
		sql, want string
		calls     int
	}{
		{"SELECT id, ntile(pgv(7, 3)) OVER (ORDER BY id) FROM emp ORDER BY id", "1|1 2|1 3|1 4|2 5|2 6|3 7|3", 7},
		{"SELECT id, ntile(pgv(7, 3)) OVER (PARTITION BY dept ORDER BY id) FROM emp ORDER BY id", "1|1 2|1 3|2 4|1 5|2 6|1 7|3", 7},
		{"SELECT id, nth_value(id, pgv(7, 2)) OVER (ORDER BY id) FROM emp ORDER BY id", "1|<nil> 2|2 3|2 4|2 5|2 6|2 7|2", 7},
		{"SELECT id, ntile(pgv(7, 3)) OVER (ORDER BY id) FROM emp WHERE 0", "", 0},
		{"SELECT id, nth_value(id, pgv(7, 2)) OVER (ORDER BY id) FROM emp WHERE 0", "", 0},
	} {
		if got := wf.run(c.sql); got != c.want || wf.calls != c.calls {
			t.Errorf("%s:\n got %q with %d calls, want %q with %d", c.sql, got, wf.calls, c.want, c.calls)
		}
	}
	for _, c := range []struct{ sql, want string }{
		// lag with a negative offset is lead; a zero offset is the row itself
		{"SELECT id, lag(id, -1) OVER (ORDER BY id) FROM emp ORDER BY id", "1|2 2|3 3|4 4|5 5|6 6|7 7|<nil>"},
		{"SELECT id, lag(id, 0) OVER (ORDER BY id), lead(id, -1, 0) OVER (ORDER BY id) FROM emp ORDER BY id", "1|1|0 2|2|1 3|3|2 4|4|3 5|5|4 6|6|5 7|7|6"},
		// SQLite's lag does the negative offset -1 only: any other one gives NULL or the default, so lag(x, -k) is lead(x, -(-k))
		{"SELECT id, lag(id, -2) OVER (ORDER BY id), lag(id, -2, 99) OVER (ORDER BY id) FROM emp ORDER BY id", "1|<nil>|99 2|<nil>|99 3|<nil>|99 4|<nil>|99 5|<nil>|99 6|<nil>|99 7|<nil>|99"},
		{"SELECT id, lead(id, 2) OVER (ORDER BY id), lead(id, 2, 99) OVER (ORDER BY id), lead(id, -2) OVER (ORDER BY id) FROM emp ORDER BY id", "1|3|3|<nil> 2|4|4|<nil> 3|5|5|1 4|6|6|2 5|7|7|3 6|<nil>|99|4 7|<nil>|99|5"},
		// a NULL offset gives NULL in PostgreSQL; SQLite gives NULL without a default and the default with one
		{"SELECT id, lag(id, NULL) OVER (ORDER BY id), lead(id, NULL, 5) OVER (ORDER BY id) FROM emp ORDER BY id", "1|<nil>|5 2|<nil>|5 3|<nil>|5 4|<nil>|5 5|<nil>|5 6|<nil>|5 7|<nil>|5"},
		{"SELECT id, lag(id, NULL, 99) OVER (ORDER BY id) FROM emp ORDER BY id", "1|99 2|99 3|99 4|99 5|99 6|99 7|99"},
		// zero and NULL are errors of SQLite, with its message
		{"SELECT id, ntile(NULL) OVER (ORDER BY id) FROM emp", "error: pqlite internal error: argument of ntile must be a positive integer"},
		{"SELECT id, ntile(0) OVER (ORDER BY id) FROM emp", "error: pqlite internal error: argument of ntile must be a positive integer"},
		{"SELECT id, nth_value(id, NULL) OVER (ORDER BY id) FROM emp", "error: pqlite internal error: second argument to nth_value must be a positive integer"},
		{"SELECT id, nth_value(id, 0) OVER (ORDER BY id) FROM emp", "error: pqlite internal error: second argument to nth_value must be a positive integer"},
	} {
		if got := wf.run(c.sql); got != c.want {
			t.Errorf("%s:\n got %s\nwant %s", c.sql, got, c.want)
		}
	}
}

// TestWindowInverse: SQLite calls Inverse when the start of the frame moves, and with an EXCLUDE it does not
// call it but makes a new aggregate for every row that has a frame.
func TestWindowInverse(t *testing.T) {
	wf := openWindow(t)
	for _, c := range []struct{ name, frame, want, events string }{
		{"unbounded start", "ROWS BETWEEN UNBOUNDED PRECEDING AND CURRENT ROW", "4|1 5|2", "new1 S1(4) S1(5) F1"},
		{"moving start", "ROWS BETWEEN CURRENT ROW AND UNBOUNDED FOLLOWING", "4|2 5|1", "new1 S1(4) S1(5) I1(4) F1"},
		{"preceding offset", "ROWS BETWEEN 1 PRECEDING AND CURRENT ROW", "4|1 5|2", "new1 S1(4) S1(5) F1"},
		{"exclude current row", "ROWS BETWEEN UNBOUNDED PRECEDING AND CURRENT ROW EXCLUDE CURRENT ROW", "4|<nil> 5|1", "new1 S1(4) F1"},
		{"exclude ties", "ROWS BETWEEN UNBOUNDED PRECEDING AND CURRENT ROW EXCLUDE TIES", "4|1 5|2", "new1 S1(4) F1 new2 S2(4) S2(5) F2"},
	} {
		got := wf.run("SELECT id, pga(1, id) OVER (ORDER BY id " + c.frame + ") FROM emp WHERE dept = 'ops' ORDER BY id")
		if got != c.want || strings.Join(wf.log, " ") != c.events {
			t.Errorf("%s:\n got %s with events %s\nwant %s with events %s", c.name, got, strings.Join(wf.log, " "), c.want, c.events)
		}
	}
}

// TestWindowAggregateInArguments: an aggregate of the GROUP BY query inside the argument and the ORDER BY of
// a window function.
func TestWindowAggregateInArguments(t *testing.T) {
	wf := openWindow(t)
	if got, want := wf.run("SELECT dept, pga(1, pga(1, salary)) OVER (ORDER BY pga(1, bonus)) FROM emp GROUP BY dept"), "hr|1 ops|2 eng|3"; got != want {
		t.Errorf("pga: got %s, want %s", got, want)
	}
	if got, want := wf.run("SELECT dept, sum(sum(salary)) OVER (ORDER BY sum(bonus)) FROM emp GROUP BY dept"), "hr|70 ops|245 eng|695"; got != want {
		t.Errorf("sum: got %s, want %s", got, want)
	}
}

// TestWindowTies: rows with equal keys come in the order of the input, so the running sum of two tied
// rows adds the first row of the table first; PostgreSQL leaves that order open.
func TestWindowTies(t *testing.T) {
	wf := openWindow(t)
	if got, want := wf.run("SELECT id, sum(id) OVER (ORDER BY salary ROWS UNBOUNDED PRECEDING) FROM emp WHERE id IN (2,3)"), "2|2 3|5"; got != want {
		t.Errorf("got %s, want %s", got, want)
	}
}

// TestWindowRanks: percent_rank and cume_dist give the digits that PostgreSQL prints, golden lines 26-32.
func TestWindowRanks(t *testing.T) {
	wf := openWindow(t)
	got := wf.run("SELECT id, percent_rank() OVER (ORDER BY salary, id), cume_dist() OVER (ORDER BY salary, id) FROM emp ORDER BY salary, id")
	want := "6|0|0.14285714285714285 4|0.16666666666666666|0.2857142857142857 5|0.3333333333333333|0.42857142857142855 " +
		"2|0.5|0.5714285714285714 3|0.6666666666666666|0.7142857142857143 1|0.8333333333333334|0.8571428571428571 7|1|1"
	if got != want {
		t.Errorf("got %s\nwant %s", got, want)
	}
}
