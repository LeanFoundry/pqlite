package server

import (
	"context"
	"errors"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

// routedPair gives a follower connection whose Route dials a leader, and a connection to the leader.
func routedPair(t *testing.T) (follower, leader *pgconn.PgConn) { return routedPairVia(t, false) }

// routedPairVia is routedPair with a Backend that OpenBackend gives, which runs in this process, if open is true.
func routedPairVia(t *testing.T, open bool) (follower, leader *pgconn.PgConn) {
	var fs, ls *Server
	ls, lc := serve(t, Config{Commit: applyTo(&fs)})
	fs, fc := serve(t, Config{Route: func(ctx context.Context, info RouteInfo) (Backend, error) {
		if open {
			return ls.OpenBackend(ctx, info)
		}
		return dialLeader(ctx, ls, info, func(context.Context) error { return nil })
	}})
	return fc, lc
}

// A block that moved to the leader and then met an error here is a failed block: COMMIT answers ROLLBACK, as in
// PostgreSQL, and the leader rolls the transaction back.
func TestRouteFailedBlockCommitRollsBack(t *testing.T) {
	for _, open := range []bool{false, true} {
		routeFailedBlockCommitRollsBack(t, open)
	}
}

func routeFailedBlockCommitRollsBack(t *testing.T, open bool) {
	fc, lc := routedPairVia(t, open)
	query(t, fc, "CREATE TABLE t (a int)")
	for _, bad := range []string{"SELEC 1", "SELECT * FROM nonexistent", "SELECT 1/0"} {
		query(t, fc, "BEGIN")
		query(t, fc, "INSERT INTO t VALUES (1)")
		if err := fc.Exec(context.Background(), bad).Close(); err == nil {
			t.Fatalf("%s: no error", bad)
		}
		rs, err := fc.Exec(context.Background(), "COMMIT").ReadAll()
		if err != nil || len(rs) != 1 || rs[0].CommandTag.String() != "ROLLBACK" {
			t.Fatalf("%s then COMMIT: %v %v, want tag ROLLBACK", bad, rs, err)
		}
		if got := query(t, lc, "SELECT count(*) FROM t"); got != "0" {
			t.Fatalf("%s then COMMIT left %s rows on the leader, want 0", bad, got)
		}
	}
}

// An error of Parse or Bind in a moved block fails it the same way.
func TestRouteFailedBlockExtendedError(t *testing.T) {
	for _, open := range []bool{false, true} {
		routeFailedBlockExtendedError(t, open)
	}
}

func routeFailedBlockExtendedError(t *testing.T, open bool) {
	fc, lc := routedPairVia(t, open)
	query(t, fc, "CREATE TABLE t (a int)")
	query(t, fc, "BEGIN; INSERT INTO t VALUES (1)")
	if err := fc.ExecParams(context.Background(), "SELEC $1", [][]byte{[]byte("1")}, nil, nil, nil).Read().Err; err == nil {
		t.Fatal("a Parse error did not fail")
	}
	rs, err := fc.Exec(context.Background(), "COMMIT").ReadAll()
	if err != nil || len(rs) != 1 || rs[0].CommandTag.String() != "ROLLBACK" {
		t.Fatalf("COMMIT after a Parse error: %v %v, want ROLLBACK", rs, err)
	}
	if got := query(t, lc, "SELECT count(*) FROM t"); got != "0" {
		t.Fatalf("the leader has %s rows, want 0", got)
	}
	query(t, fc, "BEGIN; INSERT INTO t VALUES (2)")
	if err := fc.ExecParams(context.Background(), "INSERT INTO t VALUES ($1::int)", [][]byte{[]byte("x")}, nil, nil, nil).Read().Err; !isCode(err, "22P02") {
		t.Fatalf("a Bind error: %v, want 22P02", err)
	}
	rs, err = fc.Exec(context.Background(), "COMMIT").ReadAll()
	if err != nil || len(rs) != 1 || rs[0].CommandTag.String() != "ROLLBACK" {
		t.Fatalf("COMMIT after a Bind error: %v %v, want ROLLBACK", rs, err)
	}
	if got := query(t, lc, "SELECT count(*) FROM t"); got != "0" {
		t.Fatalf("the leader has %s rows, want 0", got)
	}
}

// pipelineErrors sends the statements of sqls with their parameters in one pipeline, as one implicit transaction,
// and gives the error that each result carries.
func pipelineErrors(t *testing.T, c *pgconn.PgConn, sqls []string, args []string) []error {
	t.Helper()
	p := c.StartPipeline(context.Background())
	for i, sql := range sqls {
		var params [][]byte
		if args[i] != "" {
			params = [][]byte{[]byte(args[i])}
		}
		p.SendQueryParams(sql, params, nil, nil, nil)
	}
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
			_, err := rr.Close()
			errs = append(errs, err)
			continue
		}
		if _, ok := r.(*pgconn.PipelineSync); ok {
			break
		}
	}
	p.Close()
	return errs
}

