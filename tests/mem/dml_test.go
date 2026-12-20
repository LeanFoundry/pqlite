package mem

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/LeanFoundry/pqlite/tests/harness"
)

// fill creates table with columns (id, b) and millions × 1,000,000 rows: a 1000-row table k from one
// multi-row VALUES, then one INSERT ... SELECT over k × k per million. id runs from 0, and b is
// rows-1-id, so b sorts the rows in the reverse of their order on disk.
func fill(t *testing.T, ctx context.Context, c *pgconn.PgConn, table string, millions int) {
	t.Helper()
	vals := make([]string, 1000)
	for i := range vals {
		vals[i] = fmt.Sprintf("(%d)", i)
	}
	stmts := []string{
		"CREATE TABLE IF NOT EXISTS k (x integer)",
		"DELETE FROM k",
		"INSERT INTO k VALUES " + strings.Join(vals, ", "),
		"CREATE TABLE " + table + " (id integer, b integer)",
	}
	for m := range millions {
		stmts = append(stmts, fmt.Sprintf("INSERT INTO %s SELECT %d + a.x * 1000 + b.x, %d - (%d + a.x * 1000 + b.x) FROM k a, k b",
			table, m*1000000, millions*1000000-1, m*1000000))
	}
	for _, s := range stmts {
		if err := harness.Exec(ctx, c, s); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
	}
}

// rows runs sql and counts its rows, reading and discarding each, and keeps the first and last.
func rows(ctx context.Context, c *pgconn.PgConn, sql string) (n int, first, last string, err error) {
	mrr := c.Exec(ctx, sql)
	for mrr.NextResult() {
		r := mrr.ResultReader()
		for r.NextRow() {
			v := r.Values()
			s := fmt.Sprintf("%s|%s", v[0], v[len(v)-1])
			if n == 0 {
				first = s
			}
			last = s
			n++
		}
		if _, err := r.Close(); err != nil {
			mrr.Close()
			return n, first, last, err
		}
	}
	return n, first, last, mrr.Close()
}

func checkHWM(t *testing.T, srv *harness.Server, what string) {
	t.Helper()
	hwm, err := srv.HWM()
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%s: VmHWM %.1f MB", what, float64(hwm)/mb)
	if hwm > 128*mb {
		t.Errorf("VmHWM %d MB with %s, want at most 128 MB", hwm/mb, what)
	}
	if srv.WatchdogFired() {
		t.Error("the watchdog killed the server")
	}
}

// TestManyReaders runs SELECT * over 1,000,000 rows on 128 sessions at once; each reads every row or
// is refused with 55P03.
func TestManyReaders(t *testing.T) {
	srv := harness.Start(t)
	ctx, cancel := context.WithTimeout(context.Background(), 9*time.Minute)
	defer cancel()
	c, err := srv.Connect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	fill(t, ctx, c, "m", 1)
	c.Close(context.Background())

	conns := srv.ConnectN(t, 128)
	refused := make([]bool, len(conns))
	begin := time.Now()
	parallel(t, len(conns), func(i int) error {
		n, _, _, err := rows(ctx, conns[i], "SELECT * FROM m")
		if harness.SQLState(err) == "55P03" {
			refused[i] = true
			return nil
		}
		if err != nil {
			return err
		}
		if n != 1000000 {
			return fmt.Errorf("%d rows, want 1000000", n)
		}
		return nil
	})
	k := 0
	for _, r := range refused {
		if r {
			k++
		}
	}
	t.Logf("128 readers of 1,000,000 rows took %v; %d refused with 55P03", time.Since(begin), k)
	checkHWM(t, srv, "128 readers of 1,000,000 rows")
}

// TestSortSpill sorts 5,000,000 rows on a column without an index.
func TestSortSpill(t *testing.T) {
	srv := harness.Start(t)
	ctx, cancel := context.WithTimeout(context.Background(), 9*time.Minute)
	defer cancel()
	c, err := srv.Connect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close(context.Background())
	fill(t, ctx, c, "m5", 5)
	begin := time.Now()
	n, first, last, err := rows(ctx, c, "SELECT * FROM m5 ORDER BY b")
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("sorting 5,000,000 rows took %v", time.Since(begin))
	if n != 5000000 || first != "4999999|0" || last != "0|4999999" {
		t.Errorf("%d rows, first %q, last %q; want 5000000, \"4999999|0\", \"0|4999999\"", n, first, last)
	}
	checkHWM(t, srv, "a sort of 5,000,000 rows")
}

// TestBulkInsertTx inserts 5,000,000 rows in one transaction block.
func TestBulkInsertTx(t *testing.T) {
	srv := harness.Start(t)
	ctx, cancel := context.WithTimeout(context.Background(), 9*time.Minute)
	defer cancel()
	c, err := srv.Connect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close(context.Background())
	if err := harness.Exec(ctx, c, "BEGIN"); err != nil {
		t.Fatal(err)
	}
	fill(t, ctx, c, "mt", 5)
	if err := harness.Exec(ctx, c, "COMMIT"); err != nil {
		t.Fatal(err)
	}
	n, first, _, err := rows(ctx, c, "SELECT count(*) FROM mt")
	if err != nil || n != 1 || first != "5000000|5000000" {
		t.Errorf("count(*): %q, %v; want 5000000", first, err)
	}
	checkHWM(t, srv, "5,000,000 rows inserted in one transaction")
}

