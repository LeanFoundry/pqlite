package sqlitex

import (
	"database/sql/driver"
	"strings"
	"testing"
)

// TestLimitFunctionOverParameter is U4 of WP2.9: SQLite accepts a function call over a bound
// parameter, and a scalar sub-select, in LIMIT and OFFSET, and a callback error comes back
// unchanged.
func TestLimitFunctionOverParameter(t *testing.T) {
	f := open(t)
	w := f.db.Writer()
	rows := func(sql string, args ...driver.Value) string {
		t.Helper()
		got, err := queryAll(w, sql, args...)
		if err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
		return strings.Join(got, ",")
	}
	// fnSum(a, 1) is a+1: LIMIT 3 OFFSET 2.
	if got := rows("SELECT value FROM gs(1, 10) LIMIT pgv(1, ?1, 1) OFFSET pgv(1, ?2, 1)", int64(2), int64(1)); got != "3,4,5" {
		t.Errorf("function over parameters: %s, want 3,4,5", got)
	}
	if got := rows("SELECT value FROM gs(1, 10) LIMIT pgv(1, ?1, 1) OFFSET pgv(1, ?1, 7)", int64(2)); got != "10" {
		t.Errorf("same parameter twice: %s, want 10", got)
	}
	if got := rows("SELECT value FROM gs(1, 10) LIMIT (SELECT pgv(1, 1, 1)) OFFSET (SELECT 3)"); got != "4,5" {
		t.Errorf("sub-select: %s, want 4,5", got)
	}
	_, err := queryAll(w, "SELECT value FROM gs(1, 10) LIMIT pgv(2, ?1)", int64(1))
	if err == nil || !strings.Contains(err.Error(), "division by zero") {
		t.Errorf("callback error in LIMIT: %v, want division by zero", err)
	}
}