// An error before Sync undoes the implicit transaction of the pipeline on the leader too, whether this node or the
// leader met it.
func TestRoutePipelineErrorRollsBack(t *testing.T) {
	for _, open := range []bool{false, true} {
		routePipelineErrorRollsBack(t, open)
	}
}

func routePipelineErrorRollsBack(t *testing.T, open bool) {
	fc, lc := routedPairVia(t, open)
	query(t, fc, "CREATE TABLE t (a int PRIMARY KEY)")
	for _, c := range []struct{ name, bad, arg, code string }{
		{"a Bind error here", "INSERT INTO t VALUES ($1::int)", "x", "22P02"},
		{"an error of the leader", "INSERT INTO t VALUES ($1::int)", "1", "23505"},
	} {
		errs := pipelineErrors(t, fc, []string{"INSERT INTO t VALUES ($1::int)", c.bad}, []string{"1", c.arg})
		if len(errs) < 2 || errs[0] != nil || !isCode(errs[1], c.code) {
			t.Fatalf("%s: results %v, want %s from the second", c.name, errs, c.code)
		}
		if got := query(t, lc, "SELECT count(*) FROM t"); got != "0" {
			t.Fatalf("%s: the leader has %s rows after the pipeline, want 0", c.name, got)
		}
		if fc.TxStatus() != 'I' {
			t.Fatalf("%s: status %c", c.name, fc.TxStatus())
		}
	}
}

// A REPEATABLE READ or SERIALIZABLE transaction that has read data from its snapshot cannot move to the leader, which
// would run its writes on a later state: it fails with 40001, whether or not another transaction committed
// meanwhile. One that has read nothing moves, and so does a READ COMMITTED one.
func TestRouteSnapshotTransactionDoesNotMove(t *testing.T) {
	for _, level := range []string{"REPEATABLE READ", "SERIALIZABLE"} {
		fc, lc := routedPair(t)
		query(t, fc, "CREATE TABLE IF NOT EXISTS acct (id int PRIMARY KEY, v int)")
		query(t, fc, "INSERT INTO acct VALUES (1, 100)")
		query(t, fc, "BEGIN ISOLATION LEVEL "+level)
		if got := query(t, fc, "SELECT v FROM acct WHERE id = 1"); got != "100" {
			t.Fatalf("%s: read %s", level, got)
		}
		query(t, lc, "UPDATE acct SET v = v + 1 WHERE id = 1")
		err := fc.Exec(context.Background(), "UPDATE acct SET v = v + 10 WHERE id = 1").Close()
		if !isCode(err, "40001") {
			t.Fatalf("%s: UPDATE after a concurrent commit: %v, want 40001", level, err)
		}
		query(t, fc, "ROLLBACK")

		// The extended protocol moves at Execute and fails the same way.
		query(t, fc, "BEGIN ISOLATION LEVEL "+level)
		query(t, fc, "SELECT v FROM acct")
		if err := fc.ExecParams(context.Background(), "UPDATE acct SET v = $1", [][]byte{[]byte("5")}, nil, nil, nil).Read().Err; !isCode(err, "40001") {
			t.Fatalf("%s: extended UPDATE: %v, want 40001", level, err)
		}
		query(t, fc, "ROLLBACK")
		if got := query(t, lc, "SELECT v FROM acct"); got != "101" {
			t.Fatalf("%s: the leader has v = %s, want 101", level, got)
		}

		query(t, fc, "BEGIN ISOLATION LEVEL "+level+"; UPDATE acct SET v = 7; COMMIT")
		if got := query(t, lc, "SELECT v FROM acct"); got != "7" {
			t.Fatalf("%s: a transaction that read nothing: v = %s, want 7", level, got)
		}
		query(t, fc, "BEGIN; SELECT v FROM acct; UPDATE acct SET v = 8; COMMIT")
		if got := query(t, lc, "SELECT v FROM acct"); got != "8" {
			t.Fatalf("READ COMMITTED: v = %s, want 8", got)
		}
		query(t, fc, "DROP TABLE acct")
	}
}

