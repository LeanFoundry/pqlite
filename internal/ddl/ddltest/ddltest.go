// Package ddltest holds the checks that DDL tests run after each statement.
package ddltest

import (
	"context"
	"database/sql/driver"
	"fmt"
	"io"
	"regexp"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/pgfunc"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
	"github.com/LeanFoundry/pqlite/internal/sqlitex"
)

// indexName finds the name of the index that a CREATE INDEX statement makes.
var indexName = regexp.MustCompile(`^CREATE (?:UNIQUE )?INDEX (\S+) ON `)

// PhysDDL is ddl.PhysDDL, passed in because package ddl's own tests import this package.
type PhysDDL func(ctx context.Context, cat *catalog.Snapshot, relid uint32) (string, error)

// PhysIndexDDL is ddl.PhysIndexDDL: the SQL of the SQLite indexes of the index relation relid, none for
// an index that has no SQLite index.
type PhysIndexDDL func(ctx context.Context, cat *catalog.Snapshot, relid uint32) ([]string, error)

// rows returns every row of a query, columns as strings.
func rows(t testing.TB, conn *sqlitex.Conn, sql string) [][]string {
	t.Helper()
	r, err := conn.Query(context.Background(), sql)
	if err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	defer r.Close()
	var out [][]string
	dest := make([]driver.Value, len(r.Columns()))
	for {
		if err := r.Next(dest); err == io.EOF {
			return out
		} else if err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
		row := make([]string, len(dest))
		for i, v := range dest {
			row[i] = fmt.Sprint(v)
		}
		out = append(out, row)
	}
}

// CheckPhys fails t unless the SQLite schema of conn is what the catalog says: every user table or sequence
// of pg_class has a SQLite table t<oid> whose SQL is phys's, no other table t<digits> exists, every
// index of pg_class has the SQLite indexes i<oid>, i<oid>n and i<oid>f that physIndex says, no other index i<digits>
// exists, and PRAGMA integrity_check and PRAGMA foreign_key_check are clean. cat is a snapshot that sees the writes of conn; integrity_check
// evaluates CHECK constraints, so Conn.Data holds a function context while it runs (R31).
func CheckPhys(t testing.TB, conn *sqlitex.Conn, cat *catalog.Snapshot, phys PhysDDL, physIndex PhysIndexDDL) {
	t.Helper()
	ctx := context.Background()
	want := map[string]string{}
	for _, r := range rows(t, conn, `SELECT oid FROM pg_class WHERE relkind IN ('r', 'S', 'p') AND NOT relispartition AND oid >= 12000 ORDER BY oid`) {
		var oid uint32
		fmt.Sscan(r[0], &oid)
		sql, err := phys(ctx, cat, oid)
		if err != nil {
			t.Errorf("PhysDDL(%d): %v", oid, err)
			continue
		}
		want["t"+r[0]] = sql
	}
	got := map[string]string{}
	for _, r := range rows(t, conn, `SELECT name, sql FROM sqlite_schema WHERE type = 'table' AND name GLOB 't[0-9]*'`) {
		got[r[0]] = r[1]
	}
	for name, sql := range want {
		if got[name] != sql {
			t.Errorf("sqlite_schema of %s:\n got  %s\n want %s", name, got[name], sql)
		}
	}
	for name := range got {
		if _, ok := want[name]; !ok {
			t.Errorf("SQLite table %s has no pg_class row", name)
		}
	}
	// The SQLite indexes: i<oid> for the index, i<oid>n and i<oid>f if it has those; each statement names its index.
	wantIdx := map[string]string{}
	for _, r := range rows(t, conn, `SELECT oid FROM pg_class WHERE relkind IN ('i', 'I') AND oid >= 12000 ORDER BY oid`) {
		var oid uint32
		fmt.Sscan(r[0], &oid)
		sqls, err := physIndex(ctx, cat, oid)
		if err != nil {
			t.Errorf("PhysIndexDDL(%d): %v", oid, err)
			continue
		}
		for _, sql := range sqls {
			m := indexName.FindStringSubmatch(sql)
			if m == nil {
				t.Errorf("PhysIndexDDL(%d): no index name in %q", oid, sql)
				continue
			}
			wantIdx[m[1]] = sql
		}
	}
	gotIdx := map[string]string{}
	for _, r := range rows(t, conn, `SELECT name, sql FROM sqlite_schema WHERE type = 'index' AND tbl_name GLOB 't[0-9]*' AND name GLOB 'i[0-9]*'`) {
		gotIdx[r[0]] = r[1]
	}
	for name, sql := range wantIdx {
		if gotIdx[name] != sql {
			t.Errorf("sqlite_schema of %s:\n got  %s\n want %s", name, gotIdx[name], sql)
		}
	}
	for name := range gotIdx {
		if _, ok := wantIdx[name]; !ok {
			t.Errorf("SQLite index %s has no pg_class row", name)
		}
	}
	saved := conn.Data
	conn.Data = &pgfunc.Ctx{Env: pgtypes.DefaultEnv()}
	defer func() { conn.Data = saved }()
	if ic := rows(t, conn, `PRAGMA integrity_check`); len(ic) != 1 || ic[0][0] != "ok" {
		t.Errorf("PRAGMA integrity_check = %v, want ok", ic)
	}
	if fk := rows(t, conn, `PRAGMA foreign_key_check`); len(fk) != 0 {
		t.Errorf("PRAGMA foreign_key_check = %v, want no rows", fk)
	}
}
