package catalog

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/sqlitex"
)

// begin starts a write transaction on the writer and a Tx over it; end commits or rolls it back and
// ends the Tx.
func begin(t testing.TB, c *Cache, w *sqlitex.Conn) *Tx {
	t.Helper()
	exec(t, w, "BEGIN IMMEDIATE")
	tx, err := c.BeginWrite(context.Background(), w)
	if err != nil {
		t.Fatal(err)
	}
	return tx
}

func end(t testing.TB, tx *Tx, w *sqlitex.Conn, how string) {
	t.Helper()
	exec(t, w, how)
	tx.End()
}

func insertNS(t testing.TB, tx *Tx, name string) uint32 {
	t.Helper()
	oid, err := tx.InsertNamespace(context.Background(), name, 10)
	if err != nil {
		t.Fatal(err)
	}
	return oid
}

// nsIn looks name up in a snapshot and reports its OID, 0 when absent.
func nsIn(t testing.TB, s *Snapshot, name string) uint32 {
	t.Helper()
	n, err := s.NamespaceByName(context.Background(), name)
	if err != nil {
		t.Fatal(err)
	}
	if n == nil {
		return 0
	}
	return n.OID
}

// peek looks name up on a new reader that it closes again, and returns the OID (0 when absent) and
// the snapshot's version.
func peek(t testing.TB, db *sqlitex.DB, c *Cache, name string) (uint32, int64) {
	t.Helper()
	r, err := db.OpenReader()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	s, err := c.Begin(context.Background(), r)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	return nsIn(t, s, name), s.Version()
}

// In autocommit the version bump and the write would commit apart, and a reader between them would
// cache the old rows under the new version.
func TestBeginWriteNeedsTransaction(t *testing.T) {
	db := newDB(t)
	w := db.Writer()
	c := NewCache(2 << 20)
	if _, err := c.BeginWrite(context.Background(), w); err == nil {
		t.Fatal("BeginWrite in autocommit succeeded")
	}
	tx := begin(t, c, w)
	insertNS(t, tx, "bw")
	end(t, tx, w, "COMMIT")
}

func TestOverlayIsolation(t *testing.T) {
	db := newDB(t)
	w := db.Writer()
	c := NewCache(2 << 20)
	s0, _ := reader(t, db, c)
	v0 := s0.Version()
	if got := nsIn(t, s0, "ov"); got != 0 {
		t.Fatalf("ov exists: %d", got)
	}

	tx := begin(t, c, w)
	if oid := insertNS(t, tx, "ov"); oid != 16384 {
		t.Fatalf("InsertNamespace returned %d, want 16384", oid)
	}
	if got := nsIn(t, tx.Snapshot, "ov"); got != 16384 {
		t.Errorf("the Tx does not see ov: %d", got)
	}
	if got, v := peek(t, db, c, "ov"); got != 0 || v != v0 {
		t.Errorf("a reader during the write sees ov = %d at version %d, want 0 at %d", got, v, v0)
	}
	end(t, tx, w, "COMMIT")
	if got, v := peek(t, db, c, "ov"); got != 16384 || v != v0+1 {
		t.Errorf("after COMMIT a reader sees ov = %d at version %d, want 16384 at %d", got, v, v0+1)
	}

	tx = begin(t, c, w)
	rb := insertNS(t, tx, "rb")
	if got := nsIn(t, tx.Snapshot, "rb"); got != rb {
		t.Errorf("the Tx does not see rb: %d", got)
	}
	end(t, tx, w, "ROLLBACK")
	if got, v := peek(t, db, c, "rb"); got != 0 || v != v0+1 {
		t.Errorf("after ROLLBACK a reader sees rb = %d at version %d, want 0 at %d", got, v, v0+1)
	}

	hw := c.hw.Load()
	tx = begin(t, c, w)
	if next := insertNS(t, tx, "again"); next <= rb {
		t.Errorf("the OID after the rolled-back one is %d, want more than %d", next, rb)
	}
	exec(t, w, "SAVEPOINT s")
	insertNS(t, tx, "sp")
	exec(t, w, "ROLLBACK TO s")
	tx.Invalidate()
	if got := nsIn(t, tx.Snapshot, "sp"); got != 0 {
		t.Errorf("the Tx still sees sp after ROLLBACK TO: %d", got)
	}
	insertNS(t, tx, "x2")
	end(t, tx, w, "COMMIT")
	x2, v := peek(t, db, c, "x2")
	if again, _ := peek(t, db, c, "again"); v != hw+1 || x2 == 0 || again == 0 {
		t.Errorf("after COMMIT x2 = %d, again = %d at version %d, want both at %d", x2, again, v, hw+1)
	}
	if sp, _ := peek(t, db, c, "sp"); sp != 0 {
		t.Errorf("sp exists after ROLLBACK TO: %d", sp)
	}

	// A savepoint taken before the first write: ROLLBACK TO undoes the version bump too, so the next
	// write must redo it.
	hw = c.hw.Load()
	tx = begin(t, c, w)
	exec(t, w, "SAVEPOINT s")
	insertNS(t, tx, "sp2")
	exec(t, w, "ROLLBACK TO s")
	tx.Invalidate()
	insertNS(t, tx, "x3")
	end(t, tx, w, "COMMIT")
	x3, v := peek(t, db, c, "x3")
	if sp2, _ := peek(t, db, c, "sp2"); v != hw+1 || x3 == 0 || sp2 != 0 {
		t.Errorf("after COMMIT x3 = %d, sp2 = %d at version %d, want x3 and no sp2 at %d", x3, sp2, v, hw+1)
	}
	if got := scalar(t, w, `SELECT value FROM pqlite_meta WHERE key = 'catalog_version'`); got != hw+1 {
		t.Errorf("committed catalog_version = %v, want %d", got, hw+1)
	}
}

