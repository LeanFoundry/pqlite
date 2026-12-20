package pgfunc_test

import (
	"cmp"
	"math"
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgfunc"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
)

// ops are the six comparisons in the order eq, ne, lt, le, gt, ge, on a three-way result c.
var ops = [6]func(c int) bool{
	func(c int) bool { return c == 0 },
	func(c int) bool { return c != 0 },
	func(c int) bool { return c < 0 },
	func(c int) bool { return c <= 0 },
	func(c int) bool { return c > 0 },
	func(c int) bool { return c >= 0 },
}

func b2i(b bool) int64 {
	if b {
		return 1
	}
	return 0
}

// TestCrossTypeIntCompare: the six comparisons of int2/int4/int8 with each other (int.c:560-710,
// int8.c:197-480) compare the values; every function is registered, strict, and right at the ends of
// both ranges.
func TestCrossTypeIntCompare(t *testing.T) {
	type fam struct {
		oids         [6]int32
		loMin, loMax int64
		hiMin, hiMax int64
	}
	i2, i4, i8 := [2]int64{minI2, maxI2}, [2]int64{minI4, maxI4}, [2]int64{minI8, maxI8}
	fams := []fam{
		{[6]int32{pgoid.F_INT24EQ, pgoid.F_INT24NE, pgoid.F_INT24LT, pgoid.F_INT24LE, pgoid.F_INT24GT, pgoid.F_INT24GE}, i2[0], i2[1], i4[0], i4[1]},
		{[6]int32{pgoid.F_INT42EQ, pgoid.F_INT42NE, pgoid.F_INT42LT, pgoid.F_INT42LE, pgoid.F_INT42GT, pgoid.F_INT42GE}, i4[0], i4[1], i2[0], i2[1]},
		{[6]int32{pgoid.F_INT28EQ, pgoid.F_INT28NE, pgoid.F_INT28LT, pgoid.F_INT28LE, pgoid.F_INT28GT, pgoid.F_INT28GE}, i2[0], i2[1], i8[0], i8[1]},
		{[6]int32{pgoid.F_INT82EQ, pgoid.F_INT82NE, pgoid.F_INT82LT, pgoid.F_INT82LE, pgoid.F_INT82GT, pgoid.F_INT82GE}, i8[0], i8[1], i2[0], i2[1]},
		{[6]int32{pgoid.F_INT48EQ, pgoid.F_INT48NE, pgoid.F_INT48LT, pgoid.F_INT48LE, pgoid.F_INT48GT, pgoid.F_INT48GE}, i4[0], i4[1], i8[0], i8[1]},
		{[6]int32{pgoid.F_INT84EQ, pgoid.F_INT84NE, pgoid.F_INT84LT, pgoid.F_INT84LE, pgoid.F_INT84GT, pgoid.F_INT84GE}, i8[0], i8[1], i4[0], i4[1]},
	}
	var cases []fcase
	for _, f := range fams {
		as := []int64{f.loMin, -1, 0, 1, 7, f.loMax}
		bs := []int64{f.hiMin, -1, 0, 1, 7, 8, f.hiMax}
		for op, oid := range f.oids {
			for _, a := range as {
				for _, b := range bs {
					cases = append(cases, fcase{oid, args(a, b), b2i(ops[op](cmp.Compare(a, b))), ""})
				}
			}
			cases = append(cases, fcase{oid, args(nil, int64(1)), nil, ""}, fcase{oid, args(int64(1), nil), nil, ""})
		}
	}
	runCases(t, cases)
}

// TestCrossTypeFloatCompare: float48 and float84 widen the float4, then compare as float8 does
// (float.c:3949-4090; a float4 datum is stored widened): NaN is equal to itself and above everything, -0 equals 0.
func TestCrossTypeFloatCompare(t *testing.T) {
	order := func(a, b float64) int {
		switch {
		case math.IsNaN(a) && math.IsNaN(b):
			return 0
		case math.IsNaN(a):
			return 1
		case math.IsNaN(b):
			return -1
		}
		return cmp.Compare(a, b)
	}
	vals := []float64{math.NaN(), math.Inf(-1), -1.5, math.Copysign(0, -1), 0, 1.1, 1.5, math.Inf(1)}
	fams := []struct {
		oids   [6]int32
		leftF4 bool
	}{
		{[6]int32{pgoid.F_FLOAT48EQ, pgoid.F_FLOAT48NE, pgoid.F_FLOAT48LT, pgoid.F_FLOAT48LE, pgoid.F_FLOAT48GT, pgoid.F_FLOAT48GE}, true},
		{[6]int32{pgoid.F_FLOAT84EQ, pgoid.F_FLOAT84NE, pgoid.F_FLOAT84LT, pgoid.F_FLOAT84LE, pgoid.F_FLOAT84GT, pgoid.F_FLOAT84GE}, false},
	}
	var cases []fcase
	for _, f := range fams {
		for op, oid := range f.oids {
			for _, a := range vals {
				for _, b := range vals {
					x, y := a, b
					if f.leftF4 {
						x = float64(float32(a))
					} else {
						y = float64(float32(b))
					}
					cases = append(cases, fcase{oid, args(floatDatum(x), floatDatum(y)), b2i(ops[op](order(x, y))), ""})
				}
			}
			cases = append(cases, fcase{oid, args(nil, 1.0), nil, ""}, fcase{oid, args(1.0, nil), nil, ""})
		}
	}
	runCases(t, cases)
}

// floatDatum is the stored form of a float: NaN is the string "NaN".
func floatDatum(f float64) any {
	if math.IsNaN(f) {
		return "NaN"
	}
	return f
}

// TestCrossTypeNameTextCompare: name against text and text against name compare the bytes, as
// text does (varlena.c:1739-1888, name.c:200-300); a trailing blank counts.
func TestCrossTypeNameTextCompare(t *testing.T) {
	fams := [][6]int32{
		{pgoid.F_NAMEEQTEXT, pgoid.F_NAMENETEXT, pgoid.F_NAMELTTEXT, pgoid.F_NAMELETEXT, pgoid.F_NAMEGTTEXT, pgoid.F_NAMEGETEXT},
		{pgoid.F_TEXTEQNAME, pgoid.F_TEXTNENAME, pgoid.F_TEXTLTNAME, pgoid.F_TEXTLENAME, pgoid.F_TEXTGTNAME, pgoid.F_TEXTGENAME},
	}
	vals := []string{"", "a", "a ", "b", "é", "\xff", strings.Repeat("x", 63)}
	var cases []fcase
	for _, oids := range fams {
		for op, oid := range oids {
			for _, a := range vals {
				for _, b := range vals {
					cases = append(cases, fcase{oid, args(a, b), b2i(ops[op](strings.Compare(a, b))), ""})
				}
			}
			cases = append(cases, fcase{oid, args(nil, "a"), nil, ""}, fcase{oid, args("a", nil), nil, ""})
		}
	}
	runCases(t, cases)
}

// TestCrossTypeStrict: each cross-type comparison is registered as strict (pg_proc.proisstrict).
func TestCrossTypeStrict(t *testing.T) {
	for _, oid := range []int32{pgoid.F_INT24EQ, pgoid.F_INT82GE, pgoid.F_FLOAT48NE, pgoid.F_FLOAT84GE, pgoid.F_NAMEGETEXT, pgoid.F_TEXTLTNAME} {
		if _, strict, ok := pgfunc.Lookup(oid); !ok || !strict {
			t.Errorf("function %d: ok=%v strict=%v", oid, ok, strict)
		}
	}
}
