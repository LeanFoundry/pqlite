package rewrite_test

import (
	"context"
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/ddl"
	"github.com/LeanFoundry/pqlite/internal/rewrite"
)

// TestSnapshotCopyHasIndexes: the copy of a table that the main statement of a WITH statement reads in place of the table the
// statement changed is made with the indexes of the table, after the copy: a lookup by its key searches an index, where a copy
// without them is scanned for each row of the main statement.
func TestSnapshotCopyHasIndexes(t *testing.T) {
	e := newDMLEnv(t)
	snap := e.x.Tx.Snapshot
	e.rw.Scratch = func(ctx context.Context, relid uint32, name string) (string, error) {
		return ddl.ScratchDDL(ctx, snap, relid, name)
	}
	e.rw.ScratchIndexes = func(ctx context.Context, relid uint32, name string) ([]string, error) {
		return ddl.ScratchIndexDDL(ctx, snap, relid, name)
	}
	e.ddl(`CREATE TABLE si_t (id integer PRIMARY KEY, v integer)`)
	p, err := e.plan(`WITH b AS (UPDATE si_t SET v = v + 1 RETURNING id) SELECT (SELECT v FROM si_t WHERE id = b.id) FROM b`)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range p.Steps {
		if m, ok := s.(rewrite.Materialize); ok && m.Create != "" {
			if len(m.Indexes) != 1 || !strings.HasPrefix(m.Indexes[0], "CREATE INDEX temp."+m.Into+"_i") {
				t.Errorf("copy %s: indexes %q, want the one of the primary key", m.Into, m.Indexes)
			}
			return
		}
	}
	t.Errorf("no copy of the table in the plan")
}
