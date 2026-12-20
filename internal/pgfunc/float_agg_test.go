package pgfunc_test

import (
	"math"
	"reflect"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgfunc"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

// The expected values were read from a PostgreSQL 18.7 (postgres:18-bookworm); the C code is
// float.c (float8_accum and the final functions at 2883-3320).

// floatAggOIDs holds the float4 and the float8 aggregate of each name.
var floatAggOIDs = map[string][2]int32{
	"sum":         {pgoid.F_SUM_FLOAT4, pgoid.F_SUM_FLOAT8},
	"avg":         {pgoid.F_AVG_FLOAT4, pgoid.F_AVG_FLOAT8},
	"var_pop":     {pgoid.F_VAR_POP_FLOAT4, pgoid.F_VAR_POP_FLOAT8},
	"var_samp":    {pgoid.F_VAR_SAMP_FLOAT4, pgoid.F_VAR_SAMP_FLOAT8},
	"variance":    {pgoid.F_VARIANCE_FLOAT4, pgoid.F_VARIANCE_FLOAT8},
	"stddev_pop":  {pgoid.F_STDDEV_POP_FLOAT4, pgoid.F_STDDEV_POP_FLOAT8},
	"stddev_samp": {pgoid.F_STDDEV_SAMP_FLOAT4, pgoid.F_STDDEV_SAMP_FLOAT8},
	"stddev":      {pgoid.F_STDDEV_FLOAT4, pgoid.F_STDDEV_FLOAT8},
}

// aggResult feeds the rows to the aggregate (inside DISTINCT if distinct) and returns its Value or
// the first error.
func aggResult(oid int32, distinct bool, rows []pgtypes.Datum) (pgtypes.Datum, error) {
	mk, ok := pgfunc.LookupAgg(int64(oid))
	if !ok {
		return nil, pgerr.New(pgerr.InternalError, "aggregate %d: not registered", oid)
	}
	ctx := &pgfunc.Ctx{Env: pgtypes.DefaultEnv()}
	a := mk()
	if distinct {
		a = pgfunc.DistinctAgg(a) // the rows arrive sorted by their one key, which is the value
	}
	for _, r := range rows {
		in := args(r)
		if distinct {
			in = args(int64(1), r, r)
		}
		if err := a.Step(ctx, in); err != nil {
			return nil, err
		}
	}
	return a.Value(ctx)
}

func TestFloatAggs(t *testing.T) {
	// The columns are sum, avg, var_pop, var_samp, stddev_pop and stddev_samp; variance is var_samp
	// and stddev is stddev_samp.
	names := []string{"sum", "avg", "var_pop", "var_samp", "stddev_pop", "stddev_samp"}
	for _, c := range []struct {
		name string
		rows []pgtypes.Datum
		want []pgtypes.Datum
	}{
		{"values with a NULL", args(1.5, 2.25, nil, 10.0, -3.125),
			args(10.625, 2.65625, 22.2138671875, 29.618489583333332, 4.713158939342063, 5.442287164725262)},
		{"one value", args(7.0), args(7.0, 7.0, 0.0, nil, 0.0, nil)},
		{"no row", nil, args(nil, nil, nil, nil, nil, nil)},
		{"only NULLs", args(nil, nil), args(nil, nil, nil, nil, nil, nil)},
		{"NaN", args(nan, 1.0), args(nan, nan, nan, nan, nan, nan)},
		{"one NaN", args(nan), args(nan, nan, nan, nil, nan, nil)},
		{"Inf", args(inf, 1.0), args(inf, inf, nan, nan, nan, nan)},
		{"one Inf", args(inf), args(inf, inf, nan, nil, nan, nil)},
		{"Inf and -Inf", args(inf, ninf), args(nan, nan, nan, nan, nan, nan)},
		{"-Inf in the middle", args(1.0, ninf, 2.0), args(ninf, ninf, nan, nan, nan, nan)},
	} {
		for i, name := range names {
			oids := []int32{floatAggOIDs[name][1]}
			switch name {
			case "var_samp":
				oids = append(oids, floatAggOIDs["variance"][1])
			case "stddev_samp":
				oids = append(oids, floatAggOIDs["stddev"][1])
			}
			for _, oid := range oids {
				if got, err := aggResult(oid, false, c.rows); err != nil || !reflect.DeepEqual(got, c.want[i]) {
					t.Errorf("aggregate %d (%s) over %s %v = %#v, %v; want %#v", oid, name, c.name, c.rows, got, err, c.want[i])
				}
			}
		}
	}

	// float4 input gives the same results: sum is a float4, the others are float8.
	f4 := func(v float64) pgtypes.Datum { return float64(float32(v)) }
	rows4 := args(f4(1.5), f4(2.25), nil, f4(10), f4(-3.125))
	for i, want := range args(10.625, 2.65625, 22.2138671875, 29.618489583333332, 4.713158939342063, 5.442287164725262) {
		if got, err := aggResult(floatAggOIDs[names[i]][0], false, rows4); err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%s over float4 values = %#v, %v; want %#v", names[i], got, err, want)
		}
	}
	for _, c := range []struct {
		oid  int32
		rows []pgtypes.Datum
		want pgtypes.Datum
	}{
		{pgoid.F_SUM_FLOAT4, args(f4(0.1), f4(0.2), f4(0.3)), f4(0.6)}, // 0.6, not the float8 sum of the three
		{pgoid.F_VAR_SAMP_FLOAT4, args(f4(0.1), f4(0.2), f4(0.3), f4(1e16), f4(-1e16)), 5.000000272564228e+31},
		{pgoid.F_AVG_FLOAT4, args(f4(0.1), f4(0.2), f4(0.3), f4(1e16), f4(-1e16)), 0.0},
		{pgoid.F_VAR_SAMP_FLOAT8, args(0.1, 0.2, 0.3, 1e16, -1e16), 5e+31},
		{pgoid.F_VAR_POP_FLOAT8, args(0.1, 0.2, 0.3, 1e16, -1e16), 4.0000000000000003e+31},
		{pgoid.F_STDDEV_POP_FLOAT8, args(0.1, 0.2, 0.3, 1e16, -1e16), 6.324555320336759e+15},
	} {
		if got, err := aggResult(c.oid, false, c.rows); err != nil || !reflect.DeepEqual(got, c.want) {
			t.Errorf("aggregate %d over %v = %#v, %v; want %#v", c.oid, c.rows, got, err, c.want)
		}
	}
}

