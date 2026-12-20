package sqlitex

import (
	"context"
	"errors"
	"reflect"
	"testing"
)

// A capture cuts the transaction at each change of the schema of main, and its segments, applied and run in order,
// rebuild the transaction on another database. Temp tables and savepoints that undo no cut cut nothing; a DDL
// statement that fails as it runs leaves a segment with no DDL, one that fails to prepare none.
func TestCaptureSegments(t *testing.T) {
	leader, follower := open(t).db.Writer(), open(t).db.Writer()
	exec(t, leader, "BEGIN IMMEDIATE")
	if err := leader.StartCapture(nil); err != nil {
		t.Fatal(err)
	}
	exec(t, leader, "CREATE TABLE a (id INTEGER PRIMARY KEY, v TEXT)")
	exec(t, leader, "INSERT INTO a VALUES (1, 'a'), (2, 'b')")
	exec(t, leader, "CREATE TEMP TABLE x (v)")
	exec(t, leader, "INSERT INTO x VALUES (1)")
	exec(t, leader, "SAVEPOINT s")
	exec(t, leader, "INSERT INTO a VALUES (3, 'gone')")
	exec(t, leader, "ROLLBACK TO s")
	exec(t, leader, "RELEASE s")
	exec(t, leader, "ALTER TABLE a ADD COLUMN w")
	exec(t, leader, "UPDATE a SET w = ? WHERE id = 1", "w1")
	if _, err := leader.Exec(context.Background(), "CREATE TABLE a (id)"); err == nil {
		t.Fatal("a second CREATE TABLE a succeeded")
	}
	exec(t, leader, "INSERT INTO a VALUES (4, 'a', NULL)")
	if _, err := leader.Exec(context.Background(), "CREATE UNIQUE INDEX ia ON a (v)"); err == nil {
		t.Fatal("a unique index over two 'a' succeeded")
	}
	exec(t, leader, "DELETE FROM a WHERE id IN (2, 4)")
	segs, err := leader.EndCapture()
	if err != nil {
		t.Fatal(err)
	}
	exec(t, leader, "COMMIT")

	var ddl []string
	for _, s := range segs {
		ddl = append(ddl, s.DDL)
	}
	if want := []string{"CREATE TABLE a (id INTEGER PRIMARY KEY, v TEXT)", "ALTER TABLE a ADD COLUMN w", "", ""}; !reflect.DeepEqual(ddl, want) {
		t.Fatalf("segments end with %q, want %q", ddl, want)
	}
	exec(t, follower, "BEGIN IMMEDIATE")
	if err := follower.ApplySegments(context.Background(), segs); err != nil {
		t.Fatal(err)
	}
	exec(t, follower, "COMMIT")
	const dump = "SELECT group_concat(id || ':' || v || ':' || ifnull(w, '-')) FROM (SELECT * FROM a ORDER BY id)"
	if got, want := scalar(t, follower, dump), scalar(t, leader, dump); got != want || want != "1:a:w1" {
		t.Fatalf("the follower has %q, the leader %q, want 1:a:w1", got, want)
	}
}

// A ROLLBACK TO that undoes a schema change the capture already cut leaves segments that do not rebuild the
// transaction: EndCapture says so.
func TestCaptureLostByRollbackTo(t *testing.T) {
	w := open(t).db.Writer()
	exec(t, w, "BEGIN IMMEDIATE")
	exec(t, w, "SAVEPOINT before")
	if err := w.StartCapture(nil); err != nil {
		t.Fatal(err)
	}
	exec(t, w, "SAVEPOINT s")
	exec(t, w, "CREATE TABLE b (v)")
	exec(t, w, "ROLLBACK TO s")
	if _, err := w.EndCapture(); !errors.Is(err, errCaptureLost) {
		t.Fatalf("EndCapture after ROLLBACK TO across a cut: %v, want errCaptureLost", err)
	}
	if err := w.StartCapture(nil); err != nil {
		t.Fatal(err)
	}
	exec(t, w, "CREATE TABLE c (v)")
	exec(t, w, "ROLLBACK TO before")
	if _, err := w.EndCapture(); !errors.Is(err, errCaptureLost) {
		t.Fatalf("EndCapture after ROLLBACK TO a savepoint older than the capture: %v, want errCaptureLost", err)
	}
	exec(t, w, "ROLLBACK")
}