// TestUpdateReturningMillion updates 1,000,000 rows with RETURNING; the client reads every row.
func TestUpdateReturningMillion(t *testing.T) {
	srv := harness.Start(t)
	ctx, cancel := context.WithTimeout(context.Background(), 9*time.Minute)
	defer cancel()
	c, err := srv.Connect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close(context.Background())
	fill(t, ctx, c, "m", 1)
	begin := time.Now()
	n, first, last, err := rows(ctx, c, "UPDATE m SET b = b + 1 RETURNING *")
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("UPDATE ... RETURNING of 1,000,000 rows took %v", time.Since(begin))
	if n != 1000000 || first != "0|1000000" || last != "999999|1" {
		t.Errorf("%d rows, first %q, last %q; want 1000000, \"0|1000000\", \"999999|1\"", n, first, last)
	}
	checkHWM(t, srv, "UPDATE ... RETURNING of 1,000,000 rows")
}

// TestDeleteReturningMillion deletes 1,000,000 rows with RETURNING; the client reads every row.
func TestDeleteReturningMillion(t *testing.T) {
	srv := harness.Start(t)
	ctx, cancel := context.WithTimeout(context.Background(), 9*time.Minute)
	defer cancel()
	c, err := srv.Connect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close(context.Background())
	fill(t, ctx, c, "m", 1)
	begin := time.Now()
	n, first, last, err := rows(ctx, c, "DELETE FROM m RETURNING *")
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("DELETE ... RETURNING of 1,000,000 rows took %v", time.Since(begin))
	if n != 1000000 || first != "0|999999" || last != "999999|0" {
		t.Errorf("%d rows, first %q, last %q; want 1000000, \"0|999999\", \"999999|0\"", n, first, last)
	}
	if n, first, _, err := rows(ctx, c, "SELECT count(*) FROM m"); err != nil || n != 1 || first != "0|0" {
		t.Errorf("count(*) after the DELETE: %q, %v; want 0", first, err)
	}
	checkHWM(t, srv, "DELETE ... RETURNING of 1,000,000 rows")
}

// TestDeleteFKParentMillion deletes 1,000,000 parent rows, each referenced by a child row that ON
// DELETE CASCADE deletes with it.
func TestDeleteFKParentMillion(t *testing.T) {
	srv := harness.Start(t)
	ctx, cancel := context.WithTimeout(context.Background(), 9*time.Minute)
	defer cancel()
	c, err := srv.Connect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close(context.Background())
	fill(t, ctx, c, "mp", 1)
	for _, s := range []string{
		"ALTER TABLE mp ADD PRIMARY KEY (id)",
		"CREATE TABLE mc (pid integer REFERENCES mp ON DELETE CASCADE)",
		"INSERT INTO mc SELECT id FROM mp",
		"CREATE INDEX mc_pid ON mc (pid)",
	} {
		if err := harness.Exec(ctx, c, s); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
	}
	begin := time.Now()
	if err := harness.Exec(ctx, c, "DELETE FROM mp"); err != nil {
		t.Fatal(err)
	}
	t.Logf("DELETE of 1,000,000 parent rows took %v", time.Since(begin))
	if n, first, _, err := rows(ctx, c, "SELECT count(*) FROM mc"); err != nil || n != 1 || first != "0|0" {
		t.Errorf("count(*) of the child after the DELETE: %q, %v; want 0", first, err)
	}
	checkHWM(t, srv, "DELETE of 1,000,000 parent rows with a cascade")
}

// TestUpdateTriggerHundredThousand updates 100,000 rows that a BEFORE UPDATE row trigger changes and an AFTER UPDATE row
// trigger logs, with RETURNING; the client reads every row.
func TestUpdateTriggerHundredThousand(t *testing.T) {
	srv := harness.Start(t)
	ctx, cancel := context.WithTimeout(context.Background(), 9*time.Minute)
	defer cancel()
	c, err := srv.Connect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close(context.Background())
	vals := make([]string, 1000)
	for i := range vals {
		vals[i] = fmt.Sprintf("(%d)", i)
	}
	for _, s := range []string{
		"CREATE TABLE tm (id integer, b integer)",
		"CREATE TABLE tm_log (id integer)",
		"CREATE TABLE tm_k (x integer)",
		"INSERT INTO tm_k VALUES " + strings.Join(vals, ", "),
		"INSERT INTO tm SELECT a.x * 1000 + b.x, 0 FROM tm_k a, tm_k b WHERE a.x < 100",
		"CREATE FUNCTION tm_bu() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN NEW.b := NEW.b + 1; RETURN NEW; END $$",
		"CREATE FUNCTION tm_au() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN INSERT INTO tm_log VALUES (NEW.id); RETURN NULL; END $$",
		"CREATE TRIGGER tm_bu BEFORE UPDATE ON tm FOR EACH ROW EXECUTE FUNCTION tm_bu()",
		"CREATE TRIGGER tm_au AFTER UPDATE ON tm FOR EACH ROW EXECUTE FUNCTION tm_au()",
	} {
		if err := harness.Exec(ctx, c, s); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
	}
	begin := time.Now()
	n, first, last, err := rows(ctx, c, "UPDATE tm SET b = b + 10 RETURNING *")
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("UPDATE ... RETURNING of 100,000 rows with triggers took %v", time.Since(begin))
	if n != 100000 || first != "0|11" || last != "99999|11" {
		t.Errorf("%d rows, first %q, last %q; want 100000, \"0|11\", \"99999|11\"", n, first, last)
	}
	if n, first, _, err := rows(ctx, c, "SELECT count(*) FROM tm_log"); err != nil || n != 1 || first != "100000|100000" {
		t.Errorf("count of the log: %q, %v; want 100000", first, err)
	}
	checkHWM(t, srv, "UPDATE ... RETURNING of 100,000 rows with triggers")
}
