package dml

import (
	"context"
	"database/sql/driver"
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/ddl"
)

// TestScratchIndexes: the copy of a table that a WITH statement reads (preImage) has the indexes of the table, so that a lookup by a
// key searches an index where it would scan the copy for each row.
func TestScratchIndexes(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.run("CREATE TABLE big (id int PRIMARY KEY, pad text, n int UNIQUE, m int)")
	e.run("CREATE INDEX big_m ON big (m) WHERE m > 0")
	e.run("CREATE INDEX big_e ON big ((n + 1))")
	rel := e.rel("big")
	create, err := ddl.ScratchDDL(ctx, e.x.Tx.Snapshot, rel, "pqlite_s")
	if err != nil {
		t.Fatal(err)
	}
	idx, err := ddl.ScratchIndexDDL(ctx, e.x.Tx.Snapshot, rel, "pqlite_s")
	if err != nil {
		t.Fatal(err)
	}
	if len(idx) < 4 {
		t.Fatalf("%d index statements %q, want one for each of the 4 indexes", len(idx), idx)
	}
	for _, sql := range append([]string{create}, idx...) {
		if _, err := e.x.Conn.Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	for _, col := range []string{"c1", "c3"} { // the key columns of the table, which PhysColumn numbers
		sql := "EXPLAIN QUERY PLAN SELECT * FROM temp.pqlite_s WHERE " + col + " = ?"
		rows, err := e.x.Conn.Query(ctx, sql, int64(1))
		if err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
		var plan []string
		dest := make([]driver.Value, 4)
		for rows.Next(dest) == nil {
			plan = append(plan, dest[3].(string))
		}
		rows.Close()
		if p := strings.Join(plan, "; "); !strings.Contains(p, "USING INDEX") && !strings.Contains(p, "USING COVERING INDEX") {
			t.Errorf("%s: plan %q has no search of an index", col, p)
		}
	}
}
