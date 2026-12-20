package session

import (
	"context"
	"database/sql/driver"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/analyze"
	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/exec"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/rewrite"
	"github.com/LeanFoundry/pqlite/internal/sched"
	"github.com/LeanFoundry/pqlite/internal/sqlitex"
	"github.com/LeanFoundry/pqlite/internal/testdb"
	"github.com/LeanFoundry/pqlite/internal/wire"
)

// openTwo starts two sessions of one server: they share the database, the scheduler and the caches.
func openTwo(t *testing.T) (*Session, *Session) {
	t.Helper()
	return openTwoWith(t, Config{})
}

// openTwoWith is openTwo for a handler made from cfg.
func openTwoWith(t *testing.T, cfg Config) (*Session, *Session) {
	t.Helper()
	h, err := NewHandler(cfg)
	if err != nil {
		t.Fatalf("NewHandler: %v", err)
	}
	db, _, _ := testdb.OpenCalls(t, Dispatch, exec.AggDispatch)
	sch := sched.New(sched.Config[*sqlitex.Conn]{
		PoolSize:  2,
		OpenRead:  db.OpenReader,
		OpenWrite: func() (*sqlitex.Conn, error) { return db.Writer(), nil },
	})
	t.Cleanup(sch.Close)
	h.SetScheduler(sch)
	h.SetCaches(catalog.NewCache(2<<20), rewrite.NewCache(4<<20))
	var out [2]*Session
	for i := range out {
		sess, err := h.Open(context.Background(), wire.Startup{User: "postgres", Database: "postgres"})
		if err != nil {
			t.Fatalf("Open: %v", err)
		}
		t.Cleanup(sess.Close)
		out[i] = sess.(*Session)
	}
	return out[0], out[1]
}

// The write Tx reads what the transaction wrote: after a catalog write in a block, the search path
// finds the new schema, which a Snapshot of the committed catalog would not.
func TestTxSnapshotSeesOwnDDL(t *testing.T) {
	ctx := context.Background()
	s := open(t, nil)
	s.BeginTx()
	if _, err := s.writer(ctx); err != nil {
		t.Fatal(err)
	}
	if s.ctx == nil {
		t.Fatal("writer() opened no catalog Tx")
	}
	if _, err := s.ctx.InsertNamespace(ctx, "ddl_own", 10); err != nil {
		t.Fatal(err)
	}
	mustRun(t, s, "SET search_path = ddl_own")
	if got := rowsOf(t, s, "SELECT current_schema"); got[0] != "ddl_own" {
		t.Errorf("current_schema in the transaction = %v, want ddl_own", got)
	}
	s.AbortTx()
	if s.ctx != nil || s.write != nil {
		t.Errorf("after ROLLBACK: Tx %v, writer %v; want both released", s.ctx, s.write)
	}
	if got := rowsOf(t, s, "SELECT current_schema"); got[0] != "public" {
		t.Errorf("current_schema after ROLLBACK = %v, want public", got)
	}
	if got := rowsOf(t, s, "SELECT nspname FROM pg_namespace WHERE nspname = 'ddl_own'"); len(got) != 0 {
		t.Errorf("the rolled-back schema is visible: %v", got)
	}
}

// A plan made on a Tx that has written is not cached, and no cached plan serves it: the key's catalog
// version is one no other transaction will see.
func TestNoPlanPutInChangedTx(t *testing.T) {
	ctx := context.Background()
	s := open(t, nil)
	s.BeginTx()
	if _, err := s.writer(ctx); err != nil {
		t.Fatal(err)
	}
	rowsOf(t, s, "SELECT 1")
	if s.plans.Len() != 1 {
		t.Fatalf("a Tx that has not written: %d plans, want 1", s.plans.Len())
	}
	if _, err := s.ctx.InsertNamespace(ctx, "ddl_noplan", 10); err != nil {
		t.Fatal(err)
	}
	rowsOf(t, s, "SELECT 2")
	rowsOf(t, s, "SELECT 1")
	if s.plans.Len() != 1 || s.plans.Hits() != 0 {
		t.Errorf("a Tx that has written: %d plans, %d hits; want 1, 0", s.plans.Len(), s.plans.Hits())
	}
}

