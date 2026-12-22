// Copyright (c) 2026 The liustack/sqlite Authors.
// SPDX-License-Identifier: MIT
// Use of this source code is governed by the MIT license in LICENSE at the
// root of this repository.

//go:build ((linux || darwin) && (amd64 || arm64)) || (windows && (amd64 || arm64))

package raw_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	osexec "os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/LeanFoundry/pqlite/third_party/liustack-sqlite"
	"github.com/LeanFoundry/pqlite/third_party/liustack-sqlite/raw"
)

var ctx = context.Background()

func open(t *testing.T, name string) *sql.DB {
	t.Helper()
	path := filepath.ToSlash(filepath.Join(t.TempDir(), name))
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(10000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func conn(t *testing.T, db *sql.DB) *sql.Conn {
	t.Helper()
	c, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

func exec(t *testing.T, c *sql.Conn, q string) {
	t.Helper()
	if _, err := c.ExecContext(ctx, q); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
}

// withRaw runs fn with the raw connection of c.
func withRaw(t *testing.T, c *sql.Conn, fn func(*raw.Conn) error) {
	t.Helper()
	err := c.Raw(func(dc any) error {
		r, err := raw.FromDriverConn(dc)
		if err != nil {
			return err
		}
		return fn(r)
	})
	if err != nil {
		t.Fatal(err)
	}
}

// A session records a transaction that then rolls back, and its changeset
// replays the rows on another database, once: a second apply stops at the
// first conflict.
func TestSessionReplay(t *testing.T) {
	leader, follower := conn(t, open(t, "leader.db")), conn(t, open(t, "follower.db"))
	for _, c := range []*sql.Conn{leader, follower} {
		exec(t, c, "CREATE TABLE t(id INTEGER PRIMARY KEY, v TEXT); CREATE TABLE n(v)")
	}
	var s *raw.Session
	withRaw(t, leader, func(r *raw.Conn) (err error) {
		s, err = r.NewSession("main", true)
		if err != nil {
			return err
		}
		return s.Attach("")
	})
	defer withRaw(t, leader, func(*raw.Conn) error { s.Delete(); return nil })
	exec(t, leader, "BEGIN IMMEDIATE; INSERT INTO t VALUES (1, 'a'), (2, 'b'); INSERT INTO n VALUES ('no key')")
	var cs []byte
	withRaw(t, leader, func(*raw.Conn) (err error) { cs, err = s.Changeset(); return err })
	exec(t, leader, "ROLLBACK")

	var before int64
	withRaw(t, follower, func(r *raw.Conn) error {
		n, err := r.CountChanges(cs)
		if n != 3 || err != nil {
			t.Errorf("CountChanges: %d %v, want 3", n, err)
		}
		before = r.TotalChanges()
		return nil
	})
	exec(t, follower, "BEGIN IMMEDIATE")
	withRaw(t, follower, func(r *raw.Conn) error {
		if err := r.ApplyChangeset(cs, raw.ApplyNoSavepoint); err != nil {
			return err
		}
		if got := r.TotalChanges() - before; got != 3 {
			t.Errorf("apply changed %d rows, want 3", got)
		}
		return nil
	})
	exec(t, follower, "COMMIT")
	var got string
	if err := follower.QueryRowContext(ctx, "SELECT group_concat(id || v) || (SELECT v FROM n) FROM t").Scan(&got); err != nil || got != "1a,2bno key" {
		t.Fatalf("follower has %q %v", got, err)
	}

	exec(t, follower, "BEGIN IMMEDIATE")
	withRaw(t, follower, func(r *raw.Conn) error {
		var e *sqlite.Error
		if err := r.ApplyChangeset(cs, raw.ApplyNoSavepoint); !errors.As(err, &e) || e.Code() != sqlite.ABORT {
			t.Errorf("apply of rows already there: %v, want ABORT", err)
		}
		return nil
	})
	exec(t, follower, "ROLLBACK")
}

// A session that records a table by its rowid holds one change per row,
// whatever the number of rows: a transaction that updates 300 rows twice
// replays on a copy of the table as it was. The session's hash table grows
// at 128 and 256 rows; SQLite 3.54.1 as released then lost the rows it held
// and recorded a second change for each, which the apply stops at.
func TestSessionRowidTableGrows(t *testing.T) {
	leader, follower := conn(t, open(t, "leader.db")), conn(t, open(t, "follower.db"))
	for _, c := range []*sql.Conn{leader, follower} {
		exec(t, c, "CREATE TABLE n(v); WITH RECURSIVE c(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM c WHERE i<300) INSERT INTO n SELECT i FROM c")
	}
	var s *raw.Session
	withRaw(t, leader, func(r *raw.Conn) (err error) {
		s, err = r.NewSession("main", true)
		if err != nil {
			return err
		}
		return s.Attach("")
	})
	defer withRaw(t, leader, func(*raw.Conn) error { s.Delete(); return nil })
	exec(t, leader, "BEGIN IMMEDIATE; UPDATE n SET v = v + 1; UPDATE n SET v = v + 1")
	var cs []byte
	withRaw(t, leader, func(*raw.Conn) (err error) { cs, err = s.Changeset(); return err })
	exec(t, leader, "COMMIT")

	exec(t, follower, "BEGIN IMMEDIATE")
	withRaw(t, follower, func(r *raw.Conn) error {
		if n, err := r.CountChanges(cs); n != 300 || err != nil {
			t.Errorf("CountChanges: %d %v, want 300", n, err)
		}
		return r.ApplyChangeset(cs, raw.ApplyNoSavepoint)
	})
	exec(t, follower, "COMMIT")
	var got int64
	if err := follower.QueryRowContext(ctx, "SELECT sum(v) FROM n").Scan(&got); err != nil || got != 45750 {
		t.Fatalf("follower's sum is %d %v, want 45750", got, err)
	}
}

// One open transaction is cut into segments at each schema change: a
// session records the rows between two changes, and the follower replays
// the statement that changed the schema between the changesets.
func TestSegmentCut(t *testing.T) {
	leader, follower := conn(t, open(t, "leader.db")), conn(t, open(t, "follower.db"))
	type segment struct {
		ddl string
		cs  []byte
	}
	var segs []segment
	exec(t, leader, "BEGIN IMMEDIATE")
	for _, step := range []struct{ ddl, rows string }{
		{"CREATE TABLE a(id INTEGER PRIMARY KEY, v TEXT)", "INSERT INTO a VALUES (1, 'a'), (2, 'b'); UPDATE a SET v = 'x' WHERE id = 1"},
		{"ALTER TABLE a ADD COLUMN w", "INSERT INTO a VALUES (3, 'c', 'w3'); UPDATE a SET w = 'w1' WHERE id = 1; DELETE FROM a WHERE id = 2"},
		{"CREATE TABLE n(v)", "INSERT INTO n VALUES ('no key'); UPDATE a SET v = 'y' WHERE id = 3"},
	} {
		exec(t, leader, step.ddl)
		var s *raw.Session
		withRaw(t, leader, func(r *raw.Conn) (err error) {
			if s, err = r.NewSession("main", true); err != nil {
				return err
			}
			return s.Attach("")
		})
		exec(t, leader, step.rows)
		var cs []byte
		withRaw(t, leader, func(*raw.Conn) (err error) { cs, err = s.Changeset(); s.Delete(); return err })
		segs = append(segs, segment{step.ddl, cs})
	}
	exec(t, leader, "COMMIT")

	exec(t, follower, "BEGIN IMMEDIATE")
	for _, s := range segs {
		exec(t, follower, s.ddl)
		withRaw(t, follower, func(r *raw.Conn) error { return r.ApplyChangeset(s.cs, raw.ApplyNoSavepoint) })
	}
	exec(t, follower, "COMMIT")

	const dump = `SELECT (SELECT group_concat(sql, ';') FROM (SELECT sql FROM sqlite_schema ORDER BY name)) || '|' ||
		(SELECT group_concat(id || ':' || v || ':' || ifnull(w, '-'), ',') FROM (SELECT * FROM a ORDER BY id)) || '|' ||
		(SELECT group_concat(v) FROM n)`
	var want, got string
	if err := leader.QueryRowContext(ctx, dump).Scan(&want); err != nil {
		t.Fatal(err)
	}
	if err := follower.QueryRowContext(ctx, dump).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("the follower has\n%s\nthe leader\n%s", got, want)
	}
}

// Two sessions on one connection split the tables between them with table
// filters: their changesets together hold what one unfiltered session holds.
func TestSessionTableFilter(t *testing.T) {
	leader := conn(t, open(t, "leader.db"))
	split, whole := conn(t, open(t, "split.db")), conn(t, open(t, "whole.db"))
	for _, c := range []*sql.Conn{leader, split, whole} {
		exec(t, c, "CREATE TABLE a(id INTEGER PRIMARY KEY, v); CREATE TABLE tmp_b(id INTEGER PRIMARY KEY, v)")
	}
	temp := func(name string) bool { return strings.HasPrefix(name, "tmp_") }
	var kept, temps, all *raw.Session
	withRaw(t, leader, func(r *raw.Conn) (err error) {
		for _, s := range []**raw.Session{&kept, &temps, &all} {
			if *s, err = r.NewSession("main", false); err != nil {
				return err
			}
			if err = (*s).Attach(""); err != nil {
				return err
			}
		}
		kept.SetTableFilter(func(n string) bool { return !temp(n) })
		temps.SetTableFilter(temp)
		return nil
	})
	exec(t, leader, `BEGIN IMMEDIATE; INSERT INTO a VALUES (1, 'a'), (2, 'b'); INSERT INTO tmp_b VALUES (1, 'x');
		UPDATE a SET v = 'c' WHERE id = 2; INSERT INTO tmp_b VALUES (2, 'y'); DELETE FROM tmp_b WHERE id = 1`)
	cs := map[*raw.Session][]byte{}
	withRaw(t, leader, func(*raw.Conn) (err error) {
		for _, s := range []*raw.Session{kept, temps, all} {
			if cs[s], err = s.Changeset(); err != nil {
				return err
			}
			s.Delete()
		}
		return nil
	})
	exec(t, leader, "COMMIT")

	count := func(c *sql.Conn, q string) (n int) {
		t.Helper()
		if err := c.QueryRowContext(ctx, q).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	withRaw(t, split, func(r *raw.Conn) error { return r.ApplyChangeset(cs[kept], 0) })
	if n := count(split, "SELECT count(*) FROM tmp_b"); n != 0 {
		t.Fatalf("the changeset of the other tables put %d rows in tmp_b", n)
	}
	withRaw(t, split, func(r *raw.Conn) error { return r.ApplyChangeset(cs[temps], 0) })
	withRaw(t, whole, func(r *raw.Conn) error { return r.ApplyChangeset(cs[all], 0) })
	const dump = "SELECT (SELECT group_concat(id || v) FROM a) || '|' || (SELECT group_concat(id || v) FROM tmp_b)"
	var got, want string
	if err := split.QueryRowContext(ctx, dump).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if err := whole.QueryRowContext(ctx, dump).Scan(&want); err != nil {
		t.Fatal(err)
	}
	if got != want || want != "1a,2c|2y" {
		t.Fatalf("the two changesets give %q, the unfiltered one %q, want 1a,2c|2y", got, want)
	}
}

// The authorizer sees each run of a query, as the connection keeps no
// query prepared, and can deny a function.
func TestAuthorizerEachRun(t *testing.T) {
	c := conn(t, open(t, "a.db"))
	exec(t, c, "CREATE TABLE t(v)")
	reads := 0
	withRaw(t, c, func(r *raw.Conn) error {
		r.SetAuthorizer(func(act raw.Action) int {
			switch {
			case act.Op == 31 && act.B == "random": // SQLITE_FUNCTION
				return raw.AuthDeny
			case act.Op == 20 && act.A == "t": // SQLITE_READ
				reads++
			}
			return raw.AuthOK
		})
		return nil
	})
	for range 3 {
		var n int
		if err := c.QueryRowContext(ctx, "SELECT count(v) FROM t").Scan(&n); err != nil {
			t.Fatal(err)
		}
	}
	if reads != 3 {
		t.Errorf("the authorizer saw %d runs of the query, want 3", reads)
	}
	if _, err := c.ExecContext(ctx, "INSERT INTO t VALUES (random())"); err == nil || !strings.Contains(err.Error(), "not authorized") {
		t.Errorf("random() with the authorizer: %v, want not authorized", err)
	}
	withRaw(t, c, func(r *raw.Conn) error { r.SetAuthorizer(nil); return nil })
	exec(t, c, "INSERT INTO t VALUES (random())")
}

// A function in a column default reaches the authorizer as Default, as
// SQLite compiles a statement that stores or may use the default. A
// function the statement calls does not, also with the same name.
func TestAuthorizerDefaultFunction(t *testing.T) {
	c := conn(t, open(t, "a.db"))
	var got []string
	withRaw(t, c, func(r *raw.Conn) error {
		r.SetAuthorizer(func(act raw.Action) int {
			if act.Op == 31 { // SQLITE_FUNCTION
				s := act.B
				if act.Default {
					s += " default"
				}
				got = append(got, s)
			}
			return raw.AuthOK
		})
		return nil
	})
	for _, tc := range []struct{ q, want string }{
		{"CREATE TABLE t(id INTEGER PRIMARY KEY, a DEFAULT CURRENT_TIMESTAMP, b DEFAULT (abs(random())), c CHECK (c IS NULL OR abs(c) > 0))",
			"CURRENT_TIMESTAMP default,abs default,random default,abs"},
		{"ALTER TABLE t ADD COLUMN d DEFAULT (random())", "random default,printf,substr,length,printf"},
		{"INSERT INTO t(id) VALUES (abs(-1))", "abs,CURRENT_TIMESTAMP default,abs default,random default,random default"},
		{"UPDATE t SET c = random()", "random,CURRENT_TIMESTAMP default,abs default,random default,random default"},
		{"CREATE TABLE u AS SELECT random() AS r, datetime('now') AS ts", "random,datetime"},
	} {
		got = nil
		exec(t, c, tc.q)
		if s := strings.Join(got, ","); s != tc.want {
			t.Errorf("%s: functions %s, want %s", tc.q, s, tc.want)
		}
	}
}

// DBConfigBool turns triggers off and on.
func TestDBConfigBool(t *testing.T) {
	c := conn(t, open(t, "c.db"))
	exec(t, c, "CREATE TABLE t(v); CREATE TABLE log(v); CREATE TRIGGER tr AFTER INSERT ON t BEGIN INSERT INTO log VALUES (new.v); END")
	withRaw(t, c, func(r *raw.Conn) error { return r.DBConfigBool(raw.DBConfigEnableTrigger, false) })
	exec(t, c, "INSERT INTO t VALUES (1)")
	withRaw(t, c, func(r *raw.Conn) error { return r.DBConfigBool(raw.DBConfigEnableTrigger, true) })
	exec(t, c, "INSERT INTO t VALUES (2)")
	var got string
	if err := c.QueryRowContext(ctx, "SELECT group_concat(v) FROM log").Scan(&got); err != nil || got != "2" {
		t.Fatalf("log has %q %v, want only the insert with triggers on", got, err)
	}
}

// While a raw connection holds BEGIN IMMEDIATE, a write of another
// connection waits for it, and goes in after it commits.
func TestOtherWriterWaits(t *testing.T) {
	db := open(t, "w.db")
	c := conn(t, db)
	exec(t, c, "CREATE TABLE t(v)")
	withRaw(t, c, func(*raw.Conn) error { return nil })
	exec(t, c, "BEGIN IMMEDIATE; INSERT INTO t VALUES ('raw')")
	done := make(chan error, 1)
	go func() {
		_, err := db.ExecContext(ctx, "INSERT INTO t VALUES ('other')")
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("the other write ended (%v) while the raw connection held the write lock", err)
	case <-time.After(200 * time.Millisecond):
	}
	exec(t, c, "COMMIT")
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	var got string
	if err := c.QueryRowContext(ctx, "SELECT group_concat(v) FROM t").Scan(&got); err != nil || got != "raw,other" {
		t.Fatalf("t has %q %v", got, err)
	}
}

// The state a program reads under its transactions: autocommit, deferred
// foreign keys, the rollbacks SQLite counts, and a limit of the connection.
func TestConnState(t *testing.T) {
	c := conn(t, open(t, "s.db"))
	exec(t, c, "PRAGMA foreign_keys=ON; CREATE TABLE p(id INTEGER PRIMARY KEY); CREATE TABLE ch(p REFERENCES p DEFERRABLE INITIALLY DEFERRED)")
	var before uint32
	withRaw(t, c, func(r *raw.Conn) error {
		if !r.AutoCommit() || r.DeferredFKs() {
			t.Error("a new connection: not autocommit, or deferred keys pending")
		}
		if was := r.Limit(raw.LimitLength, 1000); was < 1<<20 {
			t.Errorf("the length limit was %d", was)
		}
		if got := r.Limit(raw.LimitLength, -1); got != 1000 {
			t.Errorf("the length limit is %d, want 1000", got)
		}
		r.Limit(raw.LimitLength, 1<<30)
		before = r.Rollbacks()
		return nil
	})
	exec(t, c, "BEGIN IMMEDIATE; INSERT INTO ch VALUES (7)")
	withRaw(t, c, func(r *raw.Conn) error {
		if r.AutoCommit() || !r.DeferredFKs() {
			t.Errorf("in a transaction with a deferred key broken: autocommit %v, deferred %v", r.AutoCommit(), r.DeferredFKs())
		}
		return nil
	})
	exec(t, c, "ROLLBACK")
	withRaw(t, c, func(r *raw.Conn) error {
		if !r.AutoCommit() || r.DeferredFKs() || r.Rollbacks() != before+1 {
			t.Errorf("after ROLLBACK: autocommit %v, deferred %v, rollbacks %d, want %d", r.AutoCommit(), r.DeferredFKs(), r.Rollbacks(), before+1)
		}
		return nil
	})
}

// The hook sees the rows of the statements the connection runs, and
// Interrupt from the hook stops the statement.
func TestPreUpdateHook(t *testing.T) {
	c := conn(t, open(t, "h.db"))
	exec(t, c, "CREATE TABLE t(v)")
	var seen []string
	withRaw(t, c, func(r *raw.Conn) error {
		r.SetPreUpdateHook(func(p raw.PreUpdate) {
			seen = append(seen, fmt.Sprintf("%d %s.%s %d>%d", p.Op, p.DB, p.Table, p.OldRowID, p.NewRowID))
		})
		return nil
	})
	exec(t, c, "INSERT INTO t VALUES (1); DELETE FROM t")
	if got := strings.Join(seen, ","); got != "18 main.t 1>1,9 main.t 1>1" {
		t.Fatalf("the hook saw %s", got)
	}
	withRaw(t, c, func(r *raw.Conn) error {
		r.SetPreUpdateHook(func(raw.PreUpdate) { r.Interrupt() })
		return nil
	})
	_, err := c.ExecContext(ctx, "INSERT INTO t VALUES (2), (3)")
	var e *sqlite.Error
	if !errors.As(err, &e) || e.Code() != sqlite.INTERRUPT {
		t.Fatalf("an INSERT interrupted by the hook gave %v", err)
	}
	withRaw(t, c, func(r *raw.Conn) error { r.SetPreUpdateHook(nil); return nil })
}

// SQLite's heap limits do nothing unless memory is counted, which
// EnableMemStatus asks for before the process opens its first connection. It
// is tried in a process of its own, as one that has opened a connection can
// no longer ask.
func TestEnableMemStatus(t *testing.T) {
	if os.Getenv("RAW_MEMSTATUS_CHILD") == "1" {
		if err := raw.EnableMemStatus(); err != nil {
			t.Fatal(err)
		}
		c := conn(t, open(t, "m.db"))
		exec(t, c, "PRAGMA hard_heap_limit=4194304")
		_, err := c.ExecContext(ctx, "WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i < 200000) SELECT count(*) FROM (SELECT group_concat(hex(zeroblob(100))) FROM n)")
		var e *sqlite.Error
		if !errors.As(err, &e) || e.Code() != sqlite.NOMEM {
			t.Fatalf("a query that needs more than the hard heap limit gave %v, want SQLITE_NOMEM", err)
		}
		return
	}
	// A process that has a connection already cannot ask.
	conn(t, open(t, "p.db"))
	if err := raw.EnableMemStatus(); err == nil {
		t.Fatal("EnableMemStatus after the first connection gave no error")
	}
	cmd := osexec.Command(os.Args[0], "-test.run=^TestEnableMemStatus$")
	cmd.Env = append(os.Environ(), "RAW_MEMSTATUS_CHILD=1")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("the child: %v\n%s", err, out)
	}
}

// A session that Reset records only what changes after it.
func TestSessionReset(t *testing.T) {
	leader, follower := conn(t, open(t, "leader.db")), conn(t, open(t, "follower.db"))
	for _, c := range []*sql.Conn{leader, follower} {
		exec(t, c, "CREATE TABLE a(id INTEGER PRIMARY KEY, v)")
	}
	var s *raw.Session
	withRaw(t, leader, func(r *raw.Conn) (err error) {
		if s, err = r.NewSession("main", false); err != nil {
			return err
		}
		return s.Attach("")
	})
	exec(t, leader, "INSERT INTO a VALUES (1, 'gone')")
	var cs []byte
	withRaw(t, leader, func(*raw.Conn) (err error) {
		s.Reset()
		return nil
	})
	exec(t, leader, "INSERT INTO a VALUES (2, 'kept'); UPDATE a SET v = 'changed' WHERE id = 1")
	withRaw(t, leader, func(r *raw.Conn) (err error) {
		cs, err = s.Changeset()
		s.Delete()
		return err
	})
	exec(t, follower, "INSERT INTO a VALUES (1, 'gone')")
	withRaw(t, follower, func(r *raw.Conn) error { return r.ApplyChangeset(cs, 0) })
	var got string
	if err := follower.QueryRowContext(ctx, "SELECT group_concat(id || v) FROM a").Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != "1changed,2kept" {
		t.Fatalf("after the changeset since Reset the follower has %q, want 1changed,2kept", got)
	}
}

// Restore puts another file's database in place of a live one: a reader
// inside a transaction keeps its snapshot, and its next transaction sees the
// copy, schema included.
func TestRestore(t *testing.T) {
	src := open(t, "src.db")
	sc := conn(t, src)
	for _, q := range []string{"CREATE TABLE t(v)", "INSERT INTO t VALUES (1), (2), (3)", "CREATE TABLE u(w)"} {
		exec(t, sc, q)
	}
	var srcPath string
	if err := sc.QueryRowContext(ctx, "SELECT file FROM pragma_database_list WHERE name = 'main'").Scan(&srcPath); err != nil {
		t.Fatal(err)
	}

	db := open(t, "live.db")
	w, r := conn(t, db), conn(t, db)
	exec(t, w, "CREATE TABLE t(v)")
	exec(t, w, "INSERT INTO t VALUES (1)")
	count := func(c *sql.Conn) int {
		t.Helper()
		var n int
		if err := c.QueryRowContext(ctx, "SELECT count(*) FROM t").Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	exec(t, r, "BEGIN")
	if n := count(r); n != 1 {
		t.Fatalf("the reader sees %d rows before, want 1", n)
	}
	withRaw(t, w, func(c *raw.Conn) error { return c.Restore(srcPath) })
	if n := count(r); n != 1 {
		t.Fatalf("the reader's open transaction sees %d rows, want its snapshot's 1", n)
	}
	exec(t, r, "COMMIT")
	if n, m := count(r), count(w); n != 3 || m != 3 {
		t.Fatalf("after the restore the reader sees %d rows and the writer %d, want 3", n, m)
	}
	exec(t, r, "SELECT count(*) FROM u")
}

// A session keeps the columns of a table, and the statement that reads its
// rows, from one changeset to the next. After a schema change, also one that
// was rolled back or that another connection made, it reads them again.
func TestSessionKeepsTableSetup(t *testing.T) {
	db := open(t, "leader.db")
	leader, other, follower := conn(t, db), conn(t, db), conn(t, open(t, "follower.db"))
	for _, c := range []*sql.Conn{leader, follower} {
		exec(t, c, "CREATE TABLE a(id INTEGER PRIMARY KEY, v); CREATE TABLE r(v)")
	}
	var s *raw.Session
	withRaw(t, leader, func(r *raw.Conn) (err error) {
		if s, err = r.NewSession("main", true); err != nil {
			return err
		}
		return s.Attach("")
	})
	t.Cleanup(func() { withRaw(t, leader, func(*raw.Conn) error { s.Delete(); return nil }) })
	// changeset replays the changeset since the last one on the follower, and
	// gives the number of pragmas and column reads SQLite compiled for it.
	changeset := func() (compiled int) {
		t.Helper()
		var cs []byte
		withRaw(t, leader, func(r *raw.Conn) (err error) {
			r.SetAuthorizer(func(act raw.Action) int {
				if act.Op == 19 || act.Op == 20 { // SQLITE_PRAGMA, SQLITE_READ
					compiled++
				}
				return raw.AuthOK
			})
			cs, err = s.Changeset()
			r.SetAuthorizer(nil)
			s.Reset()
			return err
		})
		withRaw(t, follower, func(r *raw.Conn) error { return r.ApplyChangeset(cs, 0) })
		return compiled
	}
	commit := func(q string) (compiled int) {
		t.Helper()
		exec(t, leader, "BEGIN IMMEDIATE; "+q)
		compiled = changeset()
		exec(t, leader, "COMMIT")
		return compiled
	}
	// same checks that both have the rows the query gives, and what they are.
	same := func(q, want string) {
		t.Helper()
		for _, c := range []*sql.Conn{leader, follower} {
			var got string
			if err := c.QueryRowContext(ctx, q).Scan(&got); err != nil {
				t.Fatalf("%s: %v", q, err)
			}
			if got != want {
				t.Fatalf("%s: got %s, want %s", q, got, want)
			}
		}
	}

	if n := commit("INSERT INTO a VALUES (1, 'x'), (2, 'y'); INSERT INTO r VALUES ('x')"); n == 0 {
		t.Fatal("the first changeset compiled nothing: the test does not count")
	}
	if n := commit("UPDATE a SET v = 'z' WHERE id = 1; DELETE FROM a WHERE id = 2; UPDATE r SET v = 'y'"); n != 0 {
		t.Errorf("the second changeset compiled %d pragmas and reads, want 0", n)
	}
	same("SELECT group_concat(id || v) || (SELECT v FROM r) FROM a", "1zy")

	// The connection's own ALTER, in the transaction of the change.
	exec(t, follower, "ALTER TABLE a ADD COLUMN w DEFAULT 'd'")
	commit("UPDATE a SET v = 'q'; ALTER TABLE a ADD COLUMN w DEFAULT 'd'; INSERT INTO a VALUES (3, 'n', 'w')")
	same("SELECT group_concat(id || v || w) FROM a", "1qd,3nw")

	// An ALTER rolled back, and then another one, which gives the schema the
	// same version.
	exec(t, leader, "BEGIN IMMEDIATE; ALTER TABLE a RENAME COLUMN w TO gone; UPDATE a SET gone = 'no'")
	withRaw(t, leader, func(*raw.Conn) error { _, err := s.Changeset(); s.Reset(); return err })
	exec(t, leader, "ROLLBACK")
	commit("UPDATE a SET w = 'after' WHERE id = 1")
	commit("ALTER TABLE a RENAME COLUMN w TO x; UPDATE a SET x = 'renamed' WHERE id = 3")
	exec(t, follower, "ALTER TABLE a RENAME COLUMN w TO x")
	same("SELECT group_concat(id || v || x) FROM a", "1qafter,3nrenamed")

	// The same, undone with ROLLBACK TO.
	commit("SAVEPOINT p; ALTER TABLE a RENAME COLUMN x TO gone; ROLLBACK TO p; RELEASE p; UPDATE a SET x = 'sp' WHERE id = 1")
	same("SELECT group_concat(id || v || x) FROM a", "1qsp,3nrenamed")

	// Another connection's schema change.
	exec(t, other, "ALTER TABLE a ADD COLUMN y DEFAULT 5")
	exec(t, follower, "ALTER TABLE a ADD COLUMN y DEFAULT 5")
	commit("UPDATE a SET y = 6 WHERE id = 3")
	same("SELECT group_concat(id || v || x || y) FROM a", "1qsp5,3nrenamed6")

	// With no transaction open the session reads the schema each time.
	exec(t, leader, "INSERT INTO a VALUES (4, 'auto', 'c', 7)")
	exec(t, other, "ALTER TABLE a ADD COLUMN z DEFAULT 'z'")
	exec(t, follower, "ALTER TABLE a ADD COLUMN z DEFAULT 'z'")
	changeset()
	same("SELECT group_concat(id || v || x || y || z) FROM a", "1qsp5z,3nrenamed6z,4autoc7z")

	// A kept statement holds nothing that stops a DROP, a VACUUM or a
	// checkpoint.
	exec(t, leader, "DROP TABLE r; VACUUM; PRAGMA wal_checkpoint(TRUNCATE)")
	commit("DELETE FROM a WHERE id = 4")
	same("SELECT group_concat(id || v || x || y || z) FROM a", "1qsp5z,3nrenamed6z")
}
