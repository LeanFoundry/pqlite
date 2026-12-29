package server

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/LeanFoundry/pqlite/internal/testdb"
)

func TestMain(m *testing.M) {
	if os.Getenv(initProcessChild) != "" {
		os.Exit(m.Run()) // a fresh process in which SQLite has not started yet; see TestInitProcess
	}
	code := testdb.Main(m)
	if baseline.dir != "" {
		os.RemoveAll(baseline.dir)
	}
	os.Exit(code)
}

// serve opens a server on a copy of the test template, serves it on a local port and returns it with a client.
func serve(t *testing.T, cfg Config) (*Server, *pgconn.PgConn) {
	t.Helper()
	ctx := context.Background()
	db, _, _ := testdb.Open(t)
	cfg.Dir = t.TempDir()
	if _, err := db.Writer().Exec(ctx, "VACUUM INTO ?", filepath.Join(cfg.Dir, DBFile)); err != nil {
		t.Fatal(err)
	}
	return serveDir(t, cfg)
}

// ports is the port that each server of serveDir listens on, for clients that a test connects itself.
var ports sync.Map

// serveDir is serve on the database in cfg.Dir.
func serveDir(t *testing.T, cfg Config) (*Server, *pgconn.PgConn) {
	t.Helper()
	ctx := context.Background()
	cfg.User, cfg.Log = "postgres", log.New(os.Stderr, "", 0)
	if cfg.Auth == "" {
		cfg.Auth = "trust"
	}
	s, err := Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go s.Serve(ln)
	t.Cleanup(func() {
		s.Shutdown(ctx)
		s.Close()
	})
	port := ln.Addr().(*net.TCPAddr).AddrPort().Port()
	ports.Store(s, int(port))
	c, err := pgconn.Connect(ctx, "host=127.0.0.1 user=postgres dbname=postgres sslmode=disable password='"+cfg.Password+"' port="+strconv.Itoa(int(port)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close(ctx) })
	return s, c
}

// applyTo is a Commit hook that runs every write transaction's segments on *follower before it commits.
func applyTo(follower **Server) CommitHook {
	return func(ctx context.Context, segs []Segment, w *Writer) error {
		fw, err := (*follower).BeginWrite(ctx)
		if err != nil {
			return err
		}
		if err := fw.ApplySegments(ctx, segs); err != nil {
			fw.Rollback()
			return err
		}
		if err := fw.Commit(); err != nil {
			return err
		}
		return w.Commit()
	}
}

// query runs sql and returns the first column of its rows, joined by commas.
func query(t *testing.T, c *pgconn.PgConn, sql string) string {
	t.Helper()
	rs, err := c.Exec(context.Background(), sql).ReadAll()
	if err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	var out []string
	for _, r := range rs {
		for _, row := range r.Rows {
			out = append(out, string(row[0]))
		}
	}
	return strings.Join(out, ",")
}

// A follower that applies every commit of a leader's Commit hook answers queries as the leader does, schema
// changes included, and allocates the OIDs that follow the leader's.
func TestBeginWriteFollowsCommitHook(t *testing.T) {
	var follower *Server
	_, lc := serve(t, Config{Commit: applyTo(&follower)})
	follower, fc := serve(t, Config{})
	query(t, lc, "CREATE TABLE t (id serial PRIMARY KEY, v text)")
	query(t, lc, "INSERT INTO t (v) VALUES ('a'), ('b')")
	query(t, lc, "ALTER TABLE t ADD COLUMN w int NOT NULL DEFAULT 7")
	query(t, lc, "UPDATE t SET w = id WHERE v = 'b'")
	const rows = "SELECT id || v || w FROM t ORDER BY id"
	if got, want := query(t, fc, rows), query(t, lc, rows); got != want || want != "1a7,2b2" {
		t.Fatalf("the follower has %q, the leader %q, want 1a7,2b2", got, want)
	}
	const oid = "SELECT 't'::regclass::oid"
	if got, want := query(t, fc, oid), query(t, lc, oid); got != want {
		t.Fatalf("t has OID %s on the follower, %s on the leader", got, want)
	}
	// The follower's next OID is the leader's: a table it creates itself gets the OID the leader gives.
	got := query(t, fc, "BEGIN; CREATE TABLE u (x int); SELECT 'u'::regclass::oid; ROLLBACK")
	query(t, lc, "CREATE TABLE u (x int)")
	if want := query(t, lc, "SELECT 'u'::regclass::oid"); got != want {
		t.Fatalf("u has OID %s on the follower, %s on the leader", got, want)
	}
}