// The rows of the tables that StartCapture's temp names go to Segment.Temp, and only there.
func TestCaptureTemp(t *testing.T) {
	ctx := context.Background()
	leader, follower := open(t).db.Writer(), open(t).db.Writer()
	for _, w := range []*Conn{leader, follower} {
		exec(t, w, "CREATE TABLE a (v)")
		exec(t, w, "CREATE TABLE b (v)")
	}
	exec(t, leader, "BEGIN IMMEDIATE")
	if err := leader.StartCapture(func(table string) bool { return table == "b" }); err != nil {
		t.Fatal(err)
	}
	exec(t, leader, "INSERT INTO a VALUES (1)")
	exec(t, leader, "INSERT INTO b VALUES (2)")
	exec(t, leader, "CREATE INDEX ia ON a (v)")
	exec(t, leader, "INSERT INTO b VALUES (3)")
	segs, err := leader.EndCapture()
	if err != nil {
		t.Fatal(err)
	}
	exec(t, leader, "COMMIT")
	const rows = "SELECT (SELECT group_concat(v) FROM a) || '/' || ifnull((SELECT group_concat(v) FROM b), '-')"
	exec(t, follower, "BEGIN IMMEDIATE")
	if err := follower.ApplySegments(ctx, segs); err != nil {
		t.Fatal(err)
	}
	exec(t, follower, "COMMIT")
	if got := scalar(t, follower, rows); got != "1/-" {
		t.Fatalf("after the segments the follower has %q, want 1/-", got)
	}
	var temp []Segment
	for _, s := range segs {
		temp = append(temp, Segment{Changeset: s.Temp})
	}
	exec(t, follower, "BEGIN IMMEDIATE")
	if err := follower.ApplySegments(ctx, temp); err != nil {
		t.Fatal(err)
	}
	exec(t, follower, "COMMIT")
	if got := scalar(t, follower, rows); got != "1/2,3" {
		t.Fatalf("after the temp rows the follower has %q, want 1/2,3", got)
	}
}

// Captures reuse their sessions while the schema stays, and each one records only its own transaction: not the one
// before, nor a rolled back one, nor a write between captures.
func TestCaptureReusesSessions(t *testing.T) {
	ctx := context.Background()
	leader, follower := open(t).db.Writer(), open(t).db.Writer()
	for _, w := range []*Conn{leader, follower} {
		exec(t, w, "CREATE TABLE a (id INTEGER PRIMARY KEY, v)")
	}
	tx := func(sqls ...string) []Segment {
		t.Helper()
		exec(t, leader, "BEGIN IMMEDIATE")
		if err := leader.StartCapture(nil); err != nil {
			t.Fatal(err)
		}
		for _, sql := range sqls {
			exec(t, leader, sql)
		}
		segs, err := leader.EndCapture()
		if err != nil {
			t.Fatal(err)
		}
		exec(t, leader, "COMMIT")
		return segs
	}
	apply := func(segs []Segment) {
		t.Helper()
		exec(t, follower, "BEGIN IMMEDIATE")
		if err := follower.ApplySegments(ctx, segs); err != nil {
			t.Fatal(err)
		}
		exec(t, follower, "COMMIT")
	}
	apply(tx("INSERT INTO a VALUES (1, 'a')"))
	if leader.spare.main == nil {
		t.Fatal("the capture kept no session")
	}
	exec(t, leader, "BEGIN IMMEDIATE")
	if err := leader.StartCapture(nil); err != nil {
		t.Fatal(err)
	}
	exec(t, leader, "INSERT INTO a VALUES (2, 'rolled back')")
	leader.DropCapture()
	exec(t, leader, "ROLLBACK")
	apply(tx("INSERT INTO a VALUES (3, 'c')"))
	exec(t, leader, "UPDATE a SET v = 'outside' WHERE id = 3") // between captures: not replicated
	apply(tx("INSERT INTO a VALUES (4, 'd')", "UPDATE a SET v = 'a2' WHERE id = 1"))
	if leader.spare.main == nil {
		t.Fatal("the capture kept no session")
	}
	const rows = "SELECT group_concat(id || v) FROM (SELECT * FROM a ORDER BY id)"
	if got := scalar(t, follower, rows); got != "1a2,3c,4d" {
		t.Fatalf("the follower has %q, want 1a2,3c,4d", got)
	}

	// A schema change ends the reuse: the sessions after it are new, and the capture that made it keeps none.
	apply(tx("ALTER TABLE a ADD COLUMN w", "UPDATE a SET w = 'x' WHERE id = 4"))
	if leader.spare.main != nil {
		t.Fatal("a capture with a schema change kept its sessions")
	}
	exec(t, leader, "UPDATE a SET v = 'c' WHERE id = 3") // as the follower has it
	apply(tx("UPDATE a SET w = 'y' WHERE id = 1"))
	const all = "SELECT group_concat(id || v || ifnull(w, '-')) FROM (SELECT * FROM a ORDER BY id)"
	if got, want := scalar(t, follower, all), scalar(t, leader, all); got != want {
		t.Fatalf("the follower has %q, the leader %q", got, want)
	}
}
