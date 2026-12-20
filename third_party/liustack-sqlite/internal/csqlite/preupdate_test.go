// Copyright (c) 2026 The liustack/sqlite Authors.
// SPDX-License-Identifier: MIT
// Use of this source code is governed by the MIT license in LICENSE at the
// root of this repository.

package csqlite

import (
	"fmt"
	"strings"
	"testing"
)

// The hook sees each row an INSERT, an UPDATE and a DELETE changes, before it
// changes, with the rowids it has and gets. A DELETE with no WHERE
// deletes row by row while a hook is set. With the hook removed, it sees
// nothing.
func TestSetPreUpdateHook(t *testing.T) {
	c := open(t, ":memory:")
	mustExec(t, c, "CREATE TABLE t(v); CREATE TEMP TABLE u(v)")
	var seen []string
	c.SetPreUpdateHook(func(p PreUpdate) {
		seen = append(seen, fmt.Sprintf("%d %s.%s %d>%d", p.Op, p.DB, p.Table, p.OldRowID, p.NewRowID))
	})
	mustExec(t, c, "INSERT INTO t VALUES (10), (20); UPDATE t SET v=v+1 WHERE rowid=2; INSERT INTO u VALUES (1)")
	mustExec(t, c, "DELETE FROM t")
	want := "18 main.t 1>1,18 main.t 2>2,23 main.t 2>2,18 temp.u 1>1,9 main.t 1>1,9 main.t 2>2"
	if got := strings.Join(seen, ","); got != want {
		t.Fatalf("the hook saw\n%s\nwant\n%s", got, want)
	}
	c.SetPreUpdateHook(nil)
	seen = nil
	mustExec(t, c, "INSERT INTO t VALUES (1)")
	if len(seen) != 0 {
		t.Fatalf("the hook saw %q after it was removed", seen)
	}
	// Setting it again replaces the old one.
	n := 0
	c.SetPreUpdateHook(func(PreUpdate) { n += 100 })
	c.SetPreUpdateHook(func(PreUpdate) { n++ })
	mustExec(t, c, "DELETE FROM t")
	if n != 1 {
		t.Fatalf("the hooks counted %d, want the second alone: 1", n)
	}
}

// A hook that calls Interrupt stops its statement with SQLITE_INTERRUPT, and
// the rows it changed are not kept.
// A session and the Go hook both see every row, whichever was set first, and
// each keeps working when the other goes.
func TestPreUpdateHookWithSession(t *testing.T) {
	c := open(t, ":memory:")
	mustExec(t, c, "CREATE TABLE t(k INTEGER PRIMARY KEY, v)")
	n := 0
	hook := func(PreUpdate) { n++ }
	session := func() *Session {
		s, err := c.NewSession("main", false)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.Attach(""); err != nil {
			t.Fatal(err)
		}
		return s
	}
	check := func(step string, s *Session, sql string, hookRows, sessionRows int) {
		t.Helper()
		n = 0
		mustExec(t, c, sql)
		if n != hookRows {
			t.Fatalf("%s: the hook saw %d rows, want %d", step, n, hookRows)
		}
		if s == nil {
			return
		}
		cs, err := s.Changeset()
		if err != nil {
			t.Fatal(err)
		}
		got, err := c.CountChanges(cs)
		if err != nil {
			t.Fatal(err)
		}
		if got != sessionRows {
			t.Fatalf("%s: the changeset holds %d rows, want %d", step, got, sessionRows)
		}
	}

	c.SetPreUpdateHook(hook)
	s1 := session()
	check("hook, then session", s1, "INSERT INTO t VALUES (1, 'a'), (2, 'b')", 2, 2)
	s2 := session()
	check("a second session", s2, "INSERT INTO t VALUES (3, 'c')", 1, 1)
	s1.Delete()
	check("first session deleted", s2, "INSERT INTO t VALUES (4, 'd')", 1, 2)
	c.SetPreUpdateHook(nil)
	check("hook removed", s2, "INSERT INTO t VALUES (5, 'e')", 0, 3)
	c.SetPreUpdateHook(hook)
	check("hook set after the session", s2, "INSERT INTO t VALUES (6, 'f')", 1, 4)
	s2.Delete()
	check("every session deleted", nil, "INSERT INTO t VALUES (7, 'g')", 1, 0)
}

func TestPreUpdateHookInterrupt(t *testing.T) {
	c := open(t, ":memory:")
	mustExec(t, c, "CREATE TABLE t(v)")
	c.SetPreUpdateHook(func(PreUpdate) { c.Interrupt() })
	err := c.Exec("INSERT INTO t VALUES (1), (2), (3)")
	if e, ok := err.(*Error); !ok || e.Code() != 9 {
		t.Fatalf("an interrupted INSERT gave %v, want SQLITE_INTERRUPT", err)
	}
	c.SetPreUpdateHook(nil)
	if got := queryText(t, c, "SELECT count(*) FROM t"); got != "0" {
		t.Fatalf("the interrupted INSERT left %s rows", got)
	}
}

// A hook that panics marks the connection broken, and the panic does not
// unwind through SQLite.
func TestPreUpdateHookPanic(t *testing.T) {
	c, err := Open(":memory:", OpenReadWrite|OpenCreate, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() }) // a broken connection says so
	mustExec(t, c, "CREATE TABLE t(v)")
	c.SetPreUpdateHook(func(PreUpdate) { panic("hook") })
	c.Exec("INSERT INTO t VALUES (1)")
	if !c.Broken() {
		t.Fatal("the connection is not broken after a panic in the hook")
	}
}

func TestLimit(t *testing.T) {
	const limitLength = 0 // SQLITE_LIMIT_LENGTH
	c := open(t, ":memory:")
	was := c.Limit(limitLength, -1)
	if was < 1<<20 {
		t.Fatalf("the default limit is %d", was)
	}
	if got := c.Limit(limitLength, 100); got != was {
		t.Fatalf("Limit returned %d, want the old limit %d", got, was)
	}
	if got := c.Limit(limitLength, -1); got != 100 {
		t.Fatalf("the limit is %d, want 100", got)
	}
	err := c.Exec("SELECT zeroblob(101)")
	if e, ok := err.(*Error); !ok || e.Code() != 18 { // SQLITE_TOOBIG
		t.Fatalf("zeroblob over the limit gave %v, want SQLITE_TOOBIG", err)
	}
}