// A Writer from BeginWrite runs SQLite statements in its own transaction: its writes stay after Commit and not after
// Rollback, and either ends it and gives the writer back to the next one.
func TestBeginWrite(t *testing.T) {
	ctx := context.Background()
	s, _ := serve(t, Config{})
	write := func(v int64, commit bool) {
		t.Helper()
		w, err := s.BeginWrite(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Exec(ctx, "CREATE TABLE IF NOT EXISTS t (v INTEGER)"); err != nil {
			t.Fatal(err)
		}
		if n, err := w.Exec(ctx, "INSERT INTO t (v) VALUES (?)", v); err != nil || n != 1 {
			t.Fatalf("Exec: %d rows, %v", n, err)
		}
		rows, err := w.Query(ctx, "SELECT count(*) FROM t WHERE v = ?", v)
		if err != nil {
			t.Fatal(err)
		}
		row := make([]driver.Value, 1)
		if err := rows.Next(row); err != nil || row[0] != int64(1) {
			t.Fatalf("the Writer sees %v rows of its own, %v", row[0], err)
		}
		rows.Close()
		if commit {
			err = w.Commit()
		} else {
			err = w.Rollback()
		}
		if err != nil {
			t.Fatal(err)
		}
		if err := w.Commit(); err == nil {
			t.Fatal("a second Commit succeeded")
		}
	}
	write(1, true)
	write(2, false)
	write(3, true)
	w, err := s.BeginWrite(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Rollback()
	rows, err := w.Query(ctx, "SELECT group_concat(v) FROM (SELECT v FROM t ORDER BY v)")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	row := make([]driver.Value, 1)
	if err := rows.Next(row); err != nil || fmt.Sprint(row[0]) != "1,3" {
		t.Fatalf("t holds %v, %v; want 1,3", row[0], err)
	}
}

// Replace puts another server's database in place of a live one: a connected session then reads the new rows and
// the new column type, though both databases have the same catalog_version, under which the session's catalog and
// plan were cached.
func TestReplace(t *testing.T) {
	ctx := context.Background()
	s, c := serve(t, Config{})
	src, sc := serve(t, Config{})
	query(t, c, "CREATE TABLE t (v text)")
	query(t, c, "INSERT INTO t VALUES ('a')")
	query(t, sc, "CREATE TABLE t (v int)")
	query(t, sc, "INSERT INTO t VALUES (1), (2)")
	const typed = "SELECT v || ':' || pg_typeof(v) FROM t ORDER BY v"
	if got := query(t, c, typed); got != "a:text" {
		t.Fatalf("before Replace the session reads %q, want a:text", got)
	}
	// one is the first value of a SQLite query on s's writer.
	one := func(s *Server, sql string) string {
		t.Helper()
		w, err := s.BeginWrite(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer w.Rollback()
		rows, err := w.Query(ctx, sql)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		row := make([]driver.Value, 1)
		if err := rows.Next(row); err != nil {
			t.Fatal(err)
		}
		return fmt.Sprint(row[0])
	}
	const version = "SELECT value FROM pqlite_meta WHERE key = 'catalog_version'"
	if a, b := one(s, version), one(src, version); a != b {
		t.Fatalf("catalog_version is %s and %s: the test needs them equal", a, b)
	}
	if err := s.Replace(ctx, one(src, "SELECT file FROM pragma_database_list WHERE name = 'main'")); err != nil {
		t.Fatal(err)
	}
	if got := query(t, c, typed); got != "1:integer,2:integer" {
		t.Fatalf("after Replace the session reads %q, want 1:integer,2:integer", got)
	}
}

// A transaction whose deferred foreign key violations SQLite still counts fails its COMMIT with 23503 before the
// Commit hook sees it: behind a replicating hook the entry would be proposed and then fail on every node.
func TestDeferredFKViolationSkipsCommitHook(t *testing.T) {
	calls := 0
	_, c := serve(t, Config{Commit: func(ctx context.Context, segs []Segment, w *Writer) error {
		calls++
		return w.Commit()
	}})
	query(t, c, "CREATE TABLE pk (id int PRIMARY KEY)")
	query(t, c, "CREATE TABLE fk (id int REFERENCES pk INITIALLY DEFERRED)")
	query(t, c, "CREATE TABLE pk2 (id int PRIMARY KEY)")
	query(t, c, "CREATE TABLE fk2 (id int REFERENCES pk2 INITIALLY DEFERRED)")
	for _, txn := range [][]string{
		{"BEGIN", "INSERT INTO fk VALUES (1)"},
		// The drop takes one key with its violation; the other key's violation stays.
		{"BEGIN", "INSERT INTO fk VALUES (1)", "INSERT INTO fk2 VALUES (1)", "DROP TABLE pk2 CASCADE"},
	} {
		for _, q := range txn {
			query(t, c, q)
		}
		calls = 0
		_, err := c.Exec(context.Background(), "COMMIT").ReadAll()
		var pe *pgconn.PgError
		if !errors.As(err, &pe) || pe.Code != "23503" || calls != 0 {
			t.Fatalf("%v: COMMIT = %v with %d hook calls; want 23503 and none", txn, err, calls)
		}
	}
	query(t, c, "INSERT INTO fk VALUES (NULL)")
	if calls != 1 {
		t.Fatalf("a later INSERT made %d hook calls, want 1", calls)
	}
}

// What BeginWrite's transaction changes is in no capture, so the sessions kept for the next one do not record it: the
// rows of a large DELETE would fill SQLite's heap and fail the next commit.
func TestBeginWriteLeavesNoCapture(t *testing.T) {
	s, c := serve(t, Config{Commit: func(ctx context.Context, segs []Segment, w *Writer) error { return w.Commit() }})
	query(t, c, "CREATE TABLE big (n int PRIMARY KEY, body text)")
	for i := 0; i < 60; i++ {
		query(t, c, fmt.Sprintf("INSERT INTO big VALUES (%d, repeat('x', 1048576))", i))
	}
	table := "t" + query(t, c, "SELECT 'big'::regclass::oid")
	w, err := s.BeginWrite(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Exec(context.Background(), "DELETE FROM "+table); err != nil {
		t.Fatal(err)
	}
	if err := w.Commit(); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Exec(context.Background(), "INSERT INTO big VALUES (100, 'small')").ReadAll(); err != nil {
		t.Fatalf("a small INSERT after the DELETE: %v", err)
	}
}

// CREATE INDEX on an expression of a table that has rows builds the index by calling the expression's pgi function for
// each row, which needs a function context on the connection: the follower's apply of the segments has one too.
func TestApplySegmentsExpressionIndexOnRows(t *testing.T) {
	var follower *Server
	_, lc := serve(t, Config{Commit: applyTo(&follower)})
	follower, fc := serve(t, Config{})
	for _, q := range []string{
		"CREATE TABLE t (k int, f text)",
		"INSERT INTO t VALUES (1, 'A')",
		"CREATE INDEX t_lower ON t (lower(f))",
	} {
		query(t, lc, q)
	}
	if got := query(t, fc, "SELECT count(*) FROM pg_class WHERE relname = 't_lower'"); got != "1" {
		t.Fatalf("follower has %s relations t_lower, want 1", got)
	}
	if got := query(t, fc, "SELECT k FROM t WHERE lower(f) = 'a'"); got != "1" {
		t.Fatalf("follower finds k = %q by lower(f), want 1", got)
	}
}

// A role is rows of pg_authid and pg_auth_members: the rows of CREATE, GRANT, RENAME and DROP ROLE reach a follower in
// the segments, with the rows that DROP ROLE deletes.
func TestApplySegmentsRoles(t *testing.T) {
	var follower *Server
	_, lc := serve(t, Config{Commit: applyTo(&follower)})
	follower, fc := serve(t, Config{})
	for _, q := range []string{"CREATE ROLE ra", "CREATE ROLE rb LOGIN", "GRANT ra TO rb", "ALTER ROLE ra RENAME TO rc"} {
		query(t, lc, q)
	}
	const members = "SELECT count(*) FROM pg_auth_members m JOIN pg_authid r ON r.oid = m.roleid JOIN pg_authid b ON b.oid = m.member WHERE r.rolname = 'rc' AND b.rolname = 'rb'"
	if got := query(t, fc, "SELECT count(*) FROM pg_authid WHERE rolname IN ('rc', 'rb') AND (rolname = 'rb') = rolcanlogin"); got != "2" {
		t.Fatalf("follower has %s of the roles rc and rb as the leader has them, want 2", got)
	}
	if got := query(t, fc, members); got != "1" {
		t.Fatalf("follower has %s memberships of rb in rc, want 1", got)
	}
	query(t, lc, "DROP ROLE rb")
	query(t, lc, "DROP ROLE rc")
	if got := query(t, fc, "SELECT count(*) FROM pg_authid WHERE rolname IN ('ra', 'rb', 'rc')"); got != "0" {
		t.Fatalf("follower has %s of the dropped roles, want 0", got)
	}
	if got := query(t, fc, "SELECT count(*) FROM pg_auth_members WHERE roleid >= 16384 OR member >= 16384"); got != "0" {
		t.Fatalf("follower has %s memberships of the dropped roles, want 0", got)
	}
}

// A row trigger runs on the leader only: its effect is in the segments, and a follower's apply does not run it again.
func TestApplySegmentsRunsNoTriggers(t *testing.T) {
	var follower *Server
	_, lc := serve(t, Config{Commit: applyTo(&follower)})
	follower, fc := serve(t, Config{})
	for _, q := range []string{
		"CREATE TABLE trigtest (f1 int, f2 text)",
		"CREATE FUNCTION f1_times_10() RETURNS trigger AS $$ begin new.f1 := new.f1 * 10; return new; end $$ LANGUAGE plpgsql",
		"CREATE TRIGGER trigger_alpha BEFORE INSERT OR UPDATE ON trigtest FOR EACH ROW EXECUTE PROCEDURE f1_times_10()",
		"INSERT INTO trigtest VALUES (1, 'foo')",
		"UPDATE trigtest SET f2 = f2 || 'bar'",
	} {
		query(t, lc, q)
	}
	if got := query(t, fc, "SELECT f1 || f2 FROM trigtest"); got != "100foobar" {
		t.Fatalf("follower has %q, want 100foobar as on the leader", got)
	}
	query(t, lc, "DELETE FROM trigtest")
}

// A temporary table whose DROP rolled back stays temporary: its rows stay on the leader, as the rows it held before.
func TestTempTableDropRolledBackStaysLocal(t *testing.T) {
	var follower *Server
	_, lc := serve(t, Config{Commit: applyTo(&follower)})
	follower, _ = serve(t, Config{})
	for _, q := range []string{
		"CREATE TEMPORARY TABLE test_temp (a int NOT NULL UNIQUE, cnt int NOT NULL)",
		"INSERT INTO test_temp VALUES (-1, 0)",
		"BEGIN", "DROP TABLE test_temp", "ROLLBACK",
		"UPDATE test_temp SET cnt = cnt + 1 WHERE a = -1",
	} {
		query(t, lc, q)
	}
	if got := query(t, lc, "SELECT cnt FROM test_temp"); got != "1" {
		t.Fatalf("leader has %q, want 1", got)
	}
}

// A foreign key action runs on the leader only: the rows it deletes are in the segments, and a follower's apply does
// not delete them again.
func TestApplySegmentsRunsNoKeyActions(t *testing.T) {
	var follower *Server
	_, lc := serve(t, Config{Commit: applyTo(&follower)})
	follower, fc := serve(t, Config{})
	for _, q := range []string{
		"CREATE TABLE parent (id int PRIMARY KEY)",
		"CREATE TABLE child (id int REFERENCES parent ON DELETE CASCADE)",
		"INSERT INTO parent VALUES (1), (2)",
		"INSERT INTO child VALUES (1), (2)",
		"DELETE FROM parent WHERE id = 1",
	} {
		query(t, lc, q)
	}
	if got := query(t, fc, "SELECT string_agg(id::text, ',') FROM child"); got != "2" {
		t.Fatalf("follower's child holds %q, want 2", got)
	}
}

// DROP TABLE ... CASCADE of the table that a deferred foreign key points to removes the key and its pending
// violation, and the transaction commits, as in PostgreSQL (triggers regression test "drop a not-yet-fired deferred
// trigger"); a replicating hook gets it and the follower ends with the row.
func TestDeferredFKDroppedByCascadeCommits(t *testing.T) {
	var follower *Server
	_, lc := serve(t, Config{Commit: applyTo(&follower)})
	follower, fc := serve(t, Config{})
	for _, q := range []string{
		"CREATE TABLE refd_table (id int PRIMARY KEY)",
		"CREATE TABLE trig_table (fk int REFERENCES refd_table INITIALLY DEFERRED)",
		"BEGIN",
		"INSERT INTO trig_table VALUES (1)",
		"DROP TABLE refd_table CASCADE",
		"COMMIT",
	} {
		query(t, lc, q)
	}
	if got := query(t, fc, "SELECT count(*) FROM trig_table"); got != "1" {
		t.Fatalf("follower has %s rows in trig_table, want 1", got)
	}
}

// A transaction that changes a row of a table twice, after the session has recorded more than 128 rows, replicates one
// change for the row: SQLite 3.54.1's session hashes a rowid table's rows differently when its hash table grows, and
// recorded a second change that a follower cannot apply.
func TestApplySegmentsUpdatesManyRowsTwice(t *testing.T) {
	var follower *Server
	_, lc := serve(t, Config{Commit: applyTo(&follower)})
	follower, fc := serve(t, Config{})
	query(t, lc, "CREATE TABLE x (a int)")
	for i := 0; i < 3; i++ {
		v := make([]string, 100)
		for j := range v {
			v[j] = "(" + strconv.Itoa(i*100+j) + ")"
		}
		query(t, lc, "INSERT INTO x VALUES "+strings.Join(v, ","))
	}
	for _, q := range []string{"BEGIN", "UPDATE x SET a = x.a + 1", "UPDATE x SET a = x.a + 1", "COMMIT"} {
		query(t, lc, q)
	}
	if got := query(t, fc, "SELECT sum(a) FROM x"); got != "45450" {
		t.Fatalf("follower's sum is %s, want 45450", got)
	}
}
