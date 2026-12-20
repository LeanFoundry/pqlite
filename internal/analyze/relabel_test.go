package analyze

import (
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgfunc"
)

// TestRelabelConstDatum: relabelling a Const between int4 and oid (or a reg* type) changes the
// stored Datum, as the cast does at run time: int4 stores the sign-extended value and oid the
// unsigned one (pgtypes). The expected values are those of tests/golden/types/int/casts.out:52-55
// and the PG rule that int4 and oid are binary coercible (pg_cast castmethod 'b').
func TestRelabelConstDatum(t *testing.T) {
	a := testAnalyzer(t)
	a.Call = (&pgfunc.Ctx{Env: a.Env}).Call
	for _, c := range []struct{ sql, want string }{
		{"SELECT (-1)::int4::oid", "4294967295"},
		{"SELECT 3000000000::oid::int4", "-1294967296"},
		{"SELECT (-1)::int4::oid = 4294967295::oid", "t"},
		{"SELECT (-1)::int4::regclass::oid", "4294967295"},
	} {
		e, err := analyzeSQL(t, a, c.sql)
		if err != nil {
			t.Errorf("%s: %v", c.sql, err)
			continue
		}
		f, err := a.Fold(t.Context(), e)
		if err != nil {
			t.Errorf("%s: fold: %v", c.sql, err)
			continue
		}
		if _, ok := f.(*Const); !ok || constText(t, a, f) != c.want {
			t.Errorf("%s: got %s, want %s", c.sql, dumpString(f, true), c.want)
		}
	}
}