// TestFloatAggOverflow: finite inputs with an infinite result are an overflow, as in float8_pl,
// float4_pl and float8_accum; an infinite input is not.
func TestFloatAggOverflow(t *testing.T) {
	over := "22003 value out of range: overflow"
	f4 := func(v float64) pgtypes.Datum { return float64(float32(v)) }
	for _, c := range []struct {
		oid  int32
		rows []pgtypes.Datum
		want pgtypes.Datum
		err  string
	}{
		{pgoid.F_SUM_FLOAT8, args(1e308, 1e308), nil, over},
		{pgoid.F_SUM_FLOAT4, args(f4(3e38), f4(3e38)), nil, over},
		{pgoid.F_AVG_FLOAT8, args(1e308, 1e308), nil, over},
		{pgoid.F_VAR_POP_FLOAT8, args(1e308, -1e308), nil, over},
		{pgoid.F_STDDEV_SAMP_FLOAT8, args(1e308, -1e308), nil, over},
		{pgoid.F_SUM_FLOAT8, args(1e308, inf, 1e308), inf, ""},
		{pgoid.F_AVG_FLOAT8, args(1e308, inf, 1e308), inf, ""},
		{pgoid.F_SUM_FLOAT4, args(f4(3e38), inf), inf, ""},
		{pgoid.F_SUM_FLOAT4, args(nan), nan, ""},
	} {
		got, err := aggResult(c.oid, false, c.rows)
		if c.err != "" {
			if pe, ok := err.(*pgerr.Error); !ok || pe.Code+" "+pe.Message != c.err {
				t.Errorf("aggregate %d over %v = %#v, %v; want error %q", c.oid, c.rows, got, err, c.err)
			}
		} else if err != nil || !reflect.DeepEqual(got, c.want) {
			t.Errorf("aggregate %d over %v = %#v, %v; want %#v", c.oid, c.rows, got, err, c.want)
		}
	}
}

// TestFloatAggDistinct: a row with the key of the row before it is skipped, as for every aggregate.
func TestFloatAggDistinct(t *testing.T) {
	rows := args(1.0, 1.0, 2.0, 4.0, 4.0)
	for _, c := range []struct {
		oid  int32
		want pgtypes.Datum
	}{
		{pgoid.F_SUM_FLOAT8, 7.0},
		{pgoid.F_AVG_FLOAT8, 2.3333333333333335},
		{pgoid.F_VAR_SAMP_FLOAT8, 2.3333333333333335},
	} {
		if got, err := aggResult(c.oid, true, rows); err != nil || got != c.want {
			t.Errorf("aggregate %d DISTINCT = %#v, %v; want %#v", c.oid, got, err, c.want)
		}
	}
}

func TestFloatLargerSmaller(t *testing.T) {
	negZero := math.Copysign(0, -1)
	runCases(t, []fcase{
		{pgoid.F_FLOAT8LARGER, args(1.0, nan), nan, ""}, // NaN is the greatest
		{pgoid.F_FLOAT8LARGER, args(nan, 1.0), nan, ""},
		{pgoid.F_FLOAT8LARGER, args(1.0, 2.0), 2.0, ""},
		{pgoid.F_FLOAT8LARGER, args(inf, nan), nan, ""},
		{pgoid.F_FLOAT8SMALLER, args(nan, 1.0), 1.0, ""},
		{pgoid.F_FLOAT8SMALLER, args(1.0, nan), 1.0, ""},
		{pgoid.F_FLOAT8SMALLER, args(2.0, 1.0), 1.0, ""},
		{pgoid.F_FLOAT8SMALLER, args(nan, nan), nan, ""},
		{pgoid.F_FLOAT4LARGER, args(1.5, 2.5), 2.5, ""},
		{pgoid.F_FLOAT4SMALLER, args(1.5, 2.5), 1.5, ""},
		{pgoid.F_FLOAT4LARGER, args(nan, ninf), nan, ""},
		{pgoid.F_FLOAT4SMALLER, args(nan, ninf), ninf, ""},
		{pgoid.F_FLOAT8LARGER, args(0.0, negZero), negZero, ""}, // equal values give the second
		{pgoid.F_FLOAT8SMALLER, args(negZero, 0.0), 0.0, ""},
	})
}

func TestFloatAggsRegistered(t *testing.T) {
	for name, oids := range floatAggOIDs {
		for i, oid := range oids {
			if _, ok := pgfunc.LookupAgg(int64(oid)); !ok {
				t.Errorf("%s (%d, float%d): not registered", name, oid, 4+4*i)
			}
		}
	}
}
