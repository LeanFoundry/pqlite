package server

import (
	"context"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

// A follower whose Route gives the leader's sessions runs its writes there, transactions, savepoints and settings
// included, and reads them back once the leader's Commit hook has applied them.
func TestRouteMovesWritesToLeader(t *testing.T) {
	routeMovesWritesToLeader(t, func(ctx context.Context, leader *Server, info RouteInfo) (Backend, error) {
		return leader.OpenBackend(ctx, info)
	})
}

// The same through DialBackend: the leader's sessions are at the other end of a connection that ServeBackend serves.
func TestDialBackendMovesWritesToLeader(t *testing.T) {
	ended := 0
	routeMovesWritesToLeader(t, func(ctx context.Context, leader *Server, info RouteInfo) (Backend, error) {
		return dialLeader(ctx, leader, info, func(context.Context) error { ended++; return nil })
	})
	if ended == 0 {
		t.Fatal("ended never ran")
	}
}

// dialLeader serves one end of a pipe with leader.ServeBackend and gives DialBackend on the other.
func dialLeader(ctx context.Context, leader *Server, info RouteInfo, ended func(context.Context) error) (Backend, error) {
	near, far := net.Pipe()
	go leader.ServeBackend(far)
	return DialBackend(ctx, near, info, ended)
}

func routeMovesWritesToLeader(t *testing.T, backend func(ctx context.Context, leader *Server, info RouteInfo) (Backend, error)) {
	var follower, leader *Server
	leader, lc := serve(t, Config{Commit: applyTo(&follower)})
	routed := 0
	follower, fc := serve(t, Config{Route: func(ctx context.Context, info RouteInfo) (Backend, error) {
		routed++
		return backend(ctx, leader, info)
	}})
	check := func(sql, want string) {
		t.Helper()
		if got := query(t, fc, sql); got != want {
			t.Fatalf("%s: got %q, want %q", sql, got, want)
		}
	}
	const rows = "SELECT id || v FROM t ORDER BY id"
	query(t, fc, "CREATE TABLE t (id int PRIMARY KEY, v text)")
	query(t, fc, "SET application_name = app1")
	query(t, fc, "INSERT INTO t VALUES (1, current_setting('application_name'))")

	// The transaction moves at its first INSERT, with its modes, its savepoint and the SET LOCAL of each level (one that
	// has read data from its snapshot cannot move: TestRouteSnapshotTransactionDoesNotMove).
	query(t, fc, "BEGIN ISOLATION LEVEL REPEATABLE READ; SET LOCAL application_name = app2")
	query(t, fc, "SAVEPOINT a; SET LOCAL application_name = app3")
	check("INSERT INTO t VALUES (2, current_setting('application_name') || ' ' || current_setting('transaction_isolation')) RETURNING v", "app3 repeatable read")
	query(t, fc, "ROLLBACK TO a")
	query(t, fc, "INSERT INTO t VALUES (3, current_setting('application_name'))")
	query(t, fc, "SET work_mem = '5MB'; COMMIT")
	check("SHOW work_mem", "5MB")
	check("SHOW application_name", "app1")
	query(t, fc, "BEGIN; INSERT INTO t VALUES (4, 'x'); SET work_mem = '6MB'; ROLLBACK")
	check("SHOW work_mem", "5MB")
	check("SELECT 1; INSERT INTO t VALUES (5, 'y'); SELECT count(*) FROM t", "1,3")

	err := fc.Exec(context.Background(), "INSERT INTO t VALUES (1, 'dup')").Close()
	if pe, ok := err.(*pgconn.PgError); !ok || pe.Code != "23505" {
		t.Fatalf("duplicate key: %v, want 23505", err)
	}
	if fc.TxStatus() != 'I' {
		t.Fatalf("after the error the follower's status is %c", fc.TxStatus())
	}
	if got, want := query(t, fc, rows), query(t, lc, rows); got != want || want != "1app1,3app2,5y" {
		t.Fatalf("the follower has %q, the leader %q, want 1app1,3app2,5y", got, want)
	}

	// The extended protocol moves at its Execute, with the values Bind sent; COPY FROM STDIN reads the client there.
	params := func(sql string, args ...string) string {
		t.Helper()
		vals := make([][]byte, len(args))
		for i, a := range args {
			vals[i] = []byte(a)
		}
		r := fc.ExecParams(context.Background(), sql, vals, nil, nil, nil).Read()
		if r.Err != nil {
			t.Fatalf("%s: %v", sql, r.Err)
		}
		if len(r.Rows) == 0 {
			return ""
		}
		return string(r.Rows[0][0])
	}
	params("INSERT INTO t VALUES ($1, $2)", "8", "e")
	query(t, fc, "BEGIN")
	params("INSERT INTO t VALUES ($1, $2)", "9", "f")
	if got := params("SELECT count(*) FROM t WHERE id >= $1", "8"); got != "2" {
		t.Fatalf("the moved transaction counts %s rows, want 2", got)
	}
	params("SET work_mem = '7MB'")
	query(t, fc, "COMMIT")
	check("SHOW work_mem", "7MB")
	if _, err := fc.CopyFrom(context.Background(), strings.NewReader("10\tc\n"), "COPY t FROM STDIN"); err != nil {
		t.Fatal(err)
	}
	if got, want := query(t, fc, rows), query(t, lc, rows); got != want || want != "1app1,3app2,5y,8e,9f,10c" {
		t.Fatalf("the follower has %q, the leader %q, want 1app1,3app2,5y,8e,9f,10c", got, want)
	}

	// Advisory locks and notifications are the leader's.
	if _, err := lc.Exec(context.Background(), "LISTEN ch").ReadAll(); err != nil {
		t.Fatal(err)
	}
	query(t, fc, "NOTIFY ch, 'n1'; SELECT pg_notify('ch', 'n2')")
	for _, want := range []string{"n1", "n2"} {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		err := lc.WaitForNotification(ctx)
		cancel()
		if err != nil {
			t.Fatalf("waiting for %s on the leader: %v", want, err)
		}
	}
	query(t, fc, "SELECT pg_advisory_lock(42)")
	if got := query(t, lc, "SELECT pg_try_advisory_lock(42)"); got != "f" {
		t.Fatalf("the leader takes the follower's advisory lock: %s", got)
	}
	query(t, fc, "SELECT pg_advisory_unlock(42)")

	// A temp table keeps the session on the leader, where its rows are.
	query(t, fc, "CREATE TEMP TABLE tt (a int); INSERT INTO tt VALUES (7)")
	n := routed
	check("SELECT a FROM tt", "7")
	query(t, fc, "INSERT INTO t VALUES (6, 'z')")
	if routed != n {
		t.Fatalf("Route was asked %d times after the temp table", routed-n)
	}
}

// ServeBackend lets a forwarded connection in with no password, where the server's listener asks for one.
func TestServeBackendTrusts(t *testing.T) {
	s, _ := serve(t, Config{Auth: "scram-sha-256", Password: "pw"})
	near, far := net.Pipe()
	done := make(chan error, 1)
	go func() { done <- s.ServeBackend(far) }()
	cfg, err := pgconn.ParseConfig("host=127.0.0.1 user=postgres dbname=postgres sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	cfg.DialFunc = func(context.Context, string, string) (net.Conn, error) { return near, nil }
	c, err := pgconn.ConnectConfig(context.Background(), cfg)
	if err != nil {
		t.Fatalf("a forwarded connection with no password: %v", err)
	}
	if got := query(t, c, "SELECT current_user"); got != "postgres" {
		t.Fatalf("current_user is %q", got)
	}
	c.Close(context.Background())
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// A Backend whose connection breaks fails the statement with 40001 before COMMIT and with 08007 during it, and the
// next statement that writes asks Route again; an error of ended reaches the client after the write.
func TestDialBackendBrokenAndEnded(t *testing.T) {
	var follower, leader *Server
	leader, _ = serve(t, Config{Commit: applyTo(&follower)})
	var conns []net.Conn
	endErr := error(nil)
	follower, fc := serve(t, Config{Route: func(ctx context.Context, info RouteInfo) (Backend, error) {
		near, far := net.Pipe()
		conns = append(conns, near)
		go leader.ServeBackend(far)
		return DialBackend(ctx, near, info, func(context.Context) error { return endErr })
	}})
	query(t, fc, "CREATE TABLE t (id int)")
	query(t, fc, "BEGIN; INSERT INTO t VALUES (1)")
	conns[len(conns)-1].Close()
	err := fc.Exec(context.Background(), "INSERT INTO t VALUES (2)").Close()
	if pe, ok := err.(*pgconn.PgError); !ok || pe.Code != "40001" {
		t.Fatalf("a broken link before COMMIT: %v, want 40001", err)
	}
	query(t, fc, "ROLLBACK")
	query(t, fc, "BEGIN; INSERT INTO t VALUES (5)")
	conns[len(conns)-1].Close()
	err = fc.Exec(context.Background(), "COMMIT").Close()
	if pe, ok := err.(*pgconn.PgError); !ok || pe.Code != "08007" {
		t.Fatalf("a broken link during COMMIT: %v, want 08007", err)
	}
	n := len(conns)
	query(t, fc, "INSERT INTO t VALUES (3)")
	if len(conns) != n+1 {
		t.Fatalf("Route was asked %d times for the next write, want 1", len(conns)-n)
	}
	query(t, fc, "BEGIN; INSERT INTO t VALUES (6)")
	conns[len(conns)-1].Close()
	if err := fc.ExecParams(context.Background(), "INSERT INTO t VALUES ($1)", [][]byte{[]byte("7")}, nil, nil, nil).Read().Err; !isCode(err, "40001") {
		t.Fatalf("a broken link in the extended protocol: %v, want 40001", err)
	}
	if got := query(t, fc, "SELECT string_agg(id::text, ',') FROM t"); got != "3" {
		t.Fatalf("rows %q, want 3", got)
	}
	endErr = Errorf("40001", "not applied here")
	err = fc.Exec(context.Background(), "INSERT INTO t VALUES (4)").Close()
	if pe, ok := err.(*pgconn.PgError); !ok || pe.Code != "40001" {
		t.Fatalf("an error of ended: %v, want 40001", err)
	}
}

func isCode(err error, code string) bool {
	pe, ok := err.(*pgconn.PgError)
	return ok && pe.Code == code
}

// routed gives a connection to a follower whose Route dials a leader, with the leader's Commit applied to it.
func routed(t *testing.T) *pgconn.PgConn {
	var follower, leader *Server
	leader, _ = serve(t, Config{Commit: applyTo(&follower)})
	follower, fc := serve(t, Config{Route: func(ctx context.Context, info RouteInfo) (Backend, error) {
		return dialLeader(ctx, leader, info, func(context.Context) error { return nil })
	}})
	return fc
}

// SET CONSTRAINTS before the first write moves with the transaction, at the savepoint level that set it.
func TestRouteKeepsSetConstraints(t *testing.T) {
	fc := routed(t)
	query(t, fc, "CREATE TABLE pk (id int PRIMARY KEY)")
	query(t, fc, "CREATE TABLE fk (id int PRIMARY KEY, ref int REFERENCES pk DEFERRABLE)")
	query(t, fc, "BEGIN; SET CONSTRAINTS ALL DEFERRED")
	query(t, fc, "INSERT INTO fk VALUES (1, 15)")
	query(t, fc, "INSERT INTO pk VALUES (15); COMMIT")
	query(t, fc, "BEGIN; SAVEPOINT a; SET CONSTRAINTS fk_ref_fkey DEFERRED; SAVEPOINT b")
	query(t, fc, "INSERT INTO fk VALUES (2, 16)")
	query(t, fc, "ROLLBACK TO a")
	if err := fc.Exec(context.Background(), "INSERT INTO fk VALUES (3, 17)").Close(); !isCode(err, "23503") {
		t.Fatalf("an insert after ROLLBACK TO undid SET CONSTRAINTS: %v, want 23503", err)
	}
	query(t, fc, "ROLLBACK")
	if got := query(t, fc, "SELECT string_agg(id::text, ',') FROM fk"); got != "1" {
		t.Fatalf("rows %q, want 1", got)
	}
}

// PREPARE TRANSACTION in a failed block that runs on the leader ends the block here too, as ROLLBACK does.
func TestRoutePrepareTransactionEndsFailedBlock(t *testing.T) {
	fc := routed(t)
	query(t, fc, "CREATE TEMPORARY TABLE tt (a int)") // the Backend stays with the session
	query(t, fc, "BEGIN; INSERT INTO tt VALUES (1)")
	if err := fc.Exec(context.Background(), "SELECT 1/0").Close(); !isCode(err, "22012") {
		t.Fatalf("SELECT 1/0: %v, want 22012", err)
	}
	query(t, fc, "PREPARE TRANSACTION 'x'")
	if fc.TxStatus() != 'I' {
		t.Fatalf("status %c after PREPARE TRANSACTION, want I", fc.TxStatus())
	}
	if got := query(t, fc, "SELECT count(*) FROM tt"); got != "0" {
		t.Fatalf("rows %q, want 0", got)
	}
}

// PREPARE of a statement that calls a user function stays on the follower, where EXECUTE finds it.
func TestRoutePrepareCallingFunction(t *testing.T) {
	fc := routed(t)
	query(t, fc, "CREATE FUNCTION f(i int) RETURNS text LANGUAGE plpgsql AS $$ BEGIN RETURN i::text; END $$")
	query(t, fc, "PREPARE p AS SELECT f(1)")
	if got := query(t, fc, "EXECUTE p"); got != "1" {
		t.Fatalf("EXECUTE p: %q, want 1", got)
	}
	query(t, fc, "PREPARE q (int8) AS SELECT f($1::int) || pg_typeof($1)")
	if got := query(t, fc, "EXECUTE q(2)"); got != "2bigint" {
		t.Fatalf("EXECUTE q(2): %q, want 2bigint", got)
	}
}

// An Execute that moves to the leader after another in the same pipeline is in an implicit transaction block there
// too: LOCK, which needs one, runs, and VACUUM, which refuses one, fails.
func TestRoutePipelineImplicitBlock(t *testing.T) {
	fc := routed(t)
	query(t, fc, "CREATE TABLE t (id int)")
	for _, c := range []struct{ sql, code string }{{"LOCK t", ""}, {"VACUUM t", "25001"}} {
		p := fc.StartPipeline(context.Background())
		p.SendQueryParams("SELECT 1", nil, nil, nil, nil)
		p.SendQueryParams(c.sql, nil, nil, nil, nil)
		if err := p.Sync(); err != nil {
			t.Fatal(err)
		}
		var errs []error
		for {
			r, err := p.GetResults()
			if err != nil {
				errs = append(errs, err)
				continue
			}
			if rr, ok := r.(*pgconn.ResultReader); ok {
				_, err = rr.Close()
				errs = append(errs, err)
				continue
			}
			if _, ok := r.(*pgconn.PipelineSync); ok {
				break
			}
		}
		if err := p.Close(); err != nil && c.code == "" {
			t.Fatalf("%s: close: %v", c.sql, err)
		}
		if len(errs) < 2 || errs[0] != nil {
			t.Fatalf("%s: results %v", c.sql, errs)
		}
		if c.code == "" && errs[1] != nil || c.code != "" && !isCode(errs[1], c.code) {
			t.Fatalf("%s after SELECT 1 in a pipeline: %v, want %q", c.sql, errs[1], c.code)
		}
	}
}

// currval and lastval after a nextval that ran on the leader give its value: the session keeps the Backend that holds
// it, in-process or dialed.
func TestRouteKeepsSequenceState(t *testing.T) {
	for _, backend := range []func(ctx context.Context, leader *Server, info RouteInfo) (Backend, error){
		func(ctx context.Context, leader *Server, info RouteInfo) (Backend, error) {
			return leader.OpenBackend(ctx, info)
		},
		func(ctx context.Context, leader *Server, info RouteInfo) (Backend, error) {
			return dialLeader(ctx, leader, info, func(context.Context) error { return nil })
		},
	} {
		var follower, leader *Server
		leader, _ = serve(t, Config{Commit: applyTo(&follower)})
		follower, fc := serve(t, Config{Route: func(ctx context.Context, info RouteInfo) (Backend, error) {
			return backend(ctx, leader, info)
		}})
		query(t, fc, "CREATE SEQUENCE s")
		query(t, fc, "SELECT nextval('s')")
		if got := query(t, fc, "SELECT currval('s') || ',' || lastval()"); got != "1,1" {
			t.Fatalf("currval, lastval: %q, want 1,1", got)
		}
	}
}

// A WITH HOLD cursor that a transaction on the leader declared lives in that Backend, so the session keeps it after COMMIT.
func TestRouteKeepsHoldCursor(t *testing.T) {
	fc := routed(t)
	query(t, fc, "CREATE TABLE hc (a int)")
	query(t, fc, "BEGIN; INSERT INTO hc VALUES (1), (2); DECLARE c CURSOR WITH HOLD FOR SELECT a FROM hc ORDER BY a; COMMIT")
	if got := query(t, fc, "FETCH c"); got != "1" {
		t.Fatalf("FETCH of a WITH HOLD cursor after COMMIT: %q, want 1", got)
	}
}

// A cursor that the session declared here stays here when the transaction moves to the leader: FETCH, MOVE and CLOSE
// read it where it is, also when they come in one query string with the write.
func TestRouteReadsLocalCursor(t *testing.T) {
	fc := routed(t)
	query(t, fc, "CREATE TABLE rc (a int)")
	query(t, fc, "INSERT INTO rc VALUES (1), (2)")
	query(t, fc, "BEGIN; DECLARE c CURSOR FOR SELECT a FROM rc ORDER BY a; INSERT INTO rc VALUES (3)")
	if got := query(t, fc, "FETCH c"); got != "1" {
		t.Fatalf("FETCH of a cursor after the transaction moved: %q, want 1", got)
	}
	if got := query(t, fc, "FETCH c; INSERT INTO rc VALUES (4); MOVE PRIOR c; FETCH c"); got != "2,2" {
		t.Fatalf("FETCH in a query string with a write: %q, want 2,2", got)
	}
	query(t, fc, "CLOSE c")
	if err := fc.Exec(context.Background(), "FETCH c").Close(); !isCode(err, "34000") {
		t.Fatalf("FETCH of a closed cursor: %v, want 34000", err)
	}
	query(t, fc, "COMMIT")
	query(t, fc, "DECLARE h CURSOR WITH HOLD FOR SELECT a FROM rc ORDER BY a")
	query(t, fc, "INSERT INTO rc VALUES (5)")
	if got := query(t, fc, "FETCH h"); got != "1" {
		t.Fatalf("FETCH of a WITH HOLD cursor after a write on the leader: %q, want 1", got)
	}
}

// A function that declares a WITH HOLD cursor on the leader keeps the session there past the commit.
func TestRouteKeepsHoldCursorOfFunction(t *testing.T) {
	fc := routed(t)
	query(t, fc, "CREATE TABLE rf (a int)")
	query(t, fc, `CREATE FUNCTION rf_hold() RETURNS void LANGUAGE plpgsql AS $$
		BEGIN INSERT INTO rf VALUES (1), (2); EXECUTE 'DECLARE x CURSOR WITH HOLD FOR SELECT a FROM rf ORDER BY a'; END $$`)
	query(t, fc, "BEGIN; SELECT rf_hold(); COMMIT")
	if got := query(t, fc, "FETCH x"); got != "1" {
		t.Fatalf("FETCH of a WITH HOLD cursor that a function declared: %q, want 1", got)
	}
}

// A query string that is not a transaction block cannot read a cursor of the session after it wrote on the leader.
func TestRouteLocalCursorAfterWriteInStringIsRefused(t *testing.T) {
	fc := routed(t)
	query(t, fc, "CREATE TABLE rs (a int)")
	query(t, fc, "DECLARE h CURSOR WITH HOLD FOR SELECT a FROM rs")
	if err := fc.Exec(context.Background(), "INSERT INTO rs VALUES (1); FETCH h").Close(); !isCode(err, "0A000") {
		t.Fatalf("INSERT; FETCH of a local cursor: %v, want 0A000", err)
	}
	if got := query(t, fc, "SELECT count(*) FROM rs"); got != "0" {
		t.Fatalf("the refused string wrote %q rows", got)
	}
}

// The extended protocol reads a cursor of the session where it is too: Execute of a portal for FETCH, MOVE or CLOSE runs on
// the node after the transaction moved to the leader.
func TestRouteReadsLocalCursorExtended(t *testing.T) {
	fc := routed(t)
	ctx := context.Background()
	query(t, fc, "CREATE TABLE rx (a int)")
	query(t, fc, "INSERT INTO rx VALUES (1), (2), (3)")
	query(t, fc, "BEGIN; DECLARE c CURSOR FOR SELECT a FROM rx ORDER BY a; INSERT INTO rx VALUES (4)")
	rs := fc.ExecParams(ctx, "FETCH 2 FROM c", nil, nil, nil, nil).Read()
	if rs.Err != nil || len(rs.Rows) != 2 || string(rs.Rows[1][0]) != "2" {
		t.Fatalf("FETCH of a cursor through the extended protocol after the move: %+v, %v", rs.Rows, rs.Err)
	}
	if rs := fc.ExecParams(ctx, "MOVE c", nil, nil, nil, nil).Read(); rs.Err != nil {
		t.Fatalf("MOVE: %v", rs.Err)
	}
	if rs := fc.ExecParams(ctx, "CLOSE c", nil, nil, nil, nil).Read(); rs.Err != nil {
		t.Fatalf("CLOSE: %v", rs.Err)
	}
	if rs := fc.ExecParams(ctx, "FETCH c", nil, nil, nil, nil).Read(); !isCode(rs.Err, "34000") {
		t.Fatalf("FETCH of the closed cursor: %v, want 34000", rs.Err)
	}
	query(t, fc, "ROLLBACK")
}

// A DECLARE that goes to the leader with the name of a cursor that the session holds is 42P03, as it is when the cursor is
// there, so that a later FETCH does not read the other cursor silently.
func TestRouteDeclareOfHeldCursorName(t *testing.T) {
	fc := routed(t)
	ctx := context.Background()
	query(t, fc, "CREATE TABLE rd (a int)")
	query(t, fc, "DECLARE h CURSOR WITH HOLD FOR SELECT 7")
	query(t, fc, "BEGIN; INSERT INTO rd VALUES (1)")
	if err := fc.Exec(ctx, "DECLARE h CURSOR FOR SELECT 99").Close(); !isCode(err, "42P03") {
		t.Fatalf("DECLARE of a held name after the move: %v, want 42P03", err)
	}
	query(t, fc, "ROLLBACK")
	query(t, fc, "BEGIN; INSERT INTO rd VALUES (1)")
	if rs := fc.ExecParams(ctx, "DECLARE h CURSOR FOR SELECT 99", nil, nil, nil, nil).Read(); !isCode(rs.Err, "42P03") {
		t.Fatalf("DECLARE of a held name through the extended protocol: %v, want 42P03", rs.Err)
	}
	query(t, fc, "ROLLBACK")
	if got := query(t, fc, "FETCH h"); got != "7" {
		t.Fatalf("the held cursor reads %q, want 7", got)
	}
}

// A function that runs on the leader does not see a cursor of the node (documented in docs/differences.md).
func TestRouteFunctionOnLeaderDoesNotSeeNodeCursor(t *testing.T) {
	fc := routed(t)
	query(t, fc, "CREATE TABLE rn (a int)")
	query(t, fc, `CREATE FUNCTION rn_read() RETURNS int LANGUAGE plpgsql AS $$
		DECLARE x int; BEGIN INSERT INTO rn VALUES (1); EXECUTE 'FETCH h' INTO x; RETURN x; END $$`)
	query(t, fc, "BEGIN; DECLARE h CURSOR FOR SELECT 5")
	if err := fc.Exec(context.Background(), "SELECT rn_read()").Close(); !isCode(err, "34000") {
		t.Fatalf("a function on the leader reading a cursor of the node: %v, want 34000", err)
	}
	query(t, fc, "ROLLBACK")
}
