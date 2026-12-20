package session

import (
	"context"
	"database/sql/driver"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"github.com/LeanFoundry/pqlite/internal/sched"
	"github.com/LeanFoundry/pqlite/internal/sqlitex"
)

// TestPLLoopBoundedMemory: a loop over a large query holds a batch of its rows in Go, not all of them; a query with
// INTO is read for one row only; the body can write to the table that the loop reads, and the loop sees the rows
// that it started with.
func TestPLLoopBoundedMemory(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE TABLE plm_big (i int, pad text);
		INSERT INTO plm_big VALUES (1, repeat('x', 1000));
	`)
	for i := 0; i < 16; i++ {
		mustRun(t, s, `INSERT INTO plm_big SELECT i, pad FROM plm_big`)
	}
	var peak atomic.Uint64
	stop := make(chan struct{})
	go func() {
		var m runtime.MemStats
		for {
			select {
			case <-stop:
				return
			case <-time.After(2 * time.Millisecond):
				runtime.ReadMemStats(&m)
				if m.HeapInuse > peak.Load() {
					peak.Store(m.HeapInuse)
				}
			}
		}
	}()
	runtime.GC()
	var base runtime.MemStats
	runtime.ReadMemStats(&base)
	mustRun(t, s, `BEGIN`)
	c := mustRun(t, s, `DO $$ DECLARE r record; n int := 0; BEGIN FOR r IN SELECT i, pad FROM plm_big LOOP n := n + 1; EXIT WHEN n = 3; END LOOP; RAISE NOTICE '%', n; END $$`)
	close(stop)
	if len(c.notices) != 1 || c.notices[0].Message != "3" {
		t.Errorf("notices %v", c.notices)
	}
	// All the rows are 65 MB of padding alone.
	if grew := int64(peak.Load()) - int64(base.HeapInuse); grew > 40<<20 {
		t.Errorf("the heap grew by %d MB", grew>>20)
	}
	rows, err := s.write.Conn.Query(context.Background(), `SELECT count(*) FROM sqlite_temp_master WHERE name LIKE 'pqlite_c%'`)
	if err != nil {
		t.Fatal(err)
	}
	dest := make([]driver.Value, 1)
	if err := rows.Next(dest); err != nil || dest[0] != int64(0) {
		t.Errorf("temporary tables of the loop are left: %v, %v", dest[0], err)
	}
	rows.Close()
	mustRun(t, s, `ROLLBACK`)

	mustRun(t, s, `CREATE SEQUENCE plm_seq; CREATE TABLE plm_w (a int); INSERT INTO plm_w VALUES (1), (2), (3)`)
	mustRun(t, s, `DO $$ DECLARE v bigint; BEGIN SELECT nextval('plm_seq') INTO v FROM plm_big; END $$`)
	assertRows(t, rowsText(t, s, `SELECT last_value FROM plm_seq`), [][]string{{"1"}})
	c = mustRun(t, s, `DO $$ DECLARE r record; n int := 0; BEGIN FOR r IN SELECT a FROM plm_w ORDER BY a LOOP INSERT INTO plm_w VALUES (r.a + 10); UPDATE plm_w SET a = a WHERE a = r.a; n := n + 1; END LOOP; RAISE NOTICE '%', n; END $$`)
	if len(c.notices) != 1 || c.notices[0].Message != "3" {
		t.Errorf("notices %v", c.notices)
	}
	assertRows(t, rowsText(t, s, `SELECT count(*) FROM plm_w`), [][]string{{"6"}})
	// A STABLE function runs on a reader, which can keep the rows of a cursor as well.
	mustRun(t, s, `CREATE FUNCTION plm_sum() RETURNS int STABLE LANGUAGE plpgsql AS $$ DECLARE r record; n int := 0; BEGIN FOR r IN SELECT a FROM plm_w LOOP n := n + r.a; END LOOP; RETURN n; END $$`)
	assertRows(t, rowsText(t, s, `SELECT plm_sum()`), [][]string{{"42"}})
}

// tempCursors counts the temporary tables of loop cursors on conn.
func tempCursors(t *testing.T, conn *sqlitex.Conn) int64 {
	t.Helper()
	rows, err := conn.Query(context.Background(), `SELECT count(*) FROM sqlite_temp_master WHERE name LIKE 'pqlite_c%'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	dest := make([]driver.Value, 1)
	if err := rows.Next(dest); err != nil {
		t.Fatal(err)
	}
	return dest[0].(int64)
}

// A loop in a function that a row-scanning statement calls cannot drop its cursor table while that statement runs
// (SQLite refuses a DROP TABLE with another statement active). The table is dropped when the statement ends, and
// is not left on the connection for the next session, whose first cursor would find its name taken.
func TestPLLoopCursorOfNestedCallIsDropped(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE TABLE plm_n (id int);
		INSERT INTO plm_n VALUES (1), (2), (3);
		CREATE FUNCTION plm_loop(i int) RETURNS bigint LANGUAGE plpgsql AS $$
		DECLARE n bigint := 0; r record;
		BEGIN FOR r IN SELECT a.id FROM plm_n a, plm_n b WHERE a.id + b.id = i LOOP n := n + 1; END LOOP; RETURN n; END $$;
		CREATE FUNCTION plm_stable(i int) RETURNS bigint STABLE LANGUAGE plpgsql AS $$
		DECLARE n bigint := 0; r record;
		BEGIN FOR r IN SELECT a.id FROM plm_n a, plm_n b WHERE a.id + b.id = i LOOP n := n + 1; END LOOP; RETURN n; END $$`)
	assertRows(t, rowsText(t, s, `SELECT plm_stable(id + 1) FROM plm_n ORDER BY id`), [][]string{{"1"}, {"2"}, {"3"}})
	ctx := context.Background()
	var leases []*sched.Lease[*sqlitex.Conn]
	for i := 0; i < 2; i++ {
		l, err := s.sched.AcquireRead(ctx, sched.Budget{})
		if err != nil {
			t.Fatal(err)
		}
		leases = append(leases, l)
		if n := tempCursors(t, l.Conn); n != 0 {
			t.Errorf("read connection %d keeps %d cursor tables", i, n)
		}
	}
	for _, l := range leases {
		s.sched.Release(l)
	}

	// The same on the writer.
	mustRun(t, s, `BEGIN`)
	assertRows(t, rowsText(t, s, `SELECT plm_loop(id + 1) FROM plm_n ORDER BY id`), [][]string{{"1"}, {"2"}, {"3"}})
	assertRows(t, rowsText(t, s, `INSERT INTO plm_n SELECT plm_loop(id + 1) FROM plm_n RETURNING id`), [][]string{{"1"}, {"2"}, {"3"}})
	if n := tempCursors(t, s.write.Conn); n != 0 {
		t.Errorf("writer keeps %d cursor tables", n)
	}
	mustRun(t, s, `ROLLBACK`)
}