func TestNewOID(t *testing.T) {
	ctx := context.Background()
	db := newDB(t)
	w := db.Writer()
	tx := begin(t, NewCache(2<<20), w)
	for _, want := range []uint32{16384, 16385} {
		if got, err := tx.NewOID(ctx); err != nil || got != want {
			t.Fatalf("NewOID = %d, %v, want %d", got, err, want)
		}
	}
	if got := scalar(t, w, `SELECT value FROM pqlite_meta WHERE key = 'next_oid'`); got != int64(16386) {
		t.Errorf("next_oid = %v, want 16386", got)
	}
	exec(t, w, `UPDATE pqlite_meta SET value = 4294967296 WHERE key = 'next_oid'`)
	_, err := tx.NewOID(ctx)
	var pe *pgerr.Error
	if !errors.As(err, &pe) || pe.Code != pgerr.InternalError || !strings.Contains(pe.Message, "OID counter exhausted") {
		t.Errorf("NewOID past 4294967295 gave %v, want XX000 OID counter exhausted", err)
	}
	end(t, tx, w, "ROLLBACK")
}

func TestRollbackThenCommit(t *testing.T) {
	ctx := context.Background()
	db := newDB(t)
	w := db.Writer()
	c := NewCache(2 << 20)
	a := begin(t, c, w)
	insertNS(t, a, "rb")
	va := a.Version()
	if _, err := c.Begin(ctx, w); err == nil {
		t.Error("Begin on a connection with an open Tx succeeded")
	}
	end(t, a, w, "ROLLBACK")
	if s, err := c.Begin(ctx, w); err != nil {
		t.Errorf("Begin after End: %v", err)
	} else {
		s.Close()
	}

	b := begin(t, c, w)
	insertNS(t, b, "other")
	vb := b.Version()
	end(t, b, w, "COMMIT")
	if vb <= va {
		t.Errorf("version of B is %d, want more than A's %d", vb, va)
	}
	other, v := peek(t, db, c, "other")
	if rb, _ := peek(t, db, c, "rb"); other == 0 || rb != 0 || v != vb {
		t.Errorf("a reader sees other = %d, rb = %d at version %d, want other, no rb at %d", other, rb, v, vb)
	}
}

