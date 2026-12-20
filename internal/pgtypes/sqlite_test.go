package pgtypes

import (
	"context"
	"database/sql/driver"
	"fmt"
	"io"
	"path/filepath"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/sqlitex"
)

// sqliteCompare stores a[i] and b[i] in a column declared as the type's matrix entry says (plan,
// section 6) and returns what SQLite answers to "a < b" and "a = b". A Key type is stored as the
// BLOB of Key, which is what the rewriter compares.
func sqliteCompare(t testing.TB, ty Type, a, b []Datum) (lt, eq []bool) {
	t.Helper()
	if len(a) != len(b) {
		t.Fatal("sqliteCompare: unequal lengths")
	}
	decl := ty.Storage()
	if ty.Compare() == NativeRTrim {
		decl += " COLLATE RTRIM"
	}
	if ty.Compare() == Key {
		decl = "BLOB"
		keys := func(ds []Datum) []Datum {
			out := make([]Datum, len(ds))
			for i, d := range ds {
				k, err := ty.Key(d)
				if err != nil {
					t.Fatalf("Key(%#v): %v", d, err)
				}
				out[i] = k
			}
			return out
		}
		a, b = keys(a), keys(b)
	}
	db, err := sqlitex.Open(sqlitex.Options{Path: filepath.Join(t.TempDir(), "cmp.db"), PoolSize: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	w := db.Writer()
	run := func(sql string, args ...driver.Value) {
		t.Helper()
		if _, err := w.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	run(fmt.Sprintf("CREATE TABLE t(a %s, b %s)", decl, decl))
	run("BEGIN")
	for i := range a {
		run("INSERT INTO t VALUES (?, ?)", a[i], b[i])
	}
	run("COMMIT")
	rows, err := w.Query(ctx, "SELECT a < b, a = b FROM t ORDER BY rowid")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	dest := make([]driver.Value, 2)
	for {
		if err := rows.Next(dest); err == io.EOF {
			break
		} else if err != nil {
			t.Fatal(err)
		}
		lt = append(lt, dest[0] == int64(1))
		eq = append(eq, dest[1] == int64(1))
	}
	if len(lt) != len(a) {
		t.Fatalf("SQLite returned %d rows for %d pairs", len(lt), len(a))
	}
	return lt, eq
}
