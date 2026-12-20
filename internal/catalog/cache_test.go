package catalog

import (
	"context"
	"runtime"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/sqlitex"
)

// reader opens a read connection and takes a snapshot on it. Both are closed at the end of the test.
func reader(t testing.TB, db *sqlitex.DB, c *Cache) (*Snapshot, *sqlitex.Conn) {
	t.Helper()
	r, err := db.OpenReader()
	if err != nil {
		t.Fatal(err)
	}
	s, err := c.Begin(context.Background(), r)
	if err != nil {
		r.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close(); r.Close() })
	return s, r
}

// oids returns the first column of a query as OIDs.
func oids(t testing.TB, c *sqlitex.Conn, sql string) []uint32 {
	t.Helper()
	var out []uint32
	for _, r := range rows(t, c, sql) {
		out = append(out, uint32(r[0].(int64)))
	}
	return out
}

func heapInUse() uint64 {
	var m runtime.MemStats
	runtime.GC()
	runtime.GC()
	runtime.ReadMemStats(&m)
	return m.HeapAlloc
}

func TestCacheCap(t *testing.T) {
	ctx := context.Background()
	db := newDB(t)
	r, err := db.OpenReader()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	procs := oids(t, r, `SELECT oid FROM pg_proc`)
	opers := oids(t, r, `SELECT oid FROM pg_operator`)
	types := oids(t, r, `SELECT oid FROM pg_type`)
	classes := oids(t, r, `SELECT oid FROM pg_class`)
	var casts [][2]uint32
	for _, row := range rows(t, r, `SELECT castsource, casttarget FROM pg_cast`) {
		casts = append(casts, [2]uint32{uint32(row[0].(int64)), uint32(row[1].(int64))})
	}
	for _, capBytes := range []int{2 << 20, 256 << 10} {
		t.Run(byteName(capBytes), func(t *testing.T) {
			before := heapInUse()
			c := NewCache(capBytes)
			s, err := c.Begin(ctx, r)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			n := 0
			look := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
				if n++; n%500 == 0 && c.Bytes() > capBytes {
					t.Fatalf("after %d lookups Bytes() = %d, over the cap %d", n, c.Bytes(), capBytes)
				}
			}
			for _, o := range procs {
				_, err := s.Proc(ctx, o)
				look(err)
			}
			for _, o := range opers {
				_, err := s.Operator(ctx, o)
				look(err)
			}
			for _, o := range types {
				_, err := s.Type(ctx, o)
				look(err)
			}
			for _, p := range casts {
				_, err := s.Cast(ctx, p[0], p[1])
				look(err)
			}
			for _, o := range classes {
				_, err := s.Class(ctx, o)
				look(err)
				_, err = s.Attributes(ctx, o)
				look(err)
			}
			if n < 5000 {
				t.Fatalf("%d lookups, want at least 5000", n)
			}
			t.Logf("%d lookups, %d bytes, %d evictions", n, c.Bytes(), c.evictions)
			if c.Bytes() > capBytes {
				t.Errorf("Bytes() = %d, over the cap %d", c.Bytes(), capBytes)
			}
			if c.Bytes() < capBytes/10*9 {
				t.Errorf("Bytes() = %d, under 90%% of the cap %d", c.Bytes(), capBytes)
			}
			if c.evictions == 0 {
				t.Error("no entry was evicted")
			}
			after := heapInUse()
			runtime.KeepAlive(c)
			if after > before+uint64(capBytes) {
				t.Errorf("heap grew by %d bytes, over the cap %d: raise entryOverhead", after-before, capBytes)
			}
		})
	}
}

func byteName(n int) string {
	if n >= 1<<20 {
		return "2MB"
	}
	return "256KB"
}

func TestCacheReferences(t *testing.T) {
	ctx := context.Background()
	db := newDB(t)
	c := NewCache(64 << 10)
	s, r := reader(t, db, c)
	p1, err := s.Proc(ctx, 1258)
	if err != nil {
		t.Fatal(err)
	}
	p2, err := s.Proc(ctx, 1258)
	if err != nil {
		t.Fatal(err)
	}
	if p1 == nil || p1 != p2 {
		t.Fatalf("two lookups gave %p and %p, want one pointer", p1, p2)
	}
	for _, o := range oids(t, r, `SELECT oid FROM pg_proc`) {
		if _, err := s.Proc(ctx, o); err != nil {
			t.Fatal(err)
		}
	}
	if c.evictions == 0 {
		t.Fatal("no entry was evicted")
	}
	p3, err := s.Proc(ctx, 1258)
	if err != nil {
		t.Fatal(err)
	}
	if p3 == p1 {
		t.Error("the entry was not evicted")
	}
	if p1.Name != "textcat" || p3.Name != "textcat" {
		t.Errorf("names %q and %q, want textcat", p1.Name, p3.Name)
	}
}

