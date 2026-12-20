package analyze

import (
	"reflect"
	"strings"
	"testing"
)

// TestOnConflictErrors: the errors of an ON CONFLICT clause that the analyzer raises, with the positions and
// hints of PostgreSQL 18.7 (analyze.c:1176, parse_clause.c:3201 and 3297). The matching of the clause with an
// index is the rewriter's (infer_arbiter_indexes), and its tests are there.
func TestOnConflictErrors(t *testing.T) {
	a := dmlAnalyzer(t)
	const ins = `INSERT INTO dmlfix (n) VALUES (1) `
	for _, tc := range []struct{ sql, want string }{
		{ins + `ON CONFLICT DO UPDATE SET n = 2`,
			"ERROR 42601 pos=35: ON CONFLICT DO UPDATE requires inference specification or constraint name\nHINT: For example, ON CONFLICT (column_name).\n"},
		{ins + `ON CONFLICT (n) DO UPDATE SET n = 1, n = 2`, "ERROR 42601 pos=0: multiple assignments to same column \"n\"\n"},
		{ins + `ON CONFLICT (n) DO UPDATE SET nosuch = 1`, "ERROR 42703 pos=65: column \"nosuch\" of relation \"dmlfix\" does not exist\n"},
		{ins + `ON CONFLICT ON CONSTRAINT nosuch DO NOTHING`, "ERROR 42704 pos=0: constraint \"nosuch\" for table \"dmlfix\" does not exist\n"},
		{`INSERT INTO dmlfix AS x (n) VALUES (1) ON CONFLICT ON CONSTRAINT nosuch DO NOTHING`, "ERROR 42704 pos=0: constraint \"nosuch\" for table \"dmlfix\" does not exist\n"},
		{ins + `ON CONFLICT (n DESC) DO NOTHING`, "ERROR 42P10 pos=47: ASC/DESC is not allowed in ON CONFLICT clause\n"},
		{ins + `ON CONFLICT (n NULLS FIRST) DO NOTHING`, "ERROR 42P10 pos=47: NULLS FIRST/LAST is not allowed in ON CONFLICT clause\n"},
		{ins + `ON CONFLICT (nosuch) DO NOTHING`, "ERROR 42703 pos=47: column \"nosuch\" does not exist\n"},
		{ins + `ON CONFLICT (n) DO UPDATE SET n = excluded.nosuch`, "ERROR 42703 pos=69: column excluded.nosuch does not exist\n"},
		{`INSERT INTO pg_am (amname) VALUES ('x') ON CONFLICT DO NOTHING`, "ERROR 0A000 pos=41: ON CONFLICT is not supported with system catalog tables\n"},
	} {
		got := strings.TrimPrefix(renderDump(t, a, tc.sql, false, true), "-- "+tc.sql+"\n")
		if got != tc.want {
			t.Errorf("%s:\ngot\n%s\nwant\n%s", tc.sql, got, tc.want)
		}
	}
}

// TestOnConflict: the Query of an INSERT with ON CONFLICT. DO UPDATE has the pseudo relation excluded, a
// composite entry of the range table after the target, which the SET list and WHERE see and RETURNING does not;
// the stored form of the query holds the clause and reads back the same.
func TestOnConflict(t *testing.T) {
	a := dmlAnalyzer(t)
	const ins = `INSERT INTO dmlfix AS t (n) VALUES (1) `
	q, err := qrefStatement(a, ins+`ON CONFLICT (n) DO UPDATE SET n = excluded.n + t.n WHERE t.n > 0 RETURNING n`)
	if err != nil {
		t.Fatal(err)
	}
	oc := q.OnConflict
	if oc == nil || oc.Action != 2 || len(oc.ArbiterElems) != 1 || oc.Constraint != 0 || oc.ArbiterWhere != nil ||
		len(oc.Set) != 1 || oc.Set[0].ResNo != 3 || oc.Set[0].ResName != "n" || oc.Where == nil {
		t.Fatalf("OnConflict %+v, want DO UPDATE (2) of n with one inference element and a WHERE", oc)
	}
	if v, ok := oc.ArbiterElems[0].Expr.(*Var); !ok || v.RT != 1 || v.Att != 3 {
		t.Errorf("inference element %+v, want the Var of n on the target", oc.ArbiterElems[0].Expr)
	}
	if oc.ExclRelIndex != 2 || len(q.RTable) != 2 {
		t.Fatalf("ExclRelIndex %d with %d range table entries, want 2 of 2", oc.ExclRelIndex, len(q.RTable))
	}
	ex := q.RTable[1]
	if ex.Alias == nil || ex.Alias.Name != "excluded" || ex.Eref.Name != "excluded" || ex.RelID != q.RTable[0].RelID || ex.RelKind != 'c' ||
		!reflect.DeepEqual(ex.Eref.ColNames, []string{"v", "", "n"}) {
		t.Errorf("excluded entry %+v, want alias excluded of dmlfix, relkind c", ex)
	}
	if len(q.ReturningList) != 1 {
		t.Fatalf("RETURNING list %v", q.ReturningList)
	}

	// excluded is in the range table but not in the namespace of RETURNING or of the inference clause.
	for _, sql := range []string{
		ins + `ON CONFLICT (n) DO UPDATE SET n = 1 RETURNING excluded.n`,
		ins + `ON CONFLICT (n) WHERE excluded.n > 0 DO UPDATE SET n = 1`,
	} {
		if _, err := qrefStatement(a, sql); err == nil || !strings.Contains(err.Error(), `invalid reference to FROM-clause entry for table "excluded"`) {
			t.Errorf("%s: %v, want an invalid reference to excluded", sql, err)
		}
	}

	// DO NOTHING has no excluded entry; with a constraint name it has neither elements nor a Var.
	q, err = qrefStatement(a, ins+`ON CONFLICT DO NOTHING`)
	if err != nil {
		t.Fatal(err)
	}
	if oc := q.OnConflict; oc == nil || oc.Action != 1 || oc.ExclRelIndex != 0 || len(q.RTable) != 1 {
		t.Errorf("DO NOTHING: %+v with %d entries, want action 1, no excluded entry", oc, len(q.RTable))
	}

	// The stored form holds the clause and the excluded entry.
	q, err = qrefStatement(a, ins+`ON CONFLICT (n) WHERE n > 0 DO UPDATE SET n = excluded.n WHERE t.n > 1`)
	if err != nil {
		t.Fatal(err)
	}
	s, err := MarshalNode(q)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(s, "ONCONFLICTEXPR") || !strings.Contains(s, "INFERENCEELEM") {
		t.Errorf("stored form %s lacks the clause", s)
	}
	n, err := UnmarshalNode(s)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(n, q) {
		t.Errorf("the stored Query reads back as\n%+v\nwant\n%+v", n, q)
	}
}