// A temp table whose CREATE was rolled back is not a temp table: its OID may become a regular table, whose rows must
// replicate.
func TestRolledBackTempTableIsNotTemp(t *testing.T) {
	s, c := serve(t, Config{})
	oid := query(t, c, "BEGIN; CREATE TEMP TABLE tt (a int); SELECT 'tt'::regclass::oid")
	if !s.cat.IsTemp("t" + oid) {
		t.Fatalf("t%s is not temporary inside the transaction", oid)
	}
	query(t, c, "ROLLBACK")
	if s.cat.IsTemp("t" + oid) {
		t.Fatalf("t%s is still temporary after ROLLBACK", oid)
	}
	oid = query(t, c, "CREATE TEMP TABLE tt2 (a int); SELECT 'tt2'::regclass::oid")
	if !s.cat.IsTemp("t" + oid) {
		t.Fatalf("t%s is not temporary after COMMIT", oid)
	}
}

// A STORED generated column is computed by SQLite on the node that applies a change as on the node that wrote it, and a
// changeset does not carry it: with a Commit hook its expression runs under the default settings of a new session on
// both, so that the stored value does not depend on extra_float_digits or bytea_output of the writing session.
// Without a hook the session's own settings apply, as in PostgreSQL.
func TestGeneratedColumnIgnoresSettingsUnderCommitHook(t *testing.T) {
	var follower *Server
	_, lc := serve(t, Config{Commit: applyTo(&follower)})
	follower, fc := serve(t, Config{})
	_, sc := serve(t, Config{})
	const ddl = "CREATE TABLE g (f float8, b bytea, s text GENERATED ALWAYS AS (f::text) STORED, e text GENERATED ALWAYS AS (b::text) STORED)"
	const settings = "SET extra_float_digits = 0; SET bytea_output = 'escape'"
	const row = "INSERT INTO g (f, b) VALUES (pi(), '\\x5c41'::bytea)"
	for _, c := range []*pgconn.PgConn{lc, sc} {
		query(t, c, ddl)
		query(t, c, settings)
		query(t, c, row)
	}
	const read = "SELECT s || ' ' || e FROM g"
	l, f := query(t, lc, read), query(t, fc, read)
	if l != f || l != `3.141592653589793 \x5c41` {
		t.Fatalf("the leader has %q, the follower %q, want 3.141592653589793 \\x5c41 on both", l, f)
	}
	if got := query(t, sc, read); got != `3.14159265358979 \\A` {
		t.Fatalf("without a hook: %q, want the session's settings: 3.14159265358979 \\\\A", got)
	}
}