// TestByteBudget: a shared generation and a private one (a snapshot older than the cache) together
// stay within the cap. TestTxByteBudget adds a write Tx.
func TestByteBudget(t *testing.T) {
	ctx := context.Background()
	const capBytes = 512 << 10
	db := newDB(t)
	c := NewCache(capBytes)
	// r1 pins version v; a commit makes v+1; s2 shares the new generation, so r1 gets a private one.
	r1, err := db.OpenReader()
	if err != nil {
		t.Fatal(err)
	}
	defer r1.Close()
	exec(t, r1, "BEGIN")
	scalar(t, r1, `SELECT count(*) FROM pg_proc`)
	exec(t, db.Writer(), `UPDATE pqlite_meta SET value = value + 1 WHERE key = 'catalog_version'`)
	s2, _ := reader(t, db, c)
	s1, err := c.Begin(ctx, r1)
	if err != nil {
		t.Fatal(err)
	}
	defer s1.Close()
	if s1.Version() >= s2.Version() || s1.gen == s2.gen {
		t.Fatalf("versions %d and %d, the old snapshot must have its own generation", s1.Version(), s2.Version())
	}
	for i, o := range oids(t, r1, `SELECT oid FROM pg_proc LIMIT 2000`) {
		for _, s := range []*Snapshot{s1, s2} {
			if _, err := s.Proc(ctx, o); err != nil {
				t.Fatal(err)
			}
		}
		if c.Bytes() > capBytes {
			t.Fatalf("after %d objects Bytes() = %d, over the cap %d", i, c.Bytes(), capBytes)
		}
	}
	if s1.gen.bytes == 0 && s2.gen.bytes == 0 {
		t.Error("nothing was cached")
	}
	s1.Close()
	s2.Close()
	if c.Bytes() > capBytes {
		t.Errorf("after closing, Bytes() = %d", c.Bytes())
	}
}

// Replacing the shared generation gives its bytes back.
func TestReplacedGenerationReleased(t *testing.T) {
	ctx := context.Background()
	db := newDB(t)
	w := db.Writer()
	c := NewCache(2 << 20)
	s, r := reader(t, db, c)
	for _, o := range oids(t, r, `SELECT oid FROM pg_proc LIMIT 50`) {
		if _, err := s.Proc(ctx, o); err != nil {
			t.Fatal(err)
		}
	}
	if c.Bytes() == 0 {
		t.Fatal("nothing was cached")
	}
	tx := begin(t, c, w)
	insertNS(t, tx, "next")
	end(t, tx, w, "COMMIT")
	s2, _ := reader(t, db, c)
	if s2.Version() == s.Version() {
		t.Fatalf("both snapshots are at version %d", s.Version())
	}
	if got, want := c.Bytes(), s2.gen.bytes; got != want {
		t.Errorf("after the generation was replaced Bytes() = %d, want the new generation's %d", got, want)
	}
}

// An old snapshot, a write Tx and the shared generation hold bytes at once under a small cap. The
// total stays within it, and a lookup in one generation evicts only that generation's entries.
func TestGenerationsEvictOwnEntries(t *testing.T) {
	ctx := context.Background()
	const capBytes = 128 << 10
	db := newDB(t)
	w := db.Writer()
	c := NewCache(capBytes)
	r1, err := db.OpenReader()
	if err != nil {
		t.Fatal(err)
	}
	defer r1.Close()
	exec(t, r1, "BEGIN")
	scalar(t, r1, `SELECT count(*) FROM pg_proc`)
	exec(t, w, `UPDATE pqlite_meta SET value = value + 1 WHERE key = 'catalog_version'`)
	shared, _ := reader(t, db, c)
	old, err := c.Begin(ctx, r1)
	if err != nil {
		t.Fatal(err)
	}
	defer old.Close()
	tx := begin(t, c, w)
	defer end(t, tx, w, "ROLLBACK")
	insertNS(t, tx, "own")
	snaps := []*Snapshot{shared, old, tx.Snapshot}
	if shared.gen == old.gen || shared.gen == tx.gen || old.gen == tx.gen {
		t.Fatal("the three snapshots must have three generations")
	}
	for i, o := range oids(t, r1, `SELECT oid FROM pg_proc LIMIT 2000`) {
		cur := snaps[i%3]
		var bytes, n [3]int
		for j, s := range snaps {
			bytes[j], n[j] = s.gen.bytes, len(s.gen.m)
		}
		if _, err := cur.Proc(ctx, o); err != nil {
			t.Fatal(err)
		}
		for j, s := range snaps {
			if s != cur && (s.gen.bytes != bytes[j] || len(s.gen.m) != n[j]) {
				t.Fatalf("lookup %d in generation %d changed generation %d: %d bytes in %d entries, was %d in %d",
					i, i%3, j, s.gen.bytes, len(s.gen.m), bytes[j], n[j])
			}
		}
		if c.Bytes() > capBytes {
			t.Fatalf("after %d lookups Bytes() = %d, over the cap %d", i, c.Bytes(), capBytes)
		}
	}
	sum := 0
	for j, s := range snaps {
		if s.gen.bytes == 0 {
			t.Errorf("generation %d holds nothing", j)
		}
		sum += s.gen.bytes
	}
	if sum != c.Bytes() {
		t.Errorf("the generations hold %d bytes, Bytes() = %d", sum, c.Bytes())
	}
	if c.evictions == 0 {
		t.Error("no entry was evicted")
	}
}

// Trim gives the shared generation's bytes back, and the next snapshot starts a fresh generation at
// the same version.
func TestTrim(t *testing.T) {
	ctx := context.Background()
	db := newDB(t)
	c := NewCache(2 << 20)
	s, r := reader(t, db, c)
	for _, o := range oids(t, r, `SELECT oid FROM pg_proc LIMIT 50`) {
		if _, err := s.Proc(ctx, o); err != nil {
			t.Fatal(err)
		}
	}
	if c.Bytes() == 0 {
		t.Fatal("nothing was cached")
	}
	c.Trim()
	if c.Bytes() != 0 {
		t.Errorf("after Trim Bytes() = %d, want 0", c.Bytes())
	}
	if _, err := s.Proc(ctx, 1); err != nil { // the open snapshot reads without caching
		t.Fatal(err)
	}
	s2, _ := reader(t, db, c)
	if s2.Version() != s.Version() {
		t.Errorf("version %d after Trim, want %d", s2.Version(), s.Version())
	}
	if _, err := s2.Proc(ctx, 1); err != nil {
		t.Fatal(err)
	}
	if c.Bytes() == 0 {
		t.Error("the new snapshot does not cache")
	}
}
