package rewrite_test

import (
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/analyze"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
	"github.com/LeanFoundry/pqlite/internal/rewrite"
)

// i2List is an ARRAY of n copies of the int2 column relnatts, which no folding can evaluate.
func i2List(n int) *analyze.ArrayExpr {
	a := &analyze.ArrayExpr{ArrayType: pgoid.INT2ARRAYOID, ElemType: pgoid.INT2OID}
	for range n {
		a.Elems = append(a.Elems, natts())
	}
	return a
}

// TestArrayConstructor: the three emission forms of ARRAY[...] (ExecEvalArrayExpr): a blob literal
// for constants, helper -50 for elements that are not, and -51 for sub-arrays; and the pieces that
// array_cat joins past SQLite's limit of 1000 function arguments.
func TestArrayConstructor(t *testing.T) {
	h := newHarness(t)
	rt := []*analyze.RangeTblEntry{pgClass}
	const from = ` FROM "pg_class" AS r1_1`
	// Constants: one literal, which reads back as the array.
	cArr := &analyze.ArrayExpr{ArrayType: pgoid.INT4ARRAYOID, ElemType: pgoid.INT4OID, Elems: []analyze.Expr{i4(1), &analyze.Const{Type: pgoid.INT4OID, IsNull: true}, i4(3)}}
	want, err := pgtypes.EncodeArray(&pgtypes.Array{ElemOID: pgoid.INT4OID, Class: pgtypes.ClassInteger, Dims: []int32{3}, Lbounds: []int32{1}, Elems: []pgtypes.Datum{int64(1), nil, int64(3)}})
	if err != nil {
		t.Fatal(err)
	}
	p, err := h.rw.Query(t.Context(), selectQ(nil, nil, cArr))
	if err != nil {
		t.Fatal(err)
	}
	rows, err := h.run(sqlOf(p))
	if err != nil || len(rows) != 1 || !strings.HasPrefix(sqlOf(p), "SELECT x'") || string(rows[0][0].([]byte)) != string(want) {
		t.Errorf("constant array: %s gives %v, %v", sqlOf(p), rows, err)
	}

	sub := func(es ...analyze.Expr) *analyze.ArrayExpr {
		return &analyze.ArrayExpr{ArrayType: pgoid.INT2ARRAYOID, ElemType: pgoid.INT2OID, Elems: es}
	}
	sub4 := func(es ...analyze.Expr) *analyze.ArrayExpr {
		return &analyze.ArrayExpr{ArrayType: pgoid.INT4ARRAYOID, ElemType: pgoid.INT4OID, Elems: es}
	}
	// Constant sub-arrays too.
	md := &analyze.ArrayExpr{ArrayType: pgoid.INT4ARRAYOID, ElemType: pgoid.INT4OID, Multidims: true, Elems: []analyze.Expr{
		sub4(i4(1), i4(2)), sub4(i4(3), i4(4)),
	}}
	if p, err = h.rw.Query(t.Context(), selectQ(nil, nil, md)); err != nil || !strings.HasPrefix(sqlOf(p), "SELECT x'") {
		t.Errorf("constant sub-arrays: %v, %v", p, err)
	}

	// An element that is not constant: helper -50, pgv for a volatile one.
	wantRuns(t, h, selectQ(rt, fromPgClass(), &analyze.ArrayExpr{ArrayType: pgoid.INT2ARRAYOID, ElemType: pgoid.INT2OID, Elems: []analyze.Expr{natts(), natts()}}),
		`SELECT pgi(-50, 21, r1_1."relnatts", r1_1."relnatts") AS c1`+from)
	wantRuns(t, h, selectQ(rt, fromPgClass(), &analyze.ArrayExpr{ArrayType: pgoid.TEXTARRAYOID, ElemType: pgoid.TEXTOID, Elems: []analyze.Expr{setConfig(), txt("a")}}),
		`SELECT pgv(-50, 25, pgv(2078, 'pqlite.x', 'y', 0), 'a') AS c1`+from)
	// Sub-arrays that are not constant: helper -51.
	wantRuns(t, h, selectQ(rt, fromPgClass(), &analyze.ArrayExpr{ArrayType: pgoid.INT2ARRAYOID, ElemType: pgoid.INT2OID, Multidims: true, Elems: []analyze.Expr{sub(natts(), natts()), sub(natts(), natts())}}),
		`SELECT pgi(-51, 21, pgi(-50, 21, r1_1."relnatts", r1_1."relnatts"), pgi(-50, 21, r1_1."relnatts", r1_1."relnatts")) AS c1`+from)

	// A constructor that fails on its constants fails when the statement runs it, not when it is planned.
	bad := &analyze.ArrayExpr{ArrayType: pgoid.INT4ARRAYOID, ElemType: pgoid.INT4OID, Multidims: true, Elems: []analyze.Expr{
		sub4(i4(1)), sub4(i4(1), i4(2)),
	}}
	if p, err = h.rw.Query(t.Context(), selectQ(nil, nil, bad)); err != nil || !strings.HasPrefix(sqlOf(p), "SELECT pgi(-51, ") {
		t.Errorf("failing constants: %v, %v", p, err)
	}

	// 250 elements are one call; 2500 are 25 pieces of 100 joined by 24 array_cat calls.
	for _, c := range []struct{ n, cats int }{{250, 0}, {998, 0}, {999, 9}, {2500, 24}} {
		p, err := h.rw.Query(t.Context(), selectQ(rt, fromPgClass(), i2List(c.n)))
		if err != nil {
			t.Fatal(err)
		}
		sql := sqlOf(p)
		if n := strings.Count(sql, "pgi(383, "); n != c.cats {
			t.Errorf("%d elements: %d array_cat calls, want %d", c.n, n, c.cats)
		}
		rows, err := h.run(sql)
		if err != nil || len(rows) == 0 {
			t.Fatalf("%d elements: %v, %v", c.n, rows, err)
		}
		a, err := pgtypes.DecodeArray(rows[0][0].([]byte))
		if err != nil || len(a.Elems) != c.n || len(a.Dims) != 1 || int(a.Dims[0]) != c.n || a.Lbounds[0] != 1 {
			t.Errorf("%d elements: %+v, %v", c.n, a, err)
		}
	}

	// Sub-arrays past the limit have no pieces: 0A000.
	big := &analyze.ArrayExpr{ArrayType: pgoid.INT2ARRAYOID, ElemType: pgoid.INT2OID, Multidims: true}
	for range 999 {
		big.Elems = append(big.Elems, sub(natts()))
	}
	_, err = h.rw.Query(t.Context(), selectQ(rt, fromPgClass(), big))
	if pe, ok := err.(*pgerr.Error); !ok || pe.Code != pgerr.FeatureNotSupported || pe.Message != "an array constructor of more than 998 arrays is not supported in pqlite yet" {
		t.Errorf("999 sub-arrays: %v", err)
	}
}

func sqlOf(p *rewrite.Plan) string { return p.Steps[0].(rewrite.ExecSQL).SQL }
