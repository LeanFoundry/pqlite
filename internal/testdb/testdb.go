// Package testdb gives tests a database whose catalog is initialised, without a server.
package testdb

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
	"github.com/LeanFoundry/pqlite/internal/sqlitex"
	"github.com/LeanFoundry/pqlite/internal/srf"
)

var templatePath string

// Main builds the template database with catalog.Init, runs the tests and removes it. A package
// that uses Open calls it from TestMain: os.Exit(testdb.Main(m)).
func Main(m *testing.M) int {
	dir, err := os.MkdirTemp("", "testdb")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer os.RemoveAll(dir)
	templatePath = filepath.Join(dir, "template.db")
	db, err := sqlitex.Open(sqlitex.Options{Path: templatePath})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if err := catalog.Init(context.Background(), db.Writer(), catalog.InitOptions{}); err != nil {
		fmt.Fprintln(os.Stderr, "Init:", err)
		db.Close()
		return 1
	}
	// The language row, the functions and the extension that server/initdb.go adds (installPlpgsql), which a function of LANGUAGE plpgsql needs.
	for i, f := range []struct{ name, args, ret, strict string }{
		{"plpgsql_call_handler", "", "2280", "0"}, {"plpgsql_inline_handler", "2281", "2278", "1"}, {"plpgsql_validator", "26", "2278", "1"},
	} {
		nargs := "1"
		if f.args == "" {
			nargs = "0"
		}
		vec, _ := pgtypes.Lookup(pgoid.OIDVECTOROID)
		argTypes, err := vec.In(f.args, -1, nil)
		if err != nil {
			fmt.Fprintln(os.Stderr, "plpgsql:", err)
			return 1
		}
		if _, err := db.Writer().Exec(context.Background(), `INSERT INTO pg_proc (oid, proname, pronamespace, proowner, prolang, provariadic, prosupport, prokind, prosecdef, proleakproof,
			proisstrict, proretset, provolatile, proparallel, pronargs, pronargdefaults, prorettype, proargtypes, prosrc, probin, procost, prorows)
			SELECT value + ?, ?, 11, 10, 13, 0, 0, 'f', 0, 0, ?, 0, 'v', 'u', ?, 0, ?, ?, ?, '$libdir/plpgsql', 1.0, 0.0 FROM pqlite_meta WHERE key = 'next_oid'`,
			int64(i), f.name, f.strict, nargs, f.ret, argTypes, f.name); err != nil {
			fmt.Fprintln(os.Stderr, "plpgsql:", err)
			return 1
		}
	}
	if _, err := db.Writer().Exec(context.Background(), `INSERT INTO pg_language (oid, lanname, lanowner, lanispl, lanpltrusted, lanplcallfoid, laninline, lanvalidator)
		SELECT value + 3, 'plpgsql', 10, 1, 1, value, value + 1, value + 2 FROM pqlite_meta WHERE key = 'next_oid'`); err != nil {
		fmt.Fprintln(os.Stderr, "plpgsql:", err)
		return 1
	}
	if _, err := db.Writer().Exec(context.Background(), `INSERT INTO pg_description (objoid, classoid, objsubid, description)
		SELECT value + 3, 2612, 0, 'PL/pgSQL procedural language' FROM pqlite_meta WHERE key = 'next_oid'`); err != nil {
		fmt.Fprintln(os.Stderr, "plpgsql:", err)
		return 1
	}
	// The extension that has them (value + 4), and the pg_depend rows of installPlpgsql.
	for _, q := range []string{
		`INSERT INTO pg_extension (oid, extname, extowner, extnamespace, extrelocatable, extversion)
			SELECT value + 4, 'plpgsql', 10, 11, 0, '1.0' FROM pqlite_meta WHERE key = 'next_oid'`,
		`INSERT INTO pg_depend (classid, objid, objsubid, refclassid, refobjid, refobjsubid, deptype)
			SELECT 2612, value + 3, 0, 1255, value + n, 0, 'n' FROM pqlite_meta, (SELECT 0 AS n UNION ALL SELECT 1 UNION ALL SELECT 2) WHERE key = 'next_oid'`,
		`INSERT INTO pg_depend (classid, objid, objsubid, refclassid, refobjid, refobjsubid, deptype)
			SELECT 1255, value + n, 0, 3079, value + 4, 0, 'e' FROM pqlite_meta, (SELECT 0 AS n UNION ALL SELECT 1 UNION ALL SELECT 2) WHERE key = 'next_oid'`,
		`INSERT INTO pg_depend (classid, objid, objsubid, refclassid, refobjid, refobjsubid, deptype)
			SELECT 2612, value + 3, 0, 3079, value + 4, 0, 'e' FROM pqlite_meta WHERE key = 'next_oid'`,
	} {
		if _, err := db.Writer().Exec(context.Background(), q); err != nil {
			fmt.Fprintln(os.Stderr, "plpgsql:", err)
			return 1
		}
	}
	if _, err := db.Writer().Exec(context.Background(), `UPDATE pqlite_meta SET value = value + 5 WHERE key = 'next_oid'`); err != nil {
		fmt.Fprintln(os.Stderr, "plpgsql:", err)
		return 1
	}
	if err := db.Close(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return m.Run()
}

// Open returns a copy of the template database, a catalog snapshot read through one of its readers
// and the search path pg_catalog. Everything is closed at the end of the test.
func Open(t testing.TB) (*sqlitex.DB, *catalog.Snapshot, *catalog.SearchPath) {
	t.Helper()
	return OpenCalls(t, nil, nil)
}

// OpenCalls is Open for a database whose pgi and pgv run call and whose pga runs agg. pgi and pgv
// are always registered: with a nil call they fail at run time with XX000 (sqlitex callback). Only
// pga is skipped when agg is nil. The test sets Conn.Data of the connection that runs the
// statements.
func OpenCalls(t testing.TB, call sqlitex.Dispatch, agg sqlitex.AggDispatch) (*sqlitex.DB, *catalog.Snapshot, *catalog.SearchPath) {
	t.Helper()
	b, err := os.ReadFile(templatePath)
	if err != nil {
		t.Fatalf("testdb: no template (TestMain must call testdb.Main): %v", err)
	}
	path := filepath.Join(t.TempDir(), "pqlite.db")
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	db, err := sqlitex.Open(sqlitex.Options{Path: path, Call: call, Agg: agg, TableFuncs: srf.TableFuncs})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	r, err := db.OpenReader()
	if err != nil {
		db.Close()
		t.Fatal(err)
	}
	snap, err := catalog.NewCache(2<<20).Begin(ctx, r)
	if err != nil {
		r.Close()
		db.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() { snap.Close(); r.Close(); db.Close() })
	sp, err := snap.ResolveSearchPath(ctx, []string{"pg_catalog"}, "postgres", 0)
	if err != nil {
		t.Fatal(err)
	}
	return db, snap, sp
}
