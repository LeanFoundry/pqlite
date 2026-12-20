package sqlitex

import (
	"context"
	"errors"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// TestCheckWithCallback is U1 of WP2.7: SQLite accepts the pgi and pgv callbacks in a CHECK
// constraint, evaluates them on every connection that writes the table, and gives the error of a
// failing callback back unchanged. trusted_schema must be on: sqlitex registers its functions
// without SQLITE_INNOCUOUS, and with it off SQLite refuses them in the schema.
func TestCheckWithCallback(t *testing.T) {
	f := open(t)
	w := f.db.Writer()
	exec(t, w, "CREATE TABLE t(a INTEGER CHECK (pgi(1, a) < 10), b INTEGER CHECK (pgv(1, b) < 10) NOT NULL, "+
		"c INTEGER CHECK (c < 100 OR pgi(2, c) IS NULL))")

	conns := map[string]*Conn{"writer": w}
	for i := 0; i < 2; i++ {
		r, err := f.db.OpenReader()
		if err != nil {
			t.Fatal(err)
		}
		conns["reader"+string(rune('0'+i))] = r
	}
	next := int64(0)
	for name, c := range conns {
		if got := scalar(t, c, "PRAGMA trusted_schema"); got != "1" {
			t.Errorf("%s: PRAGMA trusted_schema = %s, want 1", name, got)
		}
		next++
		ctx := context.Background()
		if _, err := c.Exec(ctx, "INSERT INTO t VALUES (?, ?, ?)", next, next, next); err != nil {
			t.Errorf("%s: valid row: %v", name, err)
		}
		for _, bad := range []string{"INSERT INTO t VALUES (11, 1, 1)", "INSERT INTO t VALUES (1, 11, 1)"} {
			_, err := c.Exec(ctx, bad)
			if pe := (*pgerr.Error)(nil); !errors.As(err, &pe) || pe.Code != pgerr.CheckViolation {
				t.Errorf("%s: %s: error %v, want %s", name, bad, err, pgerr.CheckViolation)
			}
		}
		// The callback runs only when the left operand of the OR does not decide.
		_, err := c.Exec(ctx, "INSERT INTO t VALUES (1, 1, 100)")
		pe, ok := err.(*pgerr.Error)
		if !ok || pe.Code != pgerr.DivisionByZero {
			t.Errorf("%s: failing callback in CHECK: error %v (%T), want the callback's error", name, err, err)
		}
	}
	if got := scalar(t, w, "SELECT count(*) FROM t"); got != "3" {
		t.Errorf("rows = %s, want 3", got)
	}
}