// A cancel inside a moved block fails the block, as in PostgreSQL: the statement gets 57014, later statements 25P02, and
// COMMIT answers ROLLBACK. The leader's transaction goes with the link (the cancel is not sent to it), so ROLLBACK TO
// cannot revive the block, which it can in PostgreSQL.
func TestRouteCancelFailsBlock(t *testing.T) {
	for _, open := range []bool{false, true} {
		fc, lc := routedPairVia(t, open)
		query(t, fc, "CREATE TABLE t (a int)")
		query(t, fc, "BEGIN; INSERT INTO t VALUES (1); SAVEPOINT s")
		go func() {
			time.Sleep(300 * time.Millisecond)
			fc.CancelRequest(context.Background())
		}()
		err := fc.Exec(context.Background(), "SELECT pg_sleep(3)").Close()
		if !isCode(err, "57014") {
			t.Fatalf("open=%v: the canceled statement: %v, want 57014", open, err)
		}
		if fc.TxStatus() != 'E' {
			t.Fatalf("open=%v: status %c after the cancel, want E", open, fc.TxStatus())
		}
		if open {
			// The Backend is a session in this process: it fails its own block, and ROLLBACK TO revives both.
			query(t, fc, "ROLLBACK TO s")
			query(t, fc, "COMMIT")
			if got := query(t, lc, "SELECT count(*) FROM t"); got != "1" {
				t.Fatalf("open=%v: the leader has %s rows, want 1", open, got)
			}
			continue
		}
		if err := fc.Exec(context.Background(), "SELECT 1").Close(); !isCode(err, "25P02") {
			t.Fatalf("a statement in the failed block: %v, want 25P02", err)
		}
		if err := fc.Exec(context.Background(), "ROLLBACK TO s").Close(); !isCode(err, "25P02") {
			t.Fatalf("ROLLBACK TO after the link ended: %v, want 25P02", err)
		}
		rs, err := fc.Exec(context.Background(), "COMMIT").ReadAll()
		if err != nil || len(rs) != 1 || rs[0].CommandTag.String() != "ROLLBACK" {
			t.Fatalf("COMMIT: %v %v, want ROLLBACK", rs, err)
		}
		if got := query(t, lc, "SELECT count(*) FROM t"); got != "0" {
			t.Fatalf("the leader has %s rows, want 0", got)
		}
		if fc.TxStatus() != 'I' {
			t.Fatalf("status %c after COMMIT", fc.TxStatus())
		}
	}
}

// A session that keeps its Backend for good (it holds a sequence value for currval) cannot go on once the connection to
// the Backend broke: the state there is lost. The client connection ends with FATAL 08006 (08007 when the connection broke during a commit), as PostgreSQL ends a
// connection whose backend died, and does not answer every later statement with the same error.
func TestRouteStickyBackendBrokenEndsConnection(t *testing.T) {
	var follower, leader *Server
	leader, _ = serve(t, Config{Commit: applyTo(&follower)})
	var far net.Conn
	routes := 0
	follower, fc := serve(t, Config{Route: func(ctx context.Context, info RouteInfo) (Backend, error) {
		routes++
		near, f := net.Pipe()
		far = f
		go leader.ServeBackend(f)
		return DialBackend(ctx, near, info, nil)
	}})
	query(t, fc, "CREATE SEQUENCE s")
	query(t, fc, "SELECT nextval('s')")
	before := routes
	far.Close()
	err := fc.Exec(context.Background(), "SELECT 1").Close()
	var pe *pgconn.PgError
	if !errors.As(err, &pe) || pe.Code != "08006" || pe.Severity != "FATAL" {
		t.Fatalf("SELECT 1 after the Backend broke: %v, want FATAL 08006", err)
	}
	if err := fc.Exec(context.Background(), "SELECT 1").Close(); err == nil || !fc.IsClosed() {
		t.Fatalf("the connection stays open (closed %v, err %v)", fc.IsClosed(), err)
	}
	if routes != before {
		t.Fatalf("routes %d after the break, want %d: the session asked for another Backend", routes, before)
	}
}

