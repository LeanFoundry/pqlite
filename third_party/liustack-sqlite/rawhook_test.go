// Copyright (c) 2026 The liustack/sqlite Authors.
// SPDX-License-Identifier: MIT
// Use of this source code is governed by the MIT license in LICENSE at the
// root of this repository.

//go:build ((linux || darwin) && (amd64 || arm64)) || (windows && (amd64 || arm64))

package sqlite

import "testing"

// rawConn takes the connection out of group commit and empties its caches.
func TestRawConnIsPrivate(t *testing.T) {
	c := memConn(t)
	mustExec(t, c, "CREATE TABLE t(v)")
	queryOne(t, c, "SELECT count(*) FROM t")
	mustExec(t, c, "INSERT INTO t VALUES (1)")
	if c.private() || len(c.queries) == 0 || len(c.writes) == 0 {
		t.Fatalf("before: private %v, %d queries and %d writes kept; the test sets up nothing", c.private(), len(c.queries), len(c.writes))
	}
	if _, err := rawConn(c); err != nil {
		t.Fatal(err)
	}
	if !c.private() || len(c.queries) != 0 || len(c.writes) != 0 {
		t.Fatalf("after: private %v, %d queries and %d writes kept", c.private(), len(c.queries), len(c.writes))
	}
	queryOne(t, c, "SELECT count(*) FROM t")
	if len(c.queries) != 0 {
		t.Fatal("a raw connection kept a query")
	}
	if _, err := rawConn(struct{}{}); err == nil {
		t.Fatal("rawConn took something not a connection of the driver")
	}
}