// A DDL commit between the catalog read and the run does not reach the reader: BEGIN comes before
// Cache.Begin, so the catalog version and the data come from one SQLite snapshot.
func TestReadSnapshotPinned(t *testing.T) {
	ctx := context.Background()
	reader, other := openTwo(t)
	const q = "SELECT nspname FROM pg_namespace WHERE nspname = 'ddl_pin'"
	afterBegin = func(*sqlitex.Conn) {
		afterBegin = nil
		other.BeginTx()
		if _, err := other.writer(ctx); err != nil {
			t.Error(err)
			return
		}
		if _, err := other.ctx.InsertNamespace(ctx, "ddl_pin", 10); err != nil {
			t.Error(err)
		}
		if err := other.finish(ctx, true); err != nil {
			t.Error(err)
		}
	}
	t.Cleanup(func() { afterBegin = nil })
	if got := rowsOf(t, reader, q); len(got) != 0 {
		t.Errorf("the run saw a commit after its catalog snapshot: %v", got)
	}
	if got := rowsOf(t, reader, q); len(got) != 1 {
		t.Errorf("the next statement does not see the commit: %v", got)
	}
}

// A read lease never goes back to the scheduler inside a transaction, whatever ended the statement
// (R32): the next session would read the old snapshot. "commit fails" closes the connection, so that
// COMMIT and ROLLBACK both fail and only the reopen in releaseWriter ends the transaction. A cancel
// that reaches the COMMIT would take the same path, so "cancel" also checks that the connection was not
// reopened: the COMMIT that context.WithoutCancel protects succeeds.
func TestReadLeaseNeverInTransaction(t *testing.T) {
	for _, c := range []struct {
		name string
		sql  string
		hook func(conn *sqlitex.Conn, cancel context.CancelFunc)
		fail bool
		kept bool // the connection keeps its settings: it was not reopened
	}{
		{"success", "SELECT 1", nil, false, false},
		{"error", "SELECT 1/0", nil, true, false},
		{"cancel", "SELECT 1", func(conn *sqlitex.Conn, cancel context.CancelFunc) {
			if _, err := conn.Exec(context.Background(), "PRAGMA cache_size = 1234"); err != nil {
				panic(err)
			}
			cancel()
		}, true, true},
		{"commit fails", "SELECT 1", func(conn *sqlitex.Conn, _ context.CancelFunc) { conn.Close() }, true, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := open(t, nil)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if c.hook != nil {
				afterBegin = func(conn *sqlitex.Conn) { c.hook(conn, cancel) }
				t.Cleanup(func() { afterBegin = nil })
			}
			err := s.Simple(ctx, c.sql, &capture{})
			if (err != nil) != c.fail {
				t.Fatalf("error %v, want failure %v", err, c.fail)
			}
			l, err := s.sched.AcquireRead(context.Background(), sched.Budget{})
			if err != nil {
				t.Fatal(err)
			}
			defer s.sched.Release(l)
			if l.Conn.InTransaction() {
				t.Error("the read connection went back to the scheduler inside a transaction")
			}
			if c.kept {
				r, err := l.Conn.Query(context.Background(), "PRAGMA cache_size")
				if err != nil {
					t.Fatal(err)
				}
				defer r.Close()
				dest := make([]driver.Value, 1)
				if err := r.Next(dest); err != nil || dest[0] != int64(1234) {
					t.Errorf("cache_size %v, %v; want 1234: the COMMIT failed and the connection was reopened", dest[0], err)
				}
			}
		})
	}
}

