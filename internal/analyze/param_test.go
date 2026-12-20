package analyze

import (
	"context"
	"database/sql/driver"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/sqlitex"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// paramAnalyzer is an Analyzer over a catalog with the table
//
//	public.parfix (a int4, b text, c int8, d float8, e bool, v varchar(5), n name)
//
// whose columns have the types that parameter inference takes.
func paramAnalyzer(t testing.TB) *Analyzer {
	return testAnalyzerWith(t, func(w *sqlitex.Conn, tx *catalog.Tx) {
		oid, err := tx.NewOID(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		cloneRow(t, w, tx, "pg_class", "oid = 2609", map[string]driver.Value{
			"oid": int64(oid), "relname": "parfix", "relnamespace": int64(2200), "reltype": int64(0), "relnatts": int64(7)})
		for i, col := range []struct {
			name        string
			typ, typmod int64
			collation   int64
		}{
			{"a", pgoid.INT4OID, -1, 0}, {"b", pgoid.TEXTOID, -1, 100}, {"c", pgoid.INT8OID, -1, 0}, {"d", pgoid.FLOAT8OID, -1, 0},
			{"e", pgoid.BOOLOID, -1, 0}, {"v", pgoid.VARCHAROID, 9, 100}, {"n", pgoid.NAMEOID, -1, 950},
		} {
			cloneRow(t, w, tx, "pg_attribute", "attrelid = 2609 AND attnum = 3", map[string]driver.Value{
				"attrelid": int64(oid), "attname": col.name, "attnum": int64(i + 1), "atttypid": col.typ, "atttypmod": col.typmod, "attcollation": col.collation})
		}
	})
}

// inferStatement analyzes sql with inferred parameter types, starting from declared (a zero entry is
// to be inferred), and returns the types that result.
func inferStatement(a *Analyzer, sql string, declared []uint32) ([]uint32, *Query, error) {
	va := *a
	va.VarParams = true
	va.ParamTypes = slices.Clone(declared)
	q, err := qrefStatement(&va, sql)
	return va.ParamTypes, q, err
}

// resultColumns lists the name, type, typmod and collation of the result columns of q.
func resultColumns(q *Query) string {
	var b strings.Builder
	for _, te := range q.TargetList {
		if !te.ResJunk {
			fmt.Fprintf(&b, "%s:%d:%d:%d ", te.ResName, ExprType(te.Expr), ExprTypMod(te.Expr), ExprCollation(te.Expr))
		}
	}
	return b.String()
}

// queryShape is the dump of q without locations.
func queryShape(t testing.TB, q *Query) string {
	t.Helper()
	var b strings.Builder
	if err := DumpQuery(&b, q, false); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// TestInferParamTypes: the types that parse_param.c's variable hooks give each parameter, from where
// the parameter stands (parse_coerce.c, parse_oper.c, parse_func.c, parse_expr.c and analyze.c call
// the hook for every coercion of an unknown-type Param). Every case is analyzed again with the
// resolved types fixed, and must give the same result columns and the same query.
func TestInferParamTypes(t *testing.T) {
	a := paramAnalyzer(t)
	const (
		i4, i8, f8, tx, nm, bl, vc = pgoid.INT4OID, pgoid.INT8OID, pgoid.FLOAT8OID, pgoid.TEXTOID, pgoid.NAMEOID, pgoid.BOOLOID, pgoid.VARCHAROID
		i4a, txa                   = 1007, 1009
	)
	for _, tc := range []struct {
		sql      string
		declared []uint32
		want     []uint32
	}{
		// parse_target.c resolveTargetListUnknowns, parse_oper.c and parse_coerce.c.
		{sql: `SELECT $1`, want: []uint32{tx}},
		{sql: `SELECT $1 + 1`, want: []uint32{i4}},
		{sql: `SELECT $1::int8`, want: []uint32{i8}},
		{sql: `SELECT $1::varchar(5)`, want: []uint32{vc}},
		{sql: `SELECT $1::int4, $1::text`, want: []uint32{i4}},
		{sql: `SELECT $1 + 1, $1`, want: []uint32{i4}},
		{sql: `SELECT $1::int + $2`, want: []uint32{i4, i4}},
		{sql: `SELECT $1 = $2`, want: []uint32{tx, tx}},
		{sql: `SELECT relname FROM pg_class WHERE oid = $1`, want: []uint32{pgoid.OIDOID}},
		{sql: `SELECT relname FROM pg_class WHERE relname = $1`, want: []uint32{nm}},
		{sql: `SELECT relname FROM pg_class WHERE relname LIKE $1`, want: []uint32{tx}},
		{sql: `SELECT a FROM parfix WHERE a = $1 OR a = $1`, want: []uint32{i4}},
		{sql: `SELECT a FROM parfix WHERE v = $1`, want: []uint32{tx}},
		{sql: `SELECT a FROM parfix WHERE e = $1 AND d > $2`, want: []uint32{bl, f8}},
		// A declared type is kept; a zero entry is inferred.
		{sql: `SELECT $1`, declared: []uint32{i4}, want: []uint32{i4}},
		{sql: `SELECT $1::int8`, declared: []uint32{i4}, want: []uint32{i4}},
		{sql: `SELECT $1 + 1, $2`, declared: []uint32{0, i4}, want: []uint32{i4, i4}},
		{sql: `SELECT $1`, declared: []uint32{0, tx}, want: []uint32{tx, tx}},
		// INSERT, UPDATE and DELETE: the column types (analyze.c transformInsertRow, parse_target.c
		// transformAssignedExpr).
		{sql: `INSERT INTO parfix (a, b) VALUES ($1, $2)`, want: []uint32{i4, tx}},
		{sql: `INSERT INTO parfix (v, n) VALUES ($1, $2)`, want: []uint32{vc, nm}},
		{sql: `INSERT INTO parfix (a) VALUES ($1), ($2)`, want: []uint32{i4, i4}},
		{sql: `INSERT INTO parfix (a, b) SELECT $1, $2`, want: []uint32{i4, tx}},
		{sql: `INSERT INTO parfix (a) VALUES ($1) RETURNING b || $2`, want: []uint32{i4, tx}},
		{sql: `UPDATE parfix SET a = $1 WHERE b = $2`, want: []uint32{i4, tx}},
		{sql: `UPDATE parfix SET n = $1 WHERE v = $2`, want: []uint32{nm, tx}},
		{sql: `UPDATE parfix SET a = a + $1 WHERE c = $2`, want: []uint32{i4, i8}},
		{sql: `UPDATE parfix SET (a, b) = ($1, $2)`, want: []uint32{i4, tx}},
		{sql: `DELETE FROM parfix WHERE a = $1 RETURNING b || $2`, want: []uint32{i4, tx}},
		// R3: array, list and range forms.
		{sql: `SELECT ARRAY[$1, $2]`, want: []uint32{tx, tx}},
		{sql: `SELECT a FROM parfix WHERE a = ANY($1)`, want: []uint32{i4a}},
		{sql: `SELECT a FROM parfix WHERE b = ANY($1)`, want: []uint32{txa}},
		{sql: `SELECT a FROM parfix WHERE a IN ($1, $2)`, want: []uint32{i4, i4}},
		{sql: `SELECT a FROM parfix WHERE $1 IN (1, 2, c)`, want: []uint32{i4}},
		{sql: `SELECT COALESCE($1, a) FROM parfix`, want: []uint32{i4}},
		{sql: `SELECT COALESCE($1, $2)`, want: []uint32{tx, tx}},
		{sql: `SELECT a FROM parfix WHERE a BETWEEN $1 AND $2`, want: []uint32{i4, i4}},
		{sql: `INSERT INTO parfix (a) VALUES ($1) ON CONFLICT (a) DO UPDATE SET a = $2`, want: []uint32{i4, i4}},
		{sql: `INSERT INTO parfix (a) VALUES (1) ON CONFLICT (a) DO UPDATE SET a = 2 WHERE parfix.b = $1`, want: []uint32{tx}},
		// Other places a parameter stands.
		{sql: `SELECT 1 LIMIT $1 OFFSET $2`, want: []uint32{i8, i8}},
		{sql: `SELECT a FROM parfix ORDER BY $1`, want: []uint32{tx}},
		{sql: `SELECT count(*) FROM parfix GROUP BY $1`, want: []uint32{tx}},
		{sql: `SELECT count(*) FROM parfix GROUP BY a HAVING count(*) > $1`, want: []uint32{i8}},
		{sql: `SELECT x.a FROM parfix x JOIN parfix y ON x.a = y.a AND y.b = $1`, want: []uint32{tx}},
		{sql: `SELECT * FROM (SELECT $1) s`, want: []uint32{tx}},
		{sql: `SELECT (SELECT $1)`, want: []uint32{tx}},
		{sql: `SELECT $1 UNION SELECT 1`, want: []uint32{i4}},
		{sql: `SELECT $1 UNION SELECT $2`, want: []uint32{tx, tx}},
		{sql: `VALUES ($1)`, want: []uint32{tx}},
		{sql: `VALUES ($1), (1)`, want: []uint32{i4}},
		{sql: `SELECT CASE WHEN a = 1 THEN $1 ELSE 2 END FROM parfix`, want: []uint32{i4}},
		{sql: `SELECT CASE $1 WHEN 'a' THEN 1 END`, want: []uint32{tx}},
		{sql: `SELECT length($1)`, want: []uint32{tx}},
		{sql: `SELECT abs($1)`, want: []uint32{f8}},
		{sql: `SELECT sum(a) FILTER (WHERE a > $1) FROM parfix`, want: []uint32{i4}},
	} {
		types, q, err := inferStatement(a, tc.sql, tc.declared)
		if err != nil {
			t.Errorf("%s: %v", tc.sql, err)
			continue
		}
		if !slices.Equal(types, tc.want) {
			t.Errorf("%s: types %v, want %v", tc.sql, types, tc.want)
			continue
		}
		fa := *a
		fa.ParamTypes = slices.Clone(types)
		fq, err := qrefStatement(&fa, tc.sql)
		if err != nil {
			t.Errorf("%s: fixed types %v: %v", tc.sql, types, err)
			continue
		}
		if got, want := resultColumns(q), resultColumns(fq); got != want {
			t.Errorf("%s: inferred columns %s, fixed %s", tc.sql, got, want)
		}
		// The query of INSERT ... SELECT with an unknown Param has the Param itself in the target list
		// where a typed one is a Var of the sub-select, in PostgreSQL too.
		if got, want := queryShape(t, q), queryShape(t, fq); got != want && !strings.HasPrefix(tc.sql, "INSERT INTO parfix (a, b) SELECT") {
			t.Errorf("%s: inferred query\n%s\nfixed\n%s", tc.sql, got, want)
		}
	}
}

// TestInferParamErrors: the errors of the hooks and of the checks after analysis (parse_param.c,
// and postgres.c pg_analyze_and_rewrite_varparams for 42P18). at is the text that the position is
// the start of, empty for an error without a position.
func TestInferParamErrors(t *testing.T) {
	a := paramAnalyzer(t)
	const stale = "could not determine data type of parameter $1"
	for _, tc := range []struct {
		sql      string
		declared []uint32
		code     string
		msg      string
		detail   string
		at       string
	}{
		{sql: `SELECT $2`, code: pgerr.IndeterminateDatatype, msg: "could not determine data type of parameter $1"},
		{sql: `SELECT $1 IS NULL`, code: pgerr.IndeterminateDatatype, msg: stale},
		{sql: `SELECT count($1)`, code: pgerr.IndeterminateDatatype, msg: stale},
		{sql: `SELECT $0`, code: pgerr.UndefinedParameter, msg: "there is no parameter $0", at: "$0"},
		{sql: `SELECT $65536`, code: pgerr.UndefinedParameter, msg: "there is no parameter $65536", at: "$65536"},
		// The first use settles the type; a second parameter node made before it was settled has to
		// agree (variable_coerce_param_hook).
		{sql: `INSERT INTO parfix (a, b) VALUES ($1, $1)`, code: pgerr.AmbiguousParameter, msg: "inconsistent types deduced for parameter $1",
			detail: "integer versus text", at: "$1)"},
		{sql: `SELECT $1, $1 + 1`, code: pgerr.AmbiguousParameter, msg: "inconsistent types deduced for parameter $1",
			detail: "integer versus text", at: "$1,"},
		// The left side of IN is copied for each comparison, so each copy settles its own type.
		{sql: `SELECT a FROM parfix WHERE $1 IN (a, c)`, code: pgerr.AmbiguousParameter, msg: "inconsistent types deduced for parameter $1",
			detail: "integer versus bigint", at: "$1"},
		{sql: `SELECT a FROM parfix WHERE $1 IN (a, b)`, code: pgerr.AmbiguousParameter, msg: "inconsistent types deduced for parameter $1",
			detail: "integer versus text", at: "$1"},
		{sql: `SELECT a FROM parfix WHERE $1 IN (a, '5')`, code: pgerr.AmbiguousParameter, msg: "inconsistent types deduced for parameter $1",
			detail: "integer versus text", at: "$1"},
		// A declared type is not inferred over.
		{sql: `SELECT $1 + 1`, declared: []uint32{pgoid.TEXTOID}, code: pgerr.UndefinedFunction, msg: "operator does not exist: text + integer", at: "+"},
		{sql: `SELECT a FROM parfix WHERE a = $1 AND b <> $1`, code: pgerr.UndefinedFunction, msg: "operator does not exist: text <> integer", at: "<>"},
	} {
		_, _, err := inferStatement(a, tc.sql, tc.declared)
		pe, ok := err.(*pgerr.Error)
		pos := 0
		if tc.at != "" {
			pos = strings.Index(tc.sql, tc.at) + 1
		}
		if !ok || pe.Code != tc.code || pe.Message != tc.msg || pe.Detail != tc.detail || pe.Position != pos {
			t.Errorf("%s: %#v, want %s pos=%d %q detail %q", tc.sql, err, tc.code, pos, tc.msg, tc.detail)
		}
	}
}

// TestInferParamHook: variable_coerce_param_hook on Param nodes made before any is coerced.
func TestInferParamHook(t *testing.T) {
	va := *testAnalyzer(t)
	va.VarParams = true
	p := va.state(context.Background(), "SELECT $1, $1, $1", nil, ExprKindSelectTarget)
	var params []*Param
	for _, start := range []int{7, 11, 15} {
		e, err := p.transformParamRef(&nodes.ParamRef{Number: 1, Loc: nodes.Loc{Start: start}})
		if err != nil {
			t.Fatal(err)
		}
		pm := e.(*Param)
		if pm.Type != pgoid.UNKNOWNOID || pm.TypMod != -1 || pm.Coll != 0 {
			t.Fatalf("new parameter %+v, want unknown", pm)
		}
		params = append(params, pm)
	}
	if !slices.Equal(va.ParamTypes, []uint32{pgoid.UNKNOWNOID}) {
		t.Fatalf("types %v, want [unknown]", va.ParamTypes)
	}
	// The first target type settles the parameter; the Param is changed in place, with the type's
	// collation and the leftmost location.
	e, err := p.coerceType(params[1], pgoid.UNKNOWNOID, pgoid.TEXTOID, 5, coerceImplicit, CoerceImplicitCast, 3)
	if err != nil || e != Expr(params[1]) {
		t.Fatalf("coercion gave %#v, %v, want the same Param", e, err)
	}
	if got, want := *params[1], (Param{ID: 1, Type: pgoid.TEXTOID, TypMod: -1, Coll: 100, Loc: 3}); got != want {
		t.Errorf("coerced parameter %+v, want %+v", got, want)
	}
	if !slices.Equal(va.ParamTypes, []uint32{pgoid.TEXTOID}) {
		t.Errorf("types %v, want [text]", va.ParamTypes)
	}
	// The same target again is fine; another one is 42P08 with both types.
	if _, err = p.coerceType(params[0], pgoid.UNKNOWNOID, pgoid.TEXTOID, -1, coerceImplicit, CoerceImplicitCast, -1); err != nil {
		t.Errorf("same type: %v", err)
	}
	_, err = p.coerceType(params[2], pgoid.UNKNOWNOID, pgoid.INT4OID, -1, coerceImplicit, CoerceImplicitCast, -1)
	pe, ok := err.(*pgerr.Error)
	if !ok || pe.Code != pgerr.AmbiguousParameter || pe.Message != "inconsistent types deduced for parameter $1" || pe.Detail != "text versus integer" || pe.Position != 16 {
		t.Errorf("other type: %#v, want 42P08 text versus integer at 16", err)
	}
}

// TestCheckParams: a parameter left unknown in a place where nothing coerces it, and then settled by
// a cast elsewhere, is found by check_parameter_resolution_walker wherever it stands. The unknown
// one comes first in the order of analysis (FROM, target list, WHERE, HAVING, sort, LIMIT, RETURNING).
func TestCheckParams(t *testing.T) {
	a := paramAnalyzer(t)
	const msg = "could not determine data type of parameter $1"
	for _, tc := range []struct{ place, sql, at string }{
		{"target list", `SELECT $1 IS NULL, $1::int`, "$1 IS"},
		{"WHERE", `SELECT 1 FROM parfix WHERE $1 IS NULL AND $1::int = a`, "$1 IS"},
		{"HAVING", `SELECT count(*) FROM parfix HAVING $1 IS NULL AND $1::int = 1`, "$1 IS"},
		{"JOIN ON", `SELECT 1 FROM parfix x JOIN parfix y ON $1 IS NULL AND $1::int = x.a`, "$1 IS"},
		{"FROM subquery", `SELECT $1::int FROM (SELECT $1 IS NULL) s`, "$1 IS"},
		{"FROM VALUES", `SELECT $1::int FROM (VALUES ($1 IS NULL)) v`, "$1 IS"},
		{"sublink", `SELECT (SELECT $1 IS NULL), $1::int`, "$1 IS"},
		{"WHERE sublink", `SELECT 1 FROM parfix WHERE (SELECT $1 IS NULL) AND $1::int = a`, "$1 IS"},
		{"set operation", `SELECT $1 IS NULL UNION SELECT $1::int = 1`, "$1 IS"},
		{"OFFSET", `SELECT 1 OFFSET ($1 IS NULL)::int + $1::int`, "$1 IS"},
		{"LIMIT", `SELECT 1 LIMIT ($1 IS NULL)::int + $1::int`, "$1 IS"},
		{"INSERT row", `INSERT INTO parfix (e, a) VALUES ($1 IS NULL, $1::int)`, "$1 IS"},
		{"INSERT VALUES rows", `INSERT INTO parfix (e, a) VALUES ($1 IS NULL, 1), (false, $1::int)`, "$1 IS"},
		{"DELETE WHERE", `DELETE FROM parfix WHERE $1 IS NULL AND $1::int = a`, "$1 IS"},
		{"RETURNING", `DELETE FROM parfix RETURNING $1 IS NULL, $1::int`, "$1 IS"},
		{"ON CONFLICT SET", `INSERT INTO parfix (a) VALUES (1) ON CONFLICT (a) DO UPDATE SET a = ($1 IS NULL)::int + $1::int`, "$1 IS"},
		{"ON CONFLICT WHERE", `INSERT INTO parfix (a) VALUES (1) ON CONFLICT (a) DO UPDATE SET a = 1 WHERE $1 IS NULL AND $1::int = parfix.a`, "$1 IS"},
		{"ON CONFLICT inference", `INSERT INTO parfix (a) VALUES (1) ON CONFLICT (a) WHERE $1 IS NULL AND $1::int = a DO NOTHING`, "$1 IS"},
	} {
		_, _, err := inferStatement(a, tc.sql, nil)
		pe, ok := err.(*pgerr.Error)
		pos := strings.Index(tc.sql, tc.at) + 1
		if !ok || pe.Code != pgerr.AmbiguousParameter || pe.Message != msg || pe.Position != pos {
			t.Errorf("%s: %s: %#v, want 42P08 %q at %d", tc.place, tc.sql, err, msg, pos)
		}
	}
}

// TestInferParamsOff: without VarParams a parameter beyond the types is 42P02 and the types stay.
func TestInferParamsOff(t *testing.T) {
	a := testAnalyzer(t)
	a.ParamTypes = []uint32{pgoid.INT4OID}
	_, err := qrefStatement(a, `SELECT $1, $2`)
	if pe, ok := err.(*pgerr.Error); !ok || pe.Code != pgerr.UndefinedParameter || pe.Message != "there is no parameter $2" {
		t.Errorf("got %v, want 42P02", err)
	}
	if !slices.Equal(a.ParamTypes, []uint32{pgoid.INT4OID}) {
		t.Errorf("types %v", a.ParamTypes)
	}
}

// TestInferParamMissingType: a declared type that does not exist has no collation (get_typcollation
// gives InvalidOid), and the statement is analyzed.
func TestInferParamMissingType(t *testing.T) {
	types, _, err := inferStatement(testAnalyzer(t), `SELECT $1`, []uint32{999999})
	if err != nil || !slices.Equal(types, []uint32{999999}) {
		t.Errorf("types %v, %v, want [999999]", types, err)
	}
}
