package catalog

import (
	"context"
	"database/sql/driver"
	"fmt"
	"io"
	"math"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/sqlitex"
)

// Tx is the write handle of one write transaction on the writer connection, and a Snapshot that
// reads the transaction's own uncommitted rows. SQLite holds those rows and WAL hides them from
// readers; the Tx keeps only a private generation of the cache. The first write sets catalog_version
// to a version no other catalog state in this process has had, so that a commit makes the shared
// cache start a new generation and a rollback leaves it alone.
type Tx struct {
	*Snapshot
	base int64 // catalog_version when the Tx began
	wv   int64 // the version the Tx writes; 0 before its first write
	n    int   // the catalog writes so far, see Writes

	// temps are the relations that InsertClass added as temporary and DeleteClass deleted: End takes each out of the
	// temporary ones (IsTemp) if its row is not there, whether the row was deleted or its insert rolled back.
	temps []tempRel
}

// tempRel is a relation of Tx.temps: its OID and the SQLite table that IsTemp knows it by.
type tempRel struct {
	oid   uint32
	table string
}

// BeginWrite starts a Tx on w, which is inside BEGIN IMMEDIATE. The connection counts as written
// until End, and Cache.Begin refuses it.
func (c *Cache) BeginWrite(ctx context.Context, w *sqlitex.Conn) (*Tx, error) {
	if !w.InTransaction() {
		return nil, pgerr.New(pgerr.InternalError, "catalog: BeginWrite outside a transaction")
	}
	c.mu.Lock()
	if c.dirty[w] {
		c.mu.Unlock()
		return nil, pgerr.New(pgerr.InternalError, "catalog: the connection already has an open write Tx")
	}
	c.dirty[w] = true
	c.mu.Unlock()
	s, err := c.begin(ctx, w)
	if err != nil {
		c.mu.Lock()
		delete(c.dirty, w)
		c.mu.Unlock()
		return nil, err
	}
	s.enums = &uncommittedEnums{}
	return &Tx{Snapshot: s, base: s.version}, nil
}

// End finishes the Tx. Call it after COMMIT or ROLLBACK: without it the connection stays marked as
// written, and Cache.Begin on it fails.
func (t *Tx) End() {
	for _, rel := range t.temps {
		r, err := t.conn.Query(context.Background(), `SELECT 1 FROM pg_class WHERE oid = ?`, id(rel.oid))
		if err != nil {
			continue
		}
		if r.Next(make([]driver.Value, 1)) == io.EOF {
			t.c.temp.Delete(rel.table)
		}
		r.Close()
	}
	if t.wv != 0 {
		t.c.writers.Add(-1)
	}
	t.c.mu.Lock()
	delete(t.c.dirty, t.conn)
	t.c.mu.Unlock()
	t.Close()
}

// reset gives the Tx an empty private generation at its current version.
func (t *Tx) reset() {
	c := t.c
	c.mu.Lock()
	defer c.mu.Unlock()
	if t.private {
		c.release(t.gen)
	}
	t.gen, t.private = c.newGen(t.version, min(privateCap, c.cap)), true
}

// Invalidate drops the Tx's cached rows. The session calls it after ROLLBACK TO, which may have
// undone writes the Tx cached.
func (t *Tx) Invalidate() {
	if t.wv != 0 {
		t.reset()
	}
}

// Exec runs a catalog write: the only way to write one. Every write sets the version again, so that
// the bump a savepoint undid is redone, and clears the Tx's cache.
func (t *Tx) Exec(ctx context.Context, sql string, args ...driver.Value) (int64, error) {
	if t.wv == 0 {
		t.wv = max(t.base, t.c.hw.Load()) + 1
		raise(&t.c.hw, t.wv)
		t.c.writers.Add(1)
	}
	if _, err := t.conn.Exec(ctx, `UPDATE pqlite_meta SET value = ? WHERE key = 'catalog_version'`, t.wv); err != nil {
		return 0, err
	}
	t.version = t.wv
	t.n++
	t.reset()
	return t.conn.Exec(ctx, sql, args...)
}

// Changed reports whether Exec has run: the Tx has written, or tried to write, a catalog.
func (t *Tx) Changed() bool { return t.wv != 0 }

// Writes counts the catalog writes that the Tx has run, those that a savepoint undid included.
func (t *Tx) Writes() int { return t.n }

// NewOID returns an unused OID, from the Cache's floor: 16384 unless SetOIDFloor says otherwise. The
// counter is in pqlite_meta, so a rollback takes it back; the cache remembers the highest OID
// returned, so that a rolled-back OID is never returned again, as PostgreSQL never does.
func (t *Tx) NewOID(ctx context.Context) (uint32, error) {
	r, err := t.conn.Query(ctx, `UPDATE pqlite_meta SET value = max(value, ?, ?) + 1 WHERE key = 'next_oid' RETURNING value - 1`,
		t.c.oidFloor.Load(), t.c.oidHW.Load()+1)
	if err != nil {
		return 0, fmt.Errorf("catalog: allocating an OID: %w", err)
	}
	defer r.Close()
	dest := make([]driver.Value, 1)
	if err := r.Next(dest); err != nil {
		if err == io.EOF {
			err = fmt.Errorf("pqlite_meta has no next_oid")
		}
		return 0, fmt.Errorf("catalog: allocating an OID: %w", err)
	}
	oid, ok := dest[0].(int64)
	if !ok {
		return 0, fmt.Errorf("catalog: next_oid is %v, want an integer", dest[0])
	}
	if oid > math.MaxUint32 {
		return 0, pgerr.New(pgerr.InternalError, "OID counter exhausted")
	}
	raise(&t.c.oidHW, oid)
	return uint32(oid), nil
}

// InsertNamespace creates a schema and returns its OID.
func (t *Tx) InsertNamespace(ctx context.Context, name string, owner uint32) (uint32, error) {
	oid, err := t.NewOID(ctx)
	if err != nil {
		return 0, err
	}
	if _, err := t.Exec(ctx, `INSERT INTO pg_namespace (oid, nspname, nspowner) VALUES (?, ?, ?)`, int64(oid), name, int64(owner)); err != nil {
		return 0, err
	}
	return oid, nil
}
