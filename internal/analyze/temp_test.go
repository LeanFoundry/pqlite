package analyze

import (
	"context"
	"database/sql/driver"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/sqlitex"
)

// A temp table of another session is refused when the statement is analyzed (D9), with the error of
// the buffer manager (bufmgr.c:662) and no position; the session's own is found by pg_temp, by its
// schema name and through the search path. Nothing creates a temp schema yet, so the rows are
// written by hand.
func TestOtherSessionTempRefused(t *testing.T) {
	var mine, other uint32
	a := testAnalyzerWith(t, func(w *sqlitex.Conn, tx *catalog.Tx) {
		ctx := context.Background()
		var err error
		if mine, err = tx.InsertNamespace(ctx, "pg_temp_1", 10); err != nil {
			t.Fatal(err)
		}
		if other, err = tx.InsertNamespace(ctx, "pg_temp_2", 10); err != nil {
			t.Fatal(err)
		}
		for i, nsp := range []uint32{mine, other} {
			oid, err := tx.NewOID(ctx)
			if err != nil {
				t.Fatal(err)
			}
			name := []string{"tmp_mine", "tmp_other"}[i]
			cloneRow(t, w, tx, "pg_class", "oid = 2609", map[string]driver.Value{
				"oid": int64(oid), "relname": name, "relnamespace": int64(nsp), "reltype": int64(0), "relnatts": int64(0), "relpersistence": "t"})
		}
	})
	own := *a.Path
	own.Temp = mine
	own.Schemas = append([]uint32{mine}, own.Schemas...)
	mineA := *a
	mineA.Path = &own

	refused := func(a *Analyzer, sql string) {
		t.Helper()
		_, err := qrefStatement(a, sql)
		if e, ok := err.(*pgerr.Error); !ok || e.Code != pgerr.FeatureNotSupported || e.Message != "cannot access temporary tables of other sessions" || e.Position != 0 {
			t.Errorf("%s: %#v, want 0A000 cannot access temporary tables of other sessions", sql, err)
		}
	}
	found := func(a *Analyzer, sql string) {
		t.Helper()
		if _, err := qrefStatement(a, sql); err != nil {
			t.Errorf("%s: %v, want it found", sql, err)
		}
	}
	// Without a temp schema every temp table is another session's.
	refused(a, `SELECT * FROM pg_temp_1.tmp_mine`)
	refused(a, `SELECT * FROM pg_temp_2.tmp_other`)
	refused(a, `INSERT INTO pg_temp_2.tmp_other DEFAULT VALUES`)
	refused(a, `DELETE FROM pg_temp_2.tmp_other`)

	refused(&mineA, `SELECT * FROM pg_temp_2.tmp_other`)
	refused(&mineA, `UPDATE pg_temp_2.tmp_other SET relname = 'x'`)
	found(&mineA, `SELECT * FROM pg_temp_1.tmp_mine`)
	found(&mineA, `SELECT * FROM pg_temp.tmp_mine`)
	found(&mineA, `SELECT * FROM tmp_mine`)
	// pg_temp is only the session's own schema.
	for _, c := range []struct {
		a   *Analyzer
		sql string
		msg string
	}{
		{&mineA, `SELECT * FROM pg_temp.tmp_other`, `relation "pg_temp.tmp_other" does not exist`},
		{a, `SELECT * FROM pg_temp.tmp_mine`, `relation "pg_temp.tmp_mine" does not exist`},
	} {
		if _, err := qrefStatement(c.a, c.sql); err == nil || err.(*pgerr.Error).Code != pgerr.UndefinedTable || err.(*pgerr.Error).Message != c.msg {
			t.Errorf("%s: %v, want 42P01 %s", c.sql, err, c.msg)
		}
	}
}
