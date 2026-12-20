//go:build pqlite_regress

package session

import (
	"strconv"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/exec"
	"github.com/LeanFoundry/pqlite/internal/pgfunc"
	_ "github.com/LeanFoundry/pqlite/internal/regressshim"
	"github.com/LeanFoundry/pqlite/internal/testdb"
)

// TestRegressShim runs the four CREATE FUNCTION statements of test_setup.sql, with the library as
// pg_regress names it, and the functions.
func TestRegressShim(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `CREATE FUNCTION binary_coercible(oid, oid)
    RETURNS bool
    AS '/pqlite/regress.so', 'binary_coercible'
    LANGUAGE C STRICT STABLE PARALLEL SAFE;
CREATE FUNCTION expanded_record_identity(anyelement)
    RETURNS anyelement
    AS '/pqlite/regress.so', 'expanded_record_identity'
    LANGUAGE C STRICT;
CREATE FUNCTION expanded_record_info(anyelement)
    RETURNS text
    AS '/pqlite/regress.so', 'expanded_record_info'
    LANGUAGE C STRICT;
CREATE FUNCTION expanded_record_field_text(anyelement, int)
    RETURNS text
    AS '/pqlite/regress.so', 'expanded_record_field_text'
    LANGUAGE C STRICT`)
	cell := func(sql string) string {
		t.Helper()
		c := mustRun(t, s, sql)
		if c.sets[0].nils[0][0] {
			return "NULL"
		}
		return c.sets[0].rows[0][0]
	}
	// IsBinaryCoercible on the catalog: int4 to oid and text to varchar are binary coercible, int4 to
	// text and varchar to int4 are not, and anything is binary coercible to anyelement.
	for _, c := range []struct {
		src, target uint32
		want        string
	}{{23, 26, "1"}, {25, 1043, "1"}, {23, 25, "0"}, {1043, 23, "0"}, {23, 2283, "1"}} {
		got := cell("SELECT binary_coercible(" + strconv.FormatUint(uint64(c.src), 10) + ", " + strconv.FormatUint(uint64(c.target), 10) + ")::int")
		if got != c.want {
			t.Errorf("binary_coercible(%d, %d) = %s, want %s", c.src, c.target, got, c.want)
		}
	}
	if got := cell("SELECT binary_coercible(NULL, 26)"); got != "NULL" {
		t.Errorf("binary_coercible(NULL, 26) = %s", got)
	}
	if got := cell("SELECT expanded_record_identity('abc'::text)"); got != "abc" {
		t.Errorf("expanded_record_identity('abc') = %s", got)
	}
	_, err := run(s, "SELECT expanded_record_info(1)")
	wantErr(t, err, "0A000", "composite types are not supported in pqlite yet")
	_, err = run(s, "SELECT expanded_record_field_text(1, 1)")
	wantErr(t, err, "0A000", "composite types are not supported in pqlite yet")
}

// TestRegressShimStoredRestart: a CHECK that calls binary_coercible is SQLite text with the OID of the
// function. After a restart no plan has bound the function, and the first INSERT must still run it.
func TestRegressShimStoredRestart(t *testing.T) {
	db, _, _ := testdb.OpenCalls(t, Dispatch, exec.AggDispatch)
	s := startOn(t, db)
	mustRun(t, s, `CREATE FUNCTION binary_coercible(oid, oid) RETURNS bool AS '/pqlite/regress.so', 'binary_coercible' LANGUAGE C STRICT STABLE PARALLEL SAFE;
CREATE TABLE sr_t (src int CHECK (binary_coercible(src, 26)))`)
	mustRun(t, s, "INSERT INTO sr_t VALUES (23)")
	s.Close()

	pgfunc.ResetBoundC()
	s = startOn(t, db)
	mustRun(t, s, "INSERT INTO sr_t VALUES (23)")
	_, err := run(s, "INSERT INTO sr_t VALUES (25)")
	wantErr(t, err, "23514", `new row for relation "sr_t" violates check constraint "sr_t_src_check"`)
}