// Parse, Bind and Describe of the extended protocol inside a block that moved to the leader use the leader's catalog:
// a table that the block created is there and not on this node. A statement that was prepared there is a statement
// here afterwards, analysed again on this node's catalog when it is used outside the block.
func TestRouteExtendedMessagesUseLeaderCatalog(t *testing.T) {
	for _, open := range []bool{false, true} {
		fc, lc := routedPairVia(t, open)
		ctx := context.Background()
		query(t, fc, "BEGIN; CREATE TABLE nx (a int, b text)")
		r := fc.ExecParams(ctx, "INSERT INTO nx VALUES ($1, $2)", [][]byte{[]byte("1"), []byte("x")}, nil, nil, nil).Read()
		if r.Err != nil {
			t.Fatalf("open=%v: extended INSERT into a table made in the block: %v", open, r.Err)
		}
		sd, err := fc.Prepare(ctx, "ps", "SELECT b, a FROM nx WHERE a = $1", nil)
		if err != nil {
			t.Fatalf("open=%v: Prepare of a query on that table: %v", open, err)
		}
		if len(sd.ParamOIDs) != 1 || sd.ParamOIDs[0] != 23 || len(sd.Fields) != 2 || string(sd.Fields[0].Name) != "b" || sd.Fields[0].DataTypeOID != 25 || sd.Fields[1].DataTypeOID != 23 {
			t.Fatalf("open=%v: described %v %v, want ($1 int4) (b text, a int4)", open, sd.ParamOIDs, sd.Fields)
		}
		rr := fc.ExecPrepared(ctx, "ps", [][]byte{[]byte("1")}, nil, nil).Read()
		if rr.Err != nil || len(rr.Rows) != 1 || string(rr.Rows[0][0]) != "x" {
			t.Fatalf("open=%v: Execute of the prepared query in the block: %v %q", open, rr.Err, rr.Rows)
		}
		if err := fc.Exec(ctx, "SELEC 1").Close(); err == nil {
			t.Fatal("a syntax error passed")
		}
		query(t, fc, "ROLLBACK")
		query(t, fc, "BEGIN; CREATE TABLE ny (a int)")
		fc.ExecParams(ctx, "INSERT INTO ny VALUES ($1)", [][]byte{[]byte("7")}, nil, nil, nil).Read()
		if _, err := fc.Prepare(ctx, "pn", "SELECT a FROM ny WHERE a = $1", nil); err != nil {
			t.Fatalf("open=%v: Prepare in the second block: %v", open, err)
		}
		query(t, fc, "COMMIT")
		rr = fc.ExecPrepared(ctx, "pn", [][]byte{[]byte("7")}, nil, nil).Read()
		if rr.Err != nil || len(rr.Rows) != 1 || string(rr.Rows[0][0]) != "7" {
			t.Fatalf("open=%v: Execute outside the block of a statement prepared in it: %v %q", open, rr.Err, rr.Rows)
		}
		if got := query(t, lc, "SELECT count(*) FROM ny"); got != "1" {
			t.Fatalf("open=%v: the leader has %s rows in ny, want 1", open, got)
		}
	}
}

// The 40001 of a snapshot transaction that has read and then needs the leader's writer comes before the session has a
// Backend, so that the failed block is as in PostgreSQL: ROLLBACK TO a savepoint revives it, COMMIT of a failed one
// answers ROLLBACK, and no statement runs on the leader.
func TestRouteSnapshotRefusalLeavesNoBackend(t *testing.T) {
	for _, open := range []bool{false, true} {
		fc, lc := routedPairVia(t, open)
		ctx := context.Background()
		query(t, fc, "CREATE TABLE acct (id int, v int); INSERT INTO acct VALUES (1, 10)")
		tag := func(sql string) string {
			t.Helper()
			rs, err := fc.Exec(ctx, sql).ReadAll()
			if err != nil || len(rs) == 0 {
				t.Fatalf("open=%v: %s: %v", open, sql, err)
			}
			return rs[len(rs)-1].CommandTag.String()
		}
		query(t, fc, "BEGIN ISOLATION LEVEL REPEATABLE READ; SAVEPOINT s; SELECT v FROM acct")
		if err := fc.Exec(ctx, "UPDATE acct SET v = v + 1").Close(); !isCode(err, "40001") {
			t.Fatalf("open=%v: UPDATE after a read: %v, want 40001", open, err)
		}
		if got := tag("ROLLBACK TO s"); got != "ROLLBACK" {
			t.Fatalf("open=%v: ROLLBACK TO after the refusal: %q", open, got)
		}
		if got := tag("COMMIT"); got != "COMMIT" {
			t.Fatalf("open=%v: COMMIT of the revived block: %q", open, got)
		}
		query(t, fc, "BEGIN ISOLATION LEVEL REPEATABLE READ; SELECT v FROM acct")
		if err := fc.Exec(ctx, "UPDATE acct SET v = v + 1").Close(); !isCode(err, "40001") {
			t.Fatalf("open=%v: UPDATE after a read: %v, want 40001", open, err)
		}
		if got := tag("COMMIT"); got != "ROLLBACK" {
			t.Fatalf("open=%v: COMMIT of the failed block: %q, want ROLLBACK", open, got)
		}
		if got := query(t, lc, "SELECT v FROM acct"); got != "10" {
			t.Fatalf("open=%v: the leader has v = %s, want 10", open, got)
		}
	}
}

