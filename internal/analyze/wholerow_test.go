package analyze

import (
	"context"
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/sqlitex"
)

// empAnalyzer is an analyzer over a catalog with the table emp, whose int4 columns are cols and whose row type is 16601.
func empAnalyzer(t *testing.T, cols ...string) *Analyzer {
	return testAnalyzerWith(t, func(w *sqlitex.Conn, tx *catalog.Tx) {
		ctx := context.Background()
		const rel = 16600
		if err := tx.InsertClass(ctx, &catalog.Class{OID: rel, Name: "emp", Namespace: 2200, Type: rel + 1, Owner: 10, AM: 2, Kind: 'r', Persistence: 'p', NAtts: int16(len(cols))}); err != nil {
			t.Fatal(err)
		}
		if err := tx.InsertType(ctx, &catalog.Type{OID: rel + 1, Name: "emp", Namespace: 2200, Owner: 10, Len: -1, Typtype: 'c', Category: 'C', IsDefined: true, Delim: ',',
			Relid: rel, Input: pgoid.F_RECORD_IN, Output: pgoid.F_RECORD_OUT, Receive: pgoid.F_RECORD_RECV, Send: pgoid.F_RECORD_SEND, Align: 'd', Storage: 'x', TypMod: -1}); err != nil {
			t.Fatal(err)
		}
		for n, col := range cols {
			at := &catalog.Attribute{RelID: rel, Name: col, TypeID: pgoid.INT4OID, Len: 4, Num: int16(n + 1), TypMod: -1, IsLocal: true}
			if err := tx.InsertAttribute(ctx, at); err != nil {
				t.Fatal(err)
			}
		}
	})
}

// TestWholeRowStatements: a whole-row reference in a statement. The tables are emp(id, dept), whose row type is 16601.
func TestWholeRowStatements(t *testing.T) {
	a := empAnalyzer(t, "id", "dept")
	const unsupported = "whole-row reference is not supported in pqlite yet"
	for _, tc := range []struct {
		sql, code, msg string
		at             string // the text where the error is
	}{
		// PostgreSQL names the whole row of an ungrouped Var "s.*" (get_rte_attribute_name)
		{sql: "SELECT row_to_json(s) FROM (SELECT 1 AS a) s GROUP BY s.a", code: pgerr.GroupingError,
			msg: `column "s.*" must appear in the GROUP BY clause or be used in an aggregate function`, at: "s)"},
		{sql: "SELECT row_to_json(emp) FROM emp GROUP BY id", code: pgerr.GroupingError,
			msg: `column "emp.*" must appear in the GROUP BY clause or be used in an aggregate function`, at: "emp)"},
		// a call of a function is the function, also when the row has a column of that name (parse_func.c:223)
		{sql: "SELECT row_to_json(s) FROM (SELECT 1 AS row_to_json) s"},
		{sql: "SELECT row_to_json(d), row_to_json(d.*) FROM emp AS d (id, dept)"},
		{sql: "SELECT json_agg(d ORDER BY d.id), count(d) FROM emp AS d (id, dept)"},
		{sql: "SELECT row_to_json(emp) FROM emp WHERE id IN (SELECT id FROM emp e2 WHERE row_to_json(e2) IS NULL)"},
		{sql: "SELECT row_to_json(s) FROM (VALUES (1, 'x')) s"},
		{sql: "WITH c AS (SELECT 1 AS a) SELECT row_to_json(c) FROM c"},
		{sql: "UPDATE emp SET dept = 1 FROM (SELECT 1 AS x) s WHERE row_to_json(s) IS NOT NULL"},
		// the rows that only a join or a function has are not supported
		{sql: "SELECT row_to_json(g) FROM unnest(ARRAY[1, 2]) WITH ORDINALITY AS g (x, n)", code: pgerr.FeatureNotSupported, msg: unsupported, at: "g)"},
		{sql: "SELECT row_to_json(j) FROM ((SELECT 1 AS a) x JOIN (SELECT 2 AS a) y ON true) AS j", code: pgerr.FeatureNotSupported, msg: unsupported, at: "j)"},
		// the target of an UPDATE or DELETE
		{sql: "UPDATE emp SET dept = 1 WHERE row_to_json(emp) IS NULL", code: pgerr.FeatureNotSupported, msg: unsupported, at: "emp)"},
		{sql: "DELETE FROM emp WHERE row_to_json(emp) IS NULL", code: pgerr.FeatureNotSupported, msg: unsupported, at: "emp)"},
		{sql: "DELETE FROM emp WHERE EXISTS (SELECT 1 WHERE row_to_json(emp) IS NULL)", code: pgerr.FeatureNotSupported, msg: unsupported, at: "emp)"},
		{sql: "DELETE FROM emp RETURNING row_to_json(emp)", code: pgerr.FeatureNotSupported, msg: unsupported, at: "emp)"},
		// the recursive term
		{sql: "WITH RECURSIVE r AS (SELECT 1 AS a UNION ALL SELECT a + 1 FROM r WHERE row_to_json(r) IS NULL) SELECT 1", code: pgerr.FeatureNotSupported, msg: unsupported, at: "r)"},
	} {
		_, err := qrefStatement(a, tc.sql)
		if tc.code == "" {
			if err != nil {
				t.Errorf("%s: %v", tc.sql, err)
			}
			continue
		}
		pe, ok := err.(*pgerr.Error)
		if !ok || pe.Code != tc.code || pe.Message != tc.msg {
			t.Errorf("%s: got %v, want %s %q", tc.sql, err, tc.code, tc.msg)
			continue
		}
		if want := strings.LastIndex(tc.sql, tc.at) + 1; pe.Position != want {
			t.Errorf("%s: position %d, want %d", tc.sql, pe.Position, want)
		}
	}
}

