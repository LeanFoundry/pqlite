package analyze

import (
	"context"
	"database/sql/driver"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/sqlitex"
)

// TestShmemAllocationsNuma checks the view that pqlite does not create: reading it gives the error
// of pg_get_shmem_allocations_numa on a platform without libnuma (shmem.c:565), an elog with no
// position. A relation of that name that exists, or in another schema, is found as any relation is.
func TestShmemAllocationsNuma(t *testing.T) {
	const numaErr = "libnuma initialization failed or NUMA is not supported on this platform"
	a := testAnalyzer(t)
	for _, sql := range []string{
		`SELECT * FROM pg_shmem_allocations_numa`,
		`SELECT * FROM pg_catalog.pg_shmem_allocations_numa`,
		`SELECT count(*) FROM pg_shmem_allocations_numa n`,
	} {
		_, err := qrefStatement(a, sql)
		if e, ok := err.(*pgerr.Error); !ok || e.Code != "XX000" || e.Message != numaErr || e.Position != 0 {
			t.Errorf("%s: %#v, want XX000 %q with no position", sql, err, numaErr)
		}
	}

	// Another schema that does not exist is the usual 42P01.
	_, err := qrefStatement(a, `SELECT * FROM nosuch.pg_shmem_allocations_numa`)
	if e, ok := err.(*pgerr.Error); !ok || e.Code != pgerr.UndefinedTable || e.Message != `relation "nosuch.pg_shmem_allocations_numa" does not exist` {
		t.Errorf("nosuch schema: %#v, want 42P01", err)
	}

	// A table of that name in public, which is on the search path, is found, qualified or not.
	a = testAnalyzerWith(t, func(w *sqlitex.Conn, tx *catalog.Tx) {
		oid, err := tx.NewOID(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		cloneRow(t, w, tx, "pg_class", "oid = 2609", map[string]driver.Value{
			"oid": int64(oid), "relname": "pg_shmem_allocations_numa", "relnamespace": int64(2200), "reltype": int64(0), "relnatts": int64(0)})
	})
	for _, sql := range []string{
		`SELECT * FROM pg_shmem_allocations_numa`,
		`SELECT * FROM public.pg_shmem_allocations_numa`,
	} {
		if _, err := qrefStatement(a, sql); err != nil {
			t.Errorf("%s: %v, want the table of public", sql, err)
		}
	}
	// pg_catalog has no such relation here, so the qualified name still gives the NUMA error.
	_, err = qrefStatement(a, `SELECT * FROM pg_catalog.pg_shmem_allocations_numa`)
	if e, ok := err.(*pgerr.Error); !ok || e.Code != "XX000" || e.Message != numaErr {
		t.Errorf("pg_catalog.: %#v, want XX000 %q", err, numaErr)
	}
}