// A statement prepared inside a moved block is revalidated on the leader when DDL has run there since: its result type
// may have changed, which is 0A000 as in PostgreSQL, and not rows of another shape than the described one.
func TestRoutePreparedInMovedBlockRevalidates(t *testing.T) {
	for _, open := range []bool{false, true} {
		fc, _ := routedPairVia(t, open)
		ctx := context.Background()
		query(t, fc, "BEGIN; CREATE TABLE nx2 (a int); INSERT INTO nx2 VALUES (1)")
		if _, err := fc.Prepare(ctx, "ps3", "SELECT * FROM nx2", nil); err != nil {
			t.Fatalf("open=%v: Prepare: %v", open, err)
		}
		rr := fc.ExecPrepared(ctx, "ps3", nil, nil, nil).Read()
		if rr.Err != nil || len(rr.Rows) != 1 {
			t.Fatalf("open=%v: Execute before the DDL: %v %q", open, rr.Err, rr.Rows)
		}
		query(t, fc, "ALTER TABLE nx2 ADD COLUMN c int DEFAULT 9")
		rr = fc.ExecPrepared(ctx, "ps3", nil, nil, nil).Read()
		if !isCode(rr.Err, "0A000") {
			t.Fatalf("open=%v: Execute after ADD COLUMN: %v %q, want 0A000", open, rr.Err, rr.Rows)
		}
		query(t, fc, "ROLLBACK")
	}
}

// A CHECK constraint is evaluated by SQLite on every node that applies a change, under the default settings of a new
// session there, so the leader evaluates it under them too: a row that the follower's apply would reject is rejected
// at the leader with 23514, and no node keeps a row that another refused.
func TestCheckConstraintIgnoresSettingsUnderCommitHook(t *testing.T) {
	var follower *Server
	_, lc := serve(t, Config{Commit: applyTo(&follower)})
	follower, fc := serve(t, Config{})
	query(t, lc, "CREATE TABLE c (f float8 CHECK (f::text <> '3.141592653589793'))")
	query(t, lc, "SET extra_float_digits = 0")
	err := lc.Exec(context.Background(), "INSERT INTO c VALUES (pi())").Close()
	if !isCode(err, "23514") {
		t.Fatalf("INSERT of a row whose text under the default settings is refused: %v, want 23514 at the leader", err)
	}
	if l, f := query(t, lc, "SELECT count(*) FROM c"), query(t, fc, "SELECT count(*) FROM c"); l != "0" || f != "0" {
		t.Fatalf("rows: leader %s, follower %s, want 0 and 0", l, f)
	}
}

// DDL that a function runs in a moved block changes the result of a statement prepared there as DDL at the top level
// does: the leader reports that its catalog changed, and the next Execute describes the statement again.
func TestRoutePreparedInMovedBlockSeesDDLOfFunction(t *testing.T) {
	for _, open := range []bool{false, true} {
		fc, _ := routedPairVia(t, open)
		ctx := context.Background()
		query(t, fc, "CREATE TABLE q (a int)")
		query(t, fc, "CREATE FUNCTION addcol() RETURNS int LANGUAGE plpgsql AS $$ BEGIN ALTER TABLE q ADD COLUMN z int; RETURN 1; END $$")
		query(t, fc, "BEGIN; INSERT INTO q VALUES (2)")
		if _, err := fc.Prepare(ctx, "ps7", "SELECT * FROM q", nil); err != nil {
			t.Fatalf("open=%v: Prepare: %v", open, err)
		}
		query(t, fc, "SELECT addcol()")
		rr := fc.ExecPrepared(ctx, "ps7", nil, nil, nil).Read()
		if !isCode(rr.Err, "0A000") {
			t.Fatalf("open=%v: Execute after the function added a column: %v %q, want 0A000", open, rr.Err, rr.Rows)
		}
		query(t, fc, "ROLLBACK")
	}
}

