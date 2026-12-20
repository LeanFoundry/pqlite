package sqlitex

import (
	"database/sql/driver"
	"fmt"
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// Test aggregate OIDs behind pga.
const (
	aggJoin = 1 // joins its text argument with ","; NULL when no row came; Inverse drops the oldest
	aggFail = 2 // Step returns a pgerr.Error on the value 3
	aggSum  = 3 // sum of the integer argument, Inverse subtracts
	aggBoth = 4 // Step fails with 22012 on the second row, and Value always fails with 22023
)

// aggFixture counts the aggregates that the dispatcher created.
type aggFixture struct{ made int }

type joinAgg struct{ vals []string }

func (a *joinAgg) Step(args []driver.Value) error {
	a.vals = append(a.vals, fmt.Sprint(args[0]))
	return nil
}
func (a *joinAgg) Inverse([]driver.Value) error { a.vals = a.vals[1:]; return nil }
func (a *joinAgg) Value() (driver.Value, error) { return strings.Join(a.vals, ","), nil }

type failAgg struct{}

func (failAgg) Step(args []driver.Value) error {
	if args[0] == int64(3) {
		return pgerr.New(pgerr.DivisionByZero, "division by zero")
	}
	return nil
}
func (failAgg) Inverse([]driver.Value) error { return nil }
func (failAgg) Value() (driver.Value, error) { return int64(0), nil }

type sumAgg struct{ sum int64 }

func (a *sumAgg) Step(args []driver.Value) error    { a.sum += args[0].(int64); return nil }
func (a *sumAgg) Inverse(args []driver.Value) error { a.sum -= args[0].(int64); return nil }
func (a *sumAgg) Value() (driver.Value, error)      { return a.sum, nil }

type bothAgg struct{ rows int }

func (a *bothAgg) Step([]driver.Value) error {
	if a.rows++; a.rows == 2 {
		return pgerr.New(pgerr.DivisionByZero, "division by zero")
	}
	return nil
}
func (a *bothAgg) Inverse([]driver.Value) error { return nil }
func (a *bothAgg) Value() (driver.Value, error) {
	return nil, pgerr.New(pgerr.InvalidParameterValue, "value failed")
}

func (f *aggFixture) dispatch(c *Conn, oid int64) (Aggregate, error) {
	f.made++
	switch oid {
	case aggJoin:
		return &joinAgg{}, nil
	case aggFail:
		return failAgg{}, nil
	case aggSum:
		return &sumAgg{}, nil
	case aggBoth:
		return &bothAgg{}, nil
	}
	return nil, pgerr.New(pgerr.FeatureNotSupported, "no aggregate %d", oid)
}

func openAgg(t *testing.T) (*aggFixture, *Conn) {
	a := &aggFixture{}
	f := open(t, func(o *Options) { o.Agg = a.dispatch })
	return a, f.db.Writer()
}

func TestPgaAggregate(t *testing.T) {
	a, w := openAgg(t)
	t.Logf("sqlite_version() = %s", scalar(t, w, "SELECT sqlite_version()"))
	const vals = "(VALUES (3), (1), (NULL), (2))"
	for _, c := range []struct{ sql, want string }{
		{"SELECT pga(1, column1) FROM " + vals, "3,1,<nil>,2"},
		{"SELECT pga(1, column1) FILTER (WHERE column1 > 1) FROM " + vals, "3,2"},
		{"SELECT pga(1, column1 ORDER BY column1) FROM " + vals, "<nil>,1,2,3"},
		{"SELECT pga(1, column1 ORDER BY column1 DESC) FILTER (WHERE column1 IS NOT NULL) FROM " + vals, "3,2,1"},
		{"SELECT pga(3, column1) FROM " + vals + " WHERE column1 IS NOT NULL", "6"},
		// An aggregate over a sub-select that has ORDER BY gets the rows in that order, as ARRAY(SELECT ... ORDER BY ...) needs: with
		// the ORDER BY on the output column or on another, with LIMIT, and over a join, which SQLite does not flatten.
		{"SELECT pga(1, x) FROM (SELECT column1 AS x FROM " + vals + " ORDER BY column1 DESC)", "3,2,1,<nil>"},
		{"SELECT pga(1, x) FROM (SELECT column1 AS x FROM " + vals + " ORDER BY column1)", "<nil>,1,2,3"},
		{"SELECT pga(1, x) FROM (SELECT column1 AS x FROM " + vals + " ORDER BY column1 DESC LIMIT 2)", "3,2"},
		{"SELECT pga(1, x) FROM (SELECT a.column1 AS x FROM " + vals + " a, (VALUES (1), (2)) b ORDER BY -a.column1, b.column1)", "<nil>,<nil>,3,3,2,2,1,1"},
		{"SELECT pga(1, x) FROM (SELECT x FROM (SELECT column1 AS x FROM " + vals + " ORDER BY column1 DESC) WHERE x > 1)", "3,2"},
		// A window frame calls Inverse.
		{"SELECT group_concat(s) FROM (SELECT pga(3, column1) OVER (ORDER BY column1 ROWS BETWEEN 1 PRECEDING AND CURRENT ROW) AS s FROM " + vals + " WHERE column1 IS NOT NULL)", "1,3,5"},
	} {
		if got := scalar(t, w, c.sql); got != c.want {
			t.Errorf("%s\n got %q, want %q", c.sql, got, c.want)
		}
	}
	// The same for a correlated sub-select, which runs once per outer row.
	rows, err := queryAll(w, "SELECT (SELECT pga(1, y) FROM (SELECT column1 AS y FROM "+vals+" WHERE column1 <= o.column1 ORDER BY column1 DESC)) FROM (VALUES (2), (3)) o")
	if err != nil || strings.Join(rows, ";") != "2,1;3,2,1" {
		t.Errorf("correlated: %v, %v", rows, err)
	}
	// Each group gets its own aggregate.
	rows, err = queryAll(w, "SELECT column1 % 2, pga(1, column1) FROM (VALUES (1), (2), (3), (4)) GROUP BY 1 ORDER BY 1")
	if err != nil || strings.Join(rows, ";") != "0|2,4;1|1,3" {
		t.Errorf("GROUP BY: %v, %v", rows, err)
	}

	// With no row, SQLite calls Final on an aggregate that never saw an argument: NULL, and the
	// dispatcher is not asked for one.
	a.made = 0
	if got := scalar(t, w, "SELECT pga(1, column1) FROM "+vals+" WHERE 0"); got != "<nil>" {
		t.Errorf("zero rows: %q, want NULL", got)
	}
	if got := scalar(t, w, "SELECT pga(1, column1) FROM "+vals+" WHERE column1 > 5"); got != "<nil>" {
		t.Errorf("all rows filtered: %q, want NULL", got)
	}
	if a.made != 0 {
		t.Errorf("the dispatcher made %d aggregates for empty input", a.made)
	}
}

func TestPgaErrors(t *testing.T) {
	_, w := openAgg(t)
	// An error of Step comes back unchanged, and the connection stays usable.
	_, err := queryAll(w, "SELECT pga(2, column1) FROM (VALUES (1), (3))")
	if pe := wantErr(t, err, pgerr.DivisionByZero); pe.Message != "division by zero" {
		t.Errorf("message = %q", pe.Message)
	}
	// An error of the dispatcher too.
	_, err = queryAll(w, "SELECT pga(99, column1) FROM (VALUES (1))")
	wantErr(t, err, pgerr.FeatureNotSupported)
	if got := scalar(t, w, "SELECT pga(3, column1) FROM (VALUES (1), (2))"); got != "3" {
		t.Errorf("after errors: %q", got)
	}
	// SQLite calls Value while it cleans up after the failed Step; its error must not replace the
	// error of the Step.
	_, err = queryAll(w, "SELECT pga(4, column1) FROM (VALUES (1), (2), (3))")
	if pe := wantErr(t, err, pgerr.DivisionByZero); pe.Message != "division by zero" {
		t.Errorf("Step then Value: message = %q", pe.Message)
	}
	// The first argument must be an OID.
	_, err = queryAll(w, "SELECT pga(0, column1) FROM (VALUES (1))")
	wantErr(t, err, pgerr.InternalError)
}

func TestPgaNeedsAgg(t *testing.T) {
	f := open(t)
	if _, err := queryAll(f.db.Writer(), "SELECT pga(1, 1)"); err == nil {
		t.Error("pga is registered without Options.Agg")
	}
}
