package catalog

import (
	"context"
	"testing"
)

// insertTempClass adds a temporary relation with the OID oid in a write Tx and returns the name of its SQLite table.
func insertTempClass(t *testing.T, tx *Tx, oid uint32) string {
	t.Helper()
	ctx := context.Background()
	ns := insertNS(t, tx, "pg_temp_9")
	cl := *must(tx.Class(ctx, 1259))
	cl.OID, cl.Name, cl.Namespace, cl.Persistence = oid, "tmp_x", ns, 't'
	if err := tx.InsertClass(ctx, &cl); err != nil {
		t.Fatal(err)
	}
	return PhysTable(&cl)
}

// A temporary relation counts as one (IsTemp) while its pg_class row is there: a ROLLBACK that takes the row back, or
// a COMMIT that keeps it, ends the Tx with the right answer, so that the OID of a rolled-back table is a regular
// table when it is used again.
func TestIsTempAfterRollback(t *testing.T) {
	db := newDB(t)
	w := db.Writer()
	c := NewCache(2 << 20)

	tx := begin(t, c, w)
	table := insertTempClass(t, tx, 45000)
	if !c.IsTemp(table) {
		t.Fatalf("%s is not temporary inside its transaction", table)
	}
	end(t, tx, w, "ROLLBACK")
	if c.IsTemp(table) {
		t.Fatalf("%s is still temporary after the ROLLBACK that took its row back", table)
	}

	tx = begin(t, c, w)
	table = insertTempClass(t, tx, 45001)
	end(t, tx, w, "COMMIT")
	if !c.IsTemp(table) {
		t.Fatalf("%s is not temporary after COMMIT", table)
	}
}

// Reset forgets the temporary relations: the database it follows is another one.
func TestIsTempAfterReset(t *testing.T) {
	db := newDB(t)
	w := db.Writer()
	c := NewCache(2 << 20)
	tx := begin(t, c, w)
	table := insertTempClass(t, tx, 45002)
	end(t, tx, w, "COMMIT")
	c.Reset()
	if c.IsTemp(table) {
		t.Fatalf("%s is still temporary after Reset", table)
	}
}