// A write Tx has its own generation, and the budget covers it.
func TestTxByteBudget(t *testing.T) {
	ctx := context.Background()
	const capBytes = 512 << 10
	db := newDB(t)
	w := db.Writer()
	c := NewCache(capBytes)
	s, r := reader(t, db, c)
	tx := begin(t, c, w)
	insertNS(t, tx, "budget")
	for i, o := range oids(t, r, `SELECT oid FROM pg_proc LIMIT 2000`) {
		for _, v := range []*Snapshot{s, tx.Snapshot} {
			if _, err := v.Proc(ctx, o); err != nil {
				t.Fatal(err)
			}
		}
		if c.Bytes() > capBytes {
			t.Fatalf("after %d objects Bytes() = %d, over the cap %d", i, c.Bytes(), capBytes)
		}
	}
	if tx.gen.bytes == 0 {
		t.Error("the Tx cached nothing")
	}
	end(t, tx, w, "ROLLBACK")
	if c.Bytes() != s.gen.bytes {
		t.Errorf("after End Bytes() = %d, want the shared generation's %d", c.Bytes(), s.gen.bytes)
	}
}

func TestRecordDependencies(t *testing.T) {
	ctx := context.Background()
	db := newDB(t)
	w := db.Writer()
	tx := begin(t, NewCache(2<<20), w)
	nsp := insertNS(t, tx, "dep")
	dep := ObjectAddress{ClassID: 1259, ObjectID: 16400}
	// Type 23 is pinned, so it gets no row.
	if err := tx.RecordDependencies(ctx, dep, DepNormal, ObjectAddress{ClassID: 2615, ObjectID: nsp}, ObjectAddress{ClassID: 1247, ObjectID: 23}); err != nil {
		t.Fatal(err)
	}
	count := func() int64 { return scalar(t, w, `SELECT count(*) FROM pg_depend WHERE objid = 16400`).(int64) }
	if got := count(); got != 1 {
		t.Fatalf("%d pg_depend rows, want 1", got)
	}
	r := rows(t, w, `SELECT classid, objsubid, refclassid, refobjid, refobjsubid, deptype FROM pg_depend WHERE objid = 16400`)[0]
	if r[0] != int64(1259) || r[1] != int64(0) || r[2] != int64(2615) || r[3] != int64(nsp) || r[4] != int64(0) || r[5] != "n" {
		t.Errorf("pg_depend row %v", r)
	}
	// The public schema is not pinned.
	if err := tx.RecordDependencies(ctx, dep, DepAuto, ObjectAddress{ClassID: 2615, ObjectID: 2200}); err != nil {
		t.Fatal(err)
	}
	if got := count(); got != 2 {
		t.Errorf("%d pg_depend rows, want 2", got)
	}
	end(t, tx, w, "ROLLBACK")
}

func TestIsPinned(t *testing.T) {
	for _, c := range []struct {
		class, oid uint32
		want       bool
	}{
		{1247, 23, true},     // int4
		{1247, 11999, true},  // the last initdb OID
		{1247, 12000, false}, // FirstUnpinnedObjectId
		{1259, 16384, false}, // a user object
		{2615, 11, true},     // pg_catalog
		{2615, 2200, false},  // public is not pinned
		{1262, 1, false},     // no database is pinned
		{2613, 5, false},     // a large object is not pinned
		{1259, 1259, true},   // pg_class itself
		{2615, 4294967295, false},
	} {
		if got := IsPinned(c.class, c.oid); got != c.want {
			t.Errorf("IsPinned(%d, %d) = %v, want %v", c.class, c.oid, got, c.want)
		}
	}
}

// Writing is true from the first catalog write of a Tx to its End, whether it commits or rolls back (S3-3).
func TestWriting(t *testing.T) {
	db := newDB(t)
	w := db.Writer()
	c := NewCache(2 << 20)
	tx := begin(t, c, w)
	if c.Writing() {
		t.Error("Writing before the Tx has written")
	}
	insertNS(t, tx, "wr")
	if !c.Writing() {
		t.Error("not Writing after a catalog write")
	}
	end(t, tx, w, "ROLLBACK")
	if c.Writing() {
		t.Error("Writing after the Tx has ended")
	}
}
