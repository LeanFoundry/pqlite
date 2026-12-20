// Copyright (c) 2026 The liustack/sqlite Authors.
// SPDX-License-Identifier: MIT
// Use of this source code is governed by the MIT license in LICENSE at the
// root of this repository.

package csqlite

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

// queryText runs a query that gives one row of one column.
func queryText(t *testing.T, c *Conn, sql string) string {
	t.Helper()
	s, _, err := c.Prepare(sql)
	if err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	defer s.Finalize()
	if ok, err := s.Step(); !ok || err != nil {
		t.Fatalf("%s: step %v %v", sql, ok, err)
	}
	v, err := s.ColumnText(0)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func mustExec(t *testing.T, c *Conn, sql string) {
	t.Helper()
	if err := c.Exec(sql); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

// record returns the changeset a session on c records while sql runs.
func record(t *testing.T, c *Conn, sql string) []byte {
	t.Helper()
	a := c.args()
	name := a.str("main")
	pp := a.word()
	if rc := int32(sqlite3session_create(a.top, c.db, name, pp)); rc != OK {
		t.Fatalf("sqlite3session_create: %d", rc)
	}
	s := *(*uintptr)(at(pp))
	defer sqlite3session_delete(c.sp, s)
	if rc := int32(sqlite3session_attach(c.sp, s, 0)); rc != OK {
		t.Fatalf("sqlite3session_attach: %d", rc)
	}
	mustExec(t, c, sql)
	a = c.args()
	pn, pc := a.word(), a.word()
	if rc := int32(sqlite3session_changeset(a.top, s, pn, pc)); rc != OK {
		t.Fatalf("sqlite3session_changeset: %d", rc)
	}
	p := *(*uintptr)(at(pc))
	defer sqlite3_free(c.sp, p)
	return slices.Clone(bytesAt(p, int(*(*int32)(at(pn)))))
}

// apply applies cs to c with go_changeset_apply, inside the transaction c
// has open.
func apply(c *Conn, cs []byte) int32 {
	const noSavepoint = 1 // SQLITE_CHANGESETAPPLY_NOSAVEPOINT
	a := c.args()
	p := a.bytes(cs)
	return int32(go_changeset_apply(a.top, c.db, uintptr(len(cs)), p, noSavepoint))
}

// The session extension records the rows a transaction changed, and
// go_changeset_apply replays them on another database and stops at the
// first conflict.
func TestSessionChangesetApply(t *testing.T) {
	leader, follower := open(t, ":memory:"), open(t, ":memory:")
	for _, c := range []*Conn{leader, follower} {
		mustExec(t, c, "CREATE TABLE t(id INTEGER PRIMARY KEY, v TEXT)")
	}
	cs := record(t, leader, "INSERT INTO t VALUES (1, 'a'), (2, 'b')")
	if len(cs) == 0 {
		t.Fatal("empty changeset")
	}
	mustExec(t, follower, "BEGIN")
	if rc := apply(follower, cs); rc != OK {
		t.Fatalf("apply: %d", rc)
	}
	mustExec(t, follower, "COMMIT")
	if got := queryText(t, follower, "SELECT group_concat(id || v, ',') FROM t"); got != "1a,2b" {
		t.Fatalf("follower has %q", got)
	}
	mustExec(t, follower, "BEGIN")
	if rc := apply(follower, cs); rc != 4 { // SQLITE_ABORT
		t.Fatalf("apply of rows already there: %d, want SQLITE_ABORT", rc)
	}
	mustExec(t, follower, "ROLLBACK")
}

// go_db_config_bool turns an on/off option of the connection on and off.
func TestDBConfigBool(t *testing.T) {
	const enableTrigger = 1003 // SQLITE_DBCONFIG_ENABLE_TRIGGER
	c := open(t, ":memory:")
	mustExec(t, c, "CREATE TABLE t(v); CREATE TABLE log(v); CREATE TRIGGER tr AFTER INSERT ON t BEGIN INSERT INTO log VALUES (new.v); END")
	if rc := int32(go_db_config_bool(c.sp, c.db, enableTrigger, 0)); rc != OK {
		t.Fatalf("off: %d", rc)
	}
	mustExec(t, c, "INSERT INTO t VALUES (1)")
	if rc := int32(go_db_config_bool(c.sp, c.db, enableTrigger, 1)); rc != OK {
		t.Fatalf("on: %d", rc)
	}
	mustExec(t, c, "INSERT INTO t VALUES (2)")
	if got := queryText(t, c, "SELECT group_concat(v) FROM log"); got != "2" {
		t.Fatalf("log has %q, want only the insert with triggers on", got)
	}
}

// A program's authorizer sees each action after goClassify, can deny one,
// and leaves goClassify's sorting of the statement as it was.
func TestSetAuthorizer(t *testing.T) {
	c := open(t, ":memory:")
	mustExec(t, c, "CREATE TABLE t(v)")
	var seen []string
	c.SetAuthorizer(func(act Action) int {
		seen = append(seen, strings.Join([]string{act.A, act.B, act.DB}, "/"))
		if act.Op == 31 && act.B == "random" { // SQLITE_FUNCTION
			return AuthDeny
		}
		return OK
	})
	s, _, err := c.Prepare("INSERT INTO t VALUES (1)")
	if err != nil {
		t.Fatal(err)
	}
	if !s.Mergeable() {
		t.Error("an INSERT into main is not mergeable with an authorizer set")
	}
	s.Finalize()
	if !slices.Contains(seen, "t//main") {
		t.Errorf("the authorizer saw %q, want the insert into t", seen)
	}
	if _, _, err := c.Prepare("SELECT random()"); err == nil || !strings.Contains(err.Error(), "not authorized") {
		t.Fatalf("random() with the authorizer: %v, want not authorized", err)
	}
	c.SetAuthorizer(nil)
	queryText(t, c, "SELECT random()")
}

// HasB tells a PRAGMA without a value from one with an empty value, which
// SQLite runs as a setting.
func TestAuthorizerPragmaValue(t *testing.T) {
	c := open(t, ":memory:")
	var got []string
	c.SetAuthorizer(func(act Action) int {
		if act.Op == 19 { // SQLITE_PRAGMA
			got = append(got, fmt.Sprintf("%s=%q/%v", act.A, act.B, act.HasB))
		}
		return OK
	})
	mustExec(t, c, "PRAGMA user_version")
	mustExec(t, c, "PRAGMA user_version=''")
	mustExec(t, c, "PRAGMA user_version=7")
	if want := []string{`user_version=""/false`, `user_version=""/true`, `user_version="7"/true`}; !slices.Equal(got, want) {
		t.Fatalf("the authorizer saw %q, want %q", got, want)
	}
}

// A panic in the authorizer denies the action and leaves the connection
// usable.
func TestSetAuthorizerPanic(t *testing.T) {
	c := open(t, ":memory:")
	c.SetAuthorizer(func(Action) int { panic("boom") })
	if _, _, err := c.Prepare("SELECT 1"); err == nil {
		t.Fatal("prepare passed an authorizer that panicked")
	}
	c.SetAuthorizer(nil)
	queryText(t, c, "SELECT 1")
}

// A double-quoted string that names no column reads as a string, as with
// SQLite's default SQLITE_DQS.
func TestDoubleQuotedString(t *testing.T) {
	c := open(t, ":memory:")
	if got := queryText(t, c, `SELECT "abc"`); got != "abc" {
		t.Fatalf(`SELECT "abc" gave %q`, got)
	}
}