// A server whose Route runs a transaction here (it gives no Backend, as on the node that writes) does not refuse a
// snapshot transaction that has read and then writes: the refusal is for a transaction that would move.
func TestRouteHereSnapshotTransactionWrites(t *testing.T) {
	for _, level := range []string{"REPEATABLE READ", "SERIALIZABLE"} {
		_, c := serve(t, Config{Route: func(context.Context, RouteInfo) (Backend, error) { return nil, nil }})
		query(t, c, "CREATE TABLE acct (id int, v int); INSERT INTO acct VALUES (1, 10)")
		query(t, c, "BEGIN ISOLATION LEVEL "+level)
		query(t, c, "SELECT v FROM acct")
		if err := c.Exec(context.Background(), "UPDATE acct SET v = v + 1").Close(); err != nil {
			t.Fatalf("%s: UPDATE after a read: %v", level, err)
		}
		query(t, c, "COMMIT")
		if got := query(t, c, "SELECT v FROM acct"); got != "11" {
			t.Fatalf("%s: v = %s, want 11", level, got)
		}
		query(t, c, "DROP TABLE acct")
	}
}

// A session that holds a session advisory lock on a server that then stops writing (its Route starts to give a
// Backend, as on a cluster leader that lost its leadership) ends with FATAL 57P01 when it next needs the writer, as a
// PostgreSQL failover ends the connections of the old primary: the lock is not the cluster's any more, and the
// statement must not run on the new writer as if the session still held it.
func TestRouteLocalLockEndsSessionWhenRouted(t *testing.T) {
	var fs *Server
	leader, _ := serve(t, Config{Commit: applyTo(&fs)})
	var moved atomic.Bool
	fs, fc := serve(t, Config{Route: func(ctx context.Context, info RouteInfo) (Backend, error) {
		if !moved.Load() {
			return nil, nil
		}
		return dialLeader(ctx, leader, info, func(context.Context) error { return nil })
	}})
	query(t, fc, "SELECT pg_advisory_lock(1)")
	moved.Store(true)
	err := fc.Exec(context.Background(), "SELECT pg_advisory_unlock(1)").Close()
	var pe *pgconn.PgError
	if !errors.As(err, &pe) || pe.Code != "57P01" || pe.Severity != "FATAL" {
		t.Fatalf("unlock after the server stopped writing: %v, want FATAL 57P01", err)
	}
	if err := fc.Exec(context.Background(), "SELECT 1").Close(); err == nil || !fc.IsClosed() {
		t.Fatalf("the connection stays open (closed %v, err %v)", fc.IsClosed(), err)
	}

	// A session that holds no session lock moves.
	_, fc2 := serve(t, Config{Route: func(ctx context.Context, info RouteInfo) (Backend, error) {
		return dialLeader(ctx, leader, info, func(context.Context) error { return nil })
	}})
	if got := query(t, fc2, "SELECT pg_try_advisory_lock(2)"); got != "t" {
		t.Fatalf("a session without local locks: %s", got)
	}
}

// A session that has a temp schema on a server that stops writing ends at its next statement that needs the writer,
// as one that holds an advisory lock does: its temporary objects are not on the server that writes now.
func TestRouteLocalTempEndsSessionWhenRouted(t *testing.T) {
	var fs *Server
	leader, _ := serve(t, Config{Commit: applyTo(&fs)})
	var moved atomic.Bool
	fs, fc := serve(t, Config{Route: func(ctx context.Context, info RouteInfo) (Backend, error) {
		if !moved.Load() {
			return nil, nil
		}
		return dialLeader(ctx, leader, info, func(context.Context) error { return nil })
	}})
	query(t, fc, "CREATE TEMP TABLE tt (a int)")
	moved.Store(true)
	err := fc.Exec(context.Background(), "INSERT INTO tt VALUES (1)").Close()
	var pe *pgconn.PgError
	if !errors.As(err, &pe) || pe.Code != "57P01" || pe.Severity != "FATAL" {
		t.Fatalf("INSERT into a temp table after the server stopped writing: %v, want FATAL 57P01", err)
	}
}