// RegName finds the visible functions on the search_path the setting has when it runs, not on the
// path the statement started with (R30). A stale path with no schema would qualify every name.
func TestRegNameLiveSearchPath(t *testing.T) {
	ctx := context.Background()
	s := open(t, nil)
	l, err := s.sched.AcquireRead(ctx, sched.Budget{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.sched.Release(l)
	snap, err := s.cat.Begin(ctx, l.Conn)
	if err != nil {
		t.Fatal(err)
	}
	defer snap.Close()
	s.analyzer = &analyze.Analyzer{Cat: snap, Path: &catalog.SearchPath{}}
	defer func() { s.analyzer = nil }()
	name, ok, err := s.RegName(ctx, pgoid.REGPROCOID, 65) // int4eq
	if err != nil || !ok || name != "int4eq" {
		t.Errorf("RegName(int4eq) = %q, %v, %v; want int4eq", name, ok, err)
	}
	// regtype: with the stale path no schema is visible, so format_type would qualify text.
	name, ok, err = s.RegName(ctx, pgoid.REGTYPEOID, pgoid.TEXTOID)
	if err != nil || !ok || name != "text" {
		t.Errorf("RegName(regtype text) = %q, %v, %v; want text", name, ok, err)
	}
	if s.analyzer.Path.Schemas != nil {
		t.Error("RegName changed the path of the analyzer")
	}
}

// A NOTICE goes to the client when client_min_messages is notice or lower (elog.c
// should_output_to_client), not when it is warning or error.
func TestNoticeFilter(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE SCHEMA ddl_notice")
	for _, c := range []struct {
		level string
		want  int
	}{
		{"debug5", 1}, {"debug1", 1}, {"log", 1}, {"notice", 1}, {"warning", 0}, {"error", 0},
	} {
		mustRun(t, s, "SET client_min_messages = "+c.level)
		cap := mustRun(t, s, "CREATE SCHEMA IF NOT EXISTS ddl_notice")
		if len(cap.notices) != c.want {
			t.Errorf("client_min_messages = %s: %d notices, want %d", c.level, len(cap.notices), c.want)
		}
		if c.want == 1 {
			if n := cap.notices[0]; n.Severity != "NOTICE" || n.Code != "42P06" || n.Message != `schema "ddl_notice" already exists, skipping` {
				t.Errorf("notice %+v", n)
			}
		}
	}
}

// DDL checks for a transaction block as PreventInTransactionBlock does: an explicit block, or a query
// string of several statements, is one (R46).
func TestInBlock(t *testing.T) {
	s := open(t, nil)
	if s.inBlock(true) {
		t.Error("a single statement outside a block is not in a block")
	}
	if !s.inBlock(false) {
		t.Error("one statement of several is in a block")
	}
	s.BeginTx()
	if !s.inBlock(true) {
		t.Error("a statement of an explicit block is in a block")
	}
}

// DDL outside a block commits with its query string; inside a block it commits with the block; an error
// in a block fails the block.
func TestUtilityTransactions(t *testing.T) {
	a, b := openTwo(t)
	has := func(s *Session, name string) bool {
		return len(rowsOf(t, s, "SELECT nspname FROM pg_namespace WHERE nspname = '"+name+"'")) == 1
	}
	mustRun(t, a, "CREATE SCHEMA ddl_auto")
	if !has(b, "ddl_auto") || a.write != nil || a.ctx != nil || a.TxStatus() != 'I' {
		t.Errorf("outside a block: visible to the other session %v, writer %v, Tx %v, status %c", has(b, "ddl_auto"), a.write, a.ctx, a.TxStatus())
	}

	mustRun(t, a, "BEGIN")
	mustRun(t, a, "CREATE SCHEMA ddl_blk")
	if !has(a, "ddl_blk") || has(b, "ddl_blk") || a.TxStatus() != 'T' {
		t.Errorf("in a block: own %v, other %v, status %c", has(a, "ddl_blk"), has(b, "ddl_blk"), a.TxStatus())
	}
	mustRun(t, a, "COMMIT")
	if !has(b, "ddl_blk") {
		t.Error("COMMIT did not publish the schema")
	}

	mustRun(t, a, "BEGIN")
	mustRun(t, a, "CREATE SCHEMA ddl_gone")
	mustRun(t, a, "ROLLBACK")
	if has(a, "ddl_gone") || has(b, "ddl_gone") {
		t.Error("ROLLBACK left the schema")
	}

	mustRun(t, a, "BEGIN")
	mustRun(t, a, "CREATE SCHEMA ddl_fail")
	_, err := run(a, "CREATE SCHEMA ddl_fail")
	wantErr(t, err, "42P06", `schema "ddl_fail" already exists`)
	if a.TxStatus() != 'E' {
		t.Errorf("status after the error %c, want E", a.TxStatus())
	}
	mustRun(t, a, "ROLLBACK")
	if has(a, "ddl_fail") {
		t.Error("the failed block left a schema")
	}

	// Several statements outside a block are one implicit transaction.
	_, err = run(a, "CREATE SCHEMA ddl_two; CREATE SCHEMA ddl_two")
	wantErr(t, err, "42P06", `schema "ddl_two" already exists`)
	if has(a, "ddl_two") || has(b, "ddl_two") || a.write != nil {
		t.Error("the first statement of a failed query string was kept")
	}
}

// DDL is refused in a read-only transaction before it takes the writer (standard_ProcessUtility,
// utility.c:574; PreventCommandIfReadOnly): the default setting, and SET in a block.
func TestUtilityReadOnly(t *testing.T) {
	s := open(t, nil)
	has := func(name string) bool {
		return len(rowsOf(t, s, "SELECT nspname FROM pg_namespace WHERE nspname = '"+name+"'")) == 1
	}
	mustRun(t, s, "SET default_transaction_read_only = on")
	_, err := run(s, "CREATE SCHEMA ddl_ro")
	wantErr(t, err, "25006", "cannot execute CREATE SCHEMA in a read-only transaction")
	if s.write != nil || has("ddl_ro") {
		t.Errorf("writer held %v, or the schema exists", s.write)
	}
	mustRun(t, s, "SET default_transaction_read_only = off")
	mustRun(t, s, "CREATE SCHEMA ddl_ro")
	mustRun(t, s, "SET default_transaction_read_only = on")
	_, err = run(s, "ALTER SCHEMA ddl_ro RENAME TO ddl_ro2")
	wantErr(t, err, "25006", "cannot execute ALTER SCHEMA in a read-only transaction")
	if has("ddl_ro2") {
		t.Error("the schema was renamed")
	}

	mustRun(t, s, "SET default_transaction_read_only = off")
	mustRun(t, s, "BEGIN")
	mustRun(t, s, "SET transaction_read_only = on")
	_, err = run(s, "CREATE SCHEMA ddl_ro3")
	wantErr(t, err, "25006", "cannot execute CREATE SCHEMA in a read-only transaction")
	if s.TxStatus() != 'E' {
		t.Errorf("status after the error %c, want E", s.TxStatus())
	}
	mustRun(t, s, "ROLLBACK")
	if has("ddl_ro3") {
		t.Error("the failed block left a schema")
	}
}

// Statements ddl does not handle yet keep the answer they had.
func TestUtilityUnsupported(t *testing.T) {
	s := open(t, nil)
	for sql, want := range map[string]string{
		"ALTER COLLATION ddl_t RENAME TO ddl_u": "ALTER COLLATION ... RENAME is not supported in pqlite yet",
		"DROP COLLATION ddl_x":                  "this kind of DROP is not supported in pqlite yet",
	} {
		_, err := run(s, sql)
		wantErr(t, err, "0A000", want)
		if s.write != nil {
			t.Errorf("%s: the writer is still held", sql)
		}
	}
}

// A plan that a session cached for a table does not outlive the table: after another session drops
// it, the next run of the same text fails in analysis with PostgreSQL's error, and a table of the
// same name made later is the one that the text reads.
func TestDropInvalidatesCachedPlan(t *testing.T) {
	a, b := openTwo(t)
	mustRun(t, b, "CREATE TABLE ddl_dp (x integer)")
	const q = "SELECT * FROM ddl_dp"
	if got := rowsOf(t, a, q); len(got) != 0 {
		t.Fatalf("%s: %v", q, got)
	}
	rowsOf(t, a, q)
	if a.plans.Hits() == 0 {
		t.Fatal("the second run of the query did not use the cached plan")
	}
	mustRun(t, b, "DROP TABLE ddl_dp")
	_, err := run(a, q)
	pe := wantErr(t, err, "42P01", `relation "ddl_dp" does not exist`)
	if pe.Position != 15 {
		t.Errorf("position %d, want 15", pe.Position)
	}
	if a.TxStatus() != 'I' {
		t.Errorf("status %c after the error, want I", a.TxStatus())
	}

	mustRun(t, b, "CREATE TABLE ddl_dp (y text, z integer)")
	c := mustRun(t, a, q)
	if len(c.sets) != 1 || len(c.sets[0].cols) != 2 || c.sets[0].cols[0] != "y" {
		t.Errorf("%s after the table was made again: %+v", q, c.sets)
	}

	// The same inside a transaction block of the session that drops: its own plan is not cached.
	mustRun(t, a, "BEGIN")
	rowsOf(t, a, q)
	mustRun(t, a, "DROP TABLE ddl_dp")
	_, err = run(a, q)
	wantErr(t, err, "42P01", `relation "ddl_dp" does not exist`)
	mustRun(t, a, "ROLLBACK")
	rowsOf(t, a, q)
}
