// Copyright (c) 2026 The liustack/sqlite Authors.
// SPDX-License-Identifier: MIT
// Use of this source code is governed by the MIT license in LICENSE at the
// root of this repository.

//go:build ((linux || darwin) && (amd64 || arm64)) || (windows && (amd64 || arm64))

package raw_test

import (
	"database/sql/driver"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/third_party/liustack-sqlite"
	"github.com/LeanFoundry/pqlite/third_party/liustack-sqlite/raw"
)

// A connection without the write lock of the driver writes its own temporary
// table while another connection is in a write transaction, and leaves the
// automatic checkpoints to SQLite.
func TestNoWriteLock(t *testing.T) {
	file := filepath.ToSlash(filepath.Join(t.TempDir(), "n.db"))
	var dcs []driver.Conn
	for i := 0; i < 2; i++ {
		cn, err := sqlite.NewConnector("file:" + file)
		if err != nil {
			t.Fatal(err)
		}
		dc, err := cn.Connect(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { dc.Close() })
		dcs = append(dcs, dc)
	}
	run := func(i int, q string) error {
		_, err := dcs[i].(driver.ExecerContext).ExecContext(ctx, q, nil)
		return err
	}
	for i := range dcs {
		if err := raw.NoWriteLock(dcs[i]); err != nil {
			t.Fatal(err)
		}
		if err := run(i, "PRAGMA busy_timeout=0"); err != nil {
			t.Fatal(err)
		}
	}
	for _, q := range []string{"CREATE TABLE t(a)", "BEGIN IMMEDIATE", "INSERT INTO t VALUES (1)"} {
		if err := run(0, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	for _, q := range []string{"CREATE TEMP TABLE u(x)", "INSERT INTO u VALUES (1)", "SELECT * FROM u"} {
		if err := run(1, q); err != nil {
			t.Errorf("%s beside a write transaction: %v", q, err)
		}
	}
	if err := run(0, "COMMIT"); err != nil {
		t.Fatal(err)
	}
	// SQLite's own lock still keeps a second writer out.
	if err := run(0, "BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	if err := run(1, "INSERT INTO t VALUES (2)"); err == nil || !strings.Contains(err.Error(), "locked") {
		t.Errorf("a second writer: %v, want database is locked", err)
	}
	if err := run(0, "ROLLBACK"); err != nil {
		t.Fatal(err)
	}
	// wal_autocheckpoint is SQLite's: the WAL starts over after enough commits.
	if err := run(0, "PRAGMA wal_autocheckpoint=100"); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 1500; i++ {
		if err := run(0, "INSERT INTO t VALUES (zeroblob(1000))"); err != nil {
			t.Fatal(err)
		}
	}
	fi, err := os.Stat(file + "-wal")
	if err != nil {
		t.Fatal(err)
	}
	if fi.Size() > 1<<20 {
		t.Errorf("the WAL is %d bytes after 1500 commits with wal_autocheckpoint=100", fi.Size())
	}
}
