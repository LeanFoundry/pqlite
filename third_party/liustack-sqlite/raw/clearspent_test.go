// Copyright (c) 2026 The liustack/sqlite Authors.
// SPDX-License-Identifier: MIT
// Use of this source code is governed by the MIT license in LICENSE at the
// root of this repository.

//go:build ((linux || darwin) && (amd64 || arm64)) || (windows && (amd64 || arm64))

package raw_test

import (
	"database/sql/driver"
	"errors"
	"path/filepath"
	"testing"

	"github.com/LeanFoundry/pqlite/third_party/liustack-sqlite"
	"github.com/LeanFoundry/pqlite/third_party/liustack-sqlite/raw"
)

// After SQLITE_FULL the driver retires the connection, and ClearSpent lets
// the program go on with it.
func TestClearSpent(t *testing.T) {
	cn, err := sqlite.NewConnector("file:" + filepath.ToSlash(filepath.Join(t.TempDir(), "s.db")))
	if err != nil {
		t.Fatal(err)
	}
	dc, err := cn.Connect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer dc.Close()
	r, err := raw.FromDriverConn(dc)
	if err != nil {
		t.Fatal(err)
	}
	run := func(q string) error {
		_, err := dc.(driver.ExecerContext).ExecContext(ctx, q, nil)
		return err
	}
	for _, q := range []string{"CREATE TABLE t(a)", "PRAGMA max_page_count=3"} {
		if err := run(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	var se *sqlite.Error
	if err := run("INSERT INTO t SELECT zeroblob(1000) FROM (WITH RECURSIVE c(x) AS (SELECT 1 UNION ALL SELECT x+1 FROM c WHERE x<100) SELECT x FROM c)"); !errors.As(err, &se) || se.Code() != 13 {
		t.Fatalf("a full database: %v, want SQLITE_FULL", err)
	}
	if err := run("SELECT 1"); !errors.Is(err, driver.ErrBadConn) {
		t.Fatalf("after SQLITE_FULL: %v, want driver.ErrBadConn", err)
	}
	r.ClearSpent()
	if err := run("INSERT INTO t VALUES (1)"); err != nil {
		t.Fatalf("after ClearSpent: %v", err)
	}
}