// TestWholeRowTypes: the Var of a whole row has the row type of a relation and RECORD for any other item.
func TestWholeRowTypes(t *testing.T) {
	a := empAnalyzer(t, "id")
	for _, tc := range []struct {
		sql string
		typ uint32
	}{
		{"SELECT row_to_json(emp) FROM emp", 16601},
		{"SELECT row_to_json(e.*) FROM emp AS e (x)", 16601},
		{"SELECT row_to_json(s) FROM (SELECT 1 AS a) s", pgoid.RECORDOID},
		{"SELECT row_to_json(v) FROM (VALUES (1)) v", pgoid.RECORDOID},
	} {
		q, err := qrefStatement(a, tc.sql)
		if err != nil {
			t.Errorf("%s: %v", tc.sql, err)
			continue
		}
		f, ok := q.TargetList[0].Expr.(*FuncExpr)
		if !ok || len(f.Args) < 1 {
			t.Errorf("%s: target %#v", tc.sql, q.TargetList[0].Expr)
			continue
		}
		if v, ok := f.Args[0].(*Var); !ok || v.Att != 0 || v.Type != tc.typ {
			t.Errorf("%s: argument %#v, want a whole-row Var of type %d", tc.sql, f.Args[0], tc.typ)
		}
	}
}

// TestWholeRowDefinition: a whole row in the expression of a definition is 0A000.
func TestWholeRowDefinition(t *testing.T) {
	a := testAnalyzer(t)
	sc := &Scope{Items: []*ScopeItem{colItem("a", 1, scol("x", 1, pgoid.INT4OID))}}
	for _, kind := range []ExprKind{ExprKindCheckConstraint, ExprKindIndexExpression, ExprKindIndexPredicate, ExprKindAlterColTransform, ExprKindReturning} {
		target, _ := parseTarget(t, "SELECT a")
		_, err := a.Expr(context.Background(), "SELECT a", target, sc, kind)
		if pe, ok := err.(*pgerr.Error); !ok || pe.Code != pgerr.FeatureNotSupported || pe.Message != "whole-row reference is not supported in pqlite yet" {
			t.Errorf("kind %d: %v", kind, err)
		}
	}
}
