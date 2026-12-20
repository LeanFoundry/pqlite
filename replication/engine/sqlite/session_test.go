package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"

	"github.com/LeanFoundry/pqlite/replication/engine"
)

func openDB(t *testing.T, name string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(t.TempDir(), name)+"?_pragma=journal_mode(WAL)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func TestRawHandle(t *testing.T) {
	ctx := context.Background()
	db := openDB(t, "a.db")
	c, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if err := withHandle(c, func(h handle) error { return nil }); err != nil {
		t.Fatal(err)
	}
}

func TestChangesetRoundTrip(t *testing.T) {
	ctx := context.Background()
	src, dst := openDB(t, "src.db"), openDB(t, "dst.db")
	const schema = `CREATE TABLE t(id INTEGER PRIMARY KEY, v TEXT, ts TEXT DEFAULT CURRENT_TIMESTAMP);
CREATE TABLE norowpk(a, b);`
	for _, d := range []*sql.DB{src, dst} {
		if _, err := d.ExecContext(ctx, schema); err != nil {
			t.Fatal(err)
		}
	}
	sc, _ := src.Conn(ctx)
	defer sc.Close()
	dc, _ := dst.Conn(ctx)
	defer dc.Close()

	// Take the handles once; calling the connection from inside the Raw
	// callback would deadlock on the driver connection lock.
	var sh, dh handle
	if err := withHandle(sc, func(h handle) error { sh = h; return nil }); err != nil {
		t.Fatal(err)
	}
	if err := withHandle(dc, func(h handle) error { dh = h; return nil }); err != nil {
		t.Fatal(err)
	}
	sess, err := newSession(sh)
	if err != nil {
		t.Fatal(err)
	}
	defer sess.close()
	tx, err := sc.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO t(v) VALUES ('x'),('y')`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO norowpk VALUES (1,2)`); err != nil {
		t.Fatal(err)
	}
	cs, err := sess.changeset()
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if len(cs) == 0 {
		t.Fatal("empty changeset")
	}
	var n int
	src.QueryRowContext(ctx, `SELECT count(*) FROM t`).Scan(&n)
	if n != 0 {
		t.Fatalf("rollback left %d rows", n)
	}

	apply := func() error {
		tx, err := dc.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		if err := applyChangeset(dh, cs, false); err != nil {
			return err
		}
		return tx.Commit()
	}
	if err := apply(); err != nil {
		t.Fatal(err)
	}
	var ts string
	var v string
	if err := dst.QueryRowContext(ctx, `SELECT count(*), max(ts), max(v) FROM t`).Scan(&n, &ts, &v); err != nil {
		t.Fatal(err)
	}
	if n != 2 || ts == "" || v != "y" {
		t.Fatalf("got n=%d ts=%q v=%q", n, ts, v)
	}
	dst.QueryRowContext(ctx, `SELECT count(*) FROM norowpk`).Scan(&n)
	if n != 1 {
		t.Fatalf("norowpk rows = %d", n)
	}
	// Second apply conflicts on the primary keys and must abort cleanly.
	if err := apply(); !errors.Is(err, engine.ErrChangeConflict) {
		t.Fatalf("second apply: %v, want conflict", err)
	}
}
