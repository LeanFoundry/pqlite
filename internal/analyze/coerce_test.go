package analyze

import (
	"context"
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
)

func dumpShape(t *testing.T, e Expr) string {
	t.Helper()
	var b strings.Builder
	if err := Dump(&b, e, false); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

func constOf(typ uint32, loc int) *Const {
	return &Const{Type: typ, TypMod: -1, Loc: loc}
}

func TestPathway(t *testing.T) {
	p := testAnalyzer(t).state(context.Background(), "", nil, ExprKindSelectTarget)
	tests := []struct {
		name           string
		target, source uint32
		cctx           coercionContext
		path           coercionPath
		fn             uint32
	}{
		{"int4 to int8 implicit", pgoid.INT8OID, pgoid.INT4OID, coerceImplicit, pathFunc, 481},
		{"int8 to int4 implicit", pgoid.INT4OID, pgoid.INT8OID, coerceImplicit, pathNone, 0},
		{"int8 to int4 assignment", pgoid.INT4OID, pgoid.INT8OID, coerceAssignment, pathFunc, 480},
		{"text to int4 explicit", pgoid.INT4OID, pgoid.TEXTOID, coerceExplicit, pathViaIO, 0},
		{"text to int4 assignment", pgoid.INT4OID, pgoid.TEXTOID, coerceAssignment, pathNone, 0},
		{"varchar to text implicit", pgoid.TEXTOID, pgoid.VARCHAROID, coerceImplicit, pathRelabel, 0},
		{"int4 to bool explicit", pgoid.BOOLOID, pgoid.INT4OID, coerceExplicit, pathFunc, 2557},
		{"int4 to bool assignment", pgoid.BOOLOID, pgoid.INT4OID, coerceAssignment, pathNone, 0},
		{"int4 to text assignment", pgoid.TEXTOID, pgoid.INT4OID, coerceAssignment, pathViaIO, 0},
		{"int4 to text implicit", pgoid.TEXTOID, pgoid.INT4OID, coerceImplicit, pathNone, 0},
		{"same type", pgoid.BPCHAROID, pgoid.BPCHAROID, coerceImplicit, pathRelabel, 0},
		{"xid to int4 explicit", pgoid.INT4OID, pgoid.XIDOID, coerceExplicit, pathNone, 0},
		{"to internal", pgoid.INTERNALOID, pgoid.INT4OID, coerceExplicit, pathNone, 0},
		{"array of int4 to array of int8 implicit", 1016, 1007, coerceImplicit, pathArray, 0},
		{"int4 array to oidvector", pgoid.OIDVECTOROID, 1007, coerceExplicit, pathNone, 0},
	}
	for _, tc := range tests {
		path, fn, err := p.findCoercionPathway(tc.target, tc.source, tc.cctx)
		if err != nil || path != tc.path || fn != tc.fn {
			t.Errorf("%s: got %v %d %v, want %v %d", tc.name, path, fn, err, tc.path, tc.fn)
		}
	}
}

func TestCanCoerce(t *testing.T) {
	p := testAnalyzer(t).state(context.Background(), "", nil, ExprKindSelectTarget)
	tests := []struct {
		name            string
		inputs, targets []uint32
		cctx            coercionContext
		want            bool
	}{
		{"unknown to anything", []uint32{pgoid.UNKNOWNOID}, []uint32{pgoid.INT4OID}, coerceImplicit, true},
		{"anything to any", []uint32{pgoid.INT4OID}, []uint32{pgoid.ANYOID}, coerceImplicit, true},
		{"int4 to internal", []uint32{pgoid.INT4OID}, []uint32{pgoid.INTERNALOID}, coerceImplicit, false},
		{"int4 to int8", []uint32{pgoid.INT4OID}, []uint32{pgoid.INT8OID}, coerceImplicit, true},
		{"int8 to int4", []uint32{pgoid.INT8OID}, []uint32{pgoid.INT4OID}, coerceImplicit, false},
		{"second argument fails", []uint32{pgoid.INT4OID, pgoid.TEXTOID}, []uint32{pgoid.INT8OID, pgoid.INT4OID}, coerceImplicit, false},
	}
	for _, tc := range tests {
		got, err := p.canCoerce(tc.inputs, tc.targets, tc.cctx)
		if err != nil || got != tc.want {
			t.Errorf("%s: got %v, %v, want %v", tc.name, got, err, tc.want)
		}
	}
}

func TestCommonType(t *testing.T) {
	const src = "SELECT CASE 1, 2, 3"
	p := testAnalyzer(t).state(context.Background(), src, nil, ExprKindSelectTarget)
	list := func(types ...uint32) []Expr {
		var l []Expr
		for i, typ := range types {
			l = append(l, constOf(typ, 7+3*i))
		}
		return l
	}
	tests := []struct {
		name  string
		types []uint32
		want  uint32
	}{
		{"all the same", []uint32{pgoid.INT4OID, pgoid.INT4OID}, pgoid.INT4OID},
		{"all unknown gives text", []uint32{pgoid.UNKNOWNOID, pgoid.UNKNOWNOID}, pgoid.TEXTOID},
		{"unknown first", []uint32{pgoid.UNKNOWNOID, pgoid.INT4OID, pgoid.UNKNOWNOID}, pgoid.INT4OID},
		{"widen", []uint32{pgoid.INT4OID, pgoid.INT8OID}, pgoid.INT8OID},
		{"do not narrow", []uint32{pgoid.INT8OID, pgoid.INT4OID}, pgoid.INT8OID},
		{"preferred wins", []uint32{pgoid.INT4OID, pgoid.FLOAT8OID}, pgoid.FLOAT8OID},
		{"preferred stays", []uint32{pgoid.FLOAT8OID, pgoid.INT4OID}, pgoid.FLOAT8OID},
	}
	for _, tc := range tests {
		got, _, err := p.selectCommonType(list(tc.types...), "CASE")
		if err != nil || got != tc.want {
			t.Errorf("%s: got %d, %v, want %d", tc.name, got, err, tc.want)
		}
	}

	// Types of different categories: an error at the later expression, or 0 when there is no context.
	if got, _, err := p.selectCommonType(list(pgoid.INT4OID, pgoid.TEXTOID), ""); err != nil || got != 0 {
		t.Errorf("no context: got %d, %v, want 0", got, err)
	}
	_, _, err := p.selectCommonType(list(pgoid.INT4OID, pgoid.TEXTOID), "CASE")
	if pe, ok := err.(*pgerr.Error); !ok || pe.Code != pgerr.DatatypeMismatch || pe.Message != "CASE types integer and text cannot be matched" || pe.Position != 11 {
		t.Errorf("category mismatch: got %#v", err)
	}

	// coerceToCommonType
	e, err := p.coerceToCommonType(constOf(pgoid.INT4OID, 7), pgoid.INT8OID, "CASE")
	if f, ok := e.(*FuncExpr); err != nil || !ok || f.FuncID != 481 || f.Format != CoerceImplicitCast || f.Loc != -1 {
		t.Errorf("coerceToCommonType int4 to int8: got %#v, %v", e, err)
	}
	_, err = p.coerceToCommonType(constOf(pgoid.TEXTOID, 7), pgoid.INT4OID, "CASE")
	if pe, ok := err.(*pgerr.Error); !ok || pe.Code != pgerr.CannotCoerce || pe.Message != "CASE could not convert type text to integer" || pe.Position != 8 {
		t.Errorf("coerceToCommonType text to int4: got %#v", err)
	}
}

// TestCoerceVar covers the casts of a column, which a recorded row needs ColumnRef for: relname::varchar(5).
func TestCoerceVar(t *testing.T) {
	p := testAnalyzer(t).state(context.Background(), "", nil, ExprKindSelectTarget)
	v := func(typ uint32, coll uint32) *Var {
		return &Var{RT: 1, Att: 2, Type: typ, TypMod: -1, Coll: coll, Loc: 7}
	}
	tests := []struct {
		name   string
		in     *Var
		target uint32
		typmod int32
		cctx   coercionContext
		want   string
	}{
		{"name to varchar(5)", v(pgoid.NAMEOID, 950), pgoid.VARCHAROID, 9, coerceExplicit,
			"FuncExpr funcid=669 funcresulttype=1043 funcretset=false funcvariadic=false funcformat=1 funccollid=0 inputcollid=0\n" +
				"  FuncExpr funcid=1401 funcresulttype=1043 funcretset=false funcvariadic=false funcformat=2 funccollid=0 inputcollid=0\n" +
				"    Var varno=1 varattno=2 vartype=19 vartypmod=-1 varcollid=950 varlevelsup=0\n" +
				"  Const consttype=23 consttypmod=-1 constcollid=0 constisnull=false\n" +
				"  Const consttype=16 consttypmod=-1 constcollid=0 constisnull=false\n"},
		{"int4 to oid", v(pgoid.INT4OID, 0), pgoid.OIDOID, -1, coerceExplicit,
			"RelabelType resulttype=26 resulttypmod=-1 resultcollid=0 relabelformat=1\n" +
				"  Var varno=1 varattno=2 vartype=23 vartypmod=-1 varcollid=0 varlevelsup=0\n"},
		{"int4 to text", v(pgoid.INT4OID, 0), pgoid.TEXTOID, -1, coerceExplicit,
			"CoerceViaIO resulttype=25 resultcollid=0 coerceformat=1\n" +
				"  Var varno=1 varattno=2 vartype=23 vartypmod=-1 varcollid=0 varlevelsup=0\n"},
	}
	for _, tc := range tests {
		e, err := p.coerceToTargetType(tc.in, ExprType(tc.in), tc.target, tc.typmod, tc.cctx, CoerceExplicitCast, 5)
		if err != nil || e == nil {
			t.Errorf("%s: got %v, %v", tc.name, e, err)
			continue
		}
		if got := dumpShape(t, e); got != tc.want {
			t.Errorf("%s:\n got:\n%s want:\n%s", tc.name, got, tc.want)
		}
	}
	// xid has no cast to int4: no coercion, no error.
	if e, err := p.coerceToTargetType(v(pgoid.XIDOID, 0), pgoid.XIDOID, pgoid.INT4OID, -1, coerceExplicit, CoerceExplicitCast, 5); e != nil || err != nil {
		t.Errorf("xid to int4: got %v, %v, want nil, nil", e, err)
	}
}
