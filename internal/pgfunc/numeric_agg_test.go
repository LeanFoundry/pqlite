package pgfunc_test

import (
	"math"
	"reflect"
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgfunc"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

// numAggOIDs are the pg_proc OIDs of the aggregates of Part G (D14), by aggregate name and the
// argument type: int2, int4, int8, numeric.
var numAggOIDs = map[string][4]int32{
	"sum":         {pgoid.F_SUM_INT2, pgoid.F_SUM_INT4, pgoid.F_SUM_INT8, pgoid.F_SUM_NUMERIC},
	"avg":         {pgoid.F_AVG_INT2, pgoid.F_AVG_INT4, pgoid.F_AVG_INT8, pgoid.F_AVG_NUMERIC},
	"var_pop":     {pgoid.F_VAR_POP_INT2, pgoid.F_VAR_POP_INT4, pgoid.F_VAR_POP_INT8, pgoid.F_VAR_POP_NUMERIC},
	"var_samp":    {pgoid.F_VAR_SAMP_INT2, pgoid.F_VAR_SAMP_INT4, pgoid.F_VAR_SAMP_INT8, pgoid.F_VAR_SAMP_NUMERIC},
	"variance":    {pgoid.F_VARIANCE_INT2, pgoid.F_VARIANCE_INT4, pgoid.F_VARIANCE_INT8, pgoid.F_VARIANCE_NUMERIC},
	"stddev_pop":  {pgoid.F_STDDEV_POP_INT2, pgoid.F_STDDEV_POP_INT4, pgoid.F_STDDEV_POP_INT8, pgoid.F_STDDEV_POP_NUMERIC},
	"stddev_samp": {pgoid.F_STDDEV_SAMP_INT2, pgoid.F_STDDEV_SAMP_INT4, pgoid.F_STDDEV_SAMP_INT8, pgoid.F_STDDEV_SAMP_NUMERIC},
	"stddev":      {pgoid.F_STDDEV_INT2, pgoid.F_STDDEV_INT4, pgoid.F_STDDEV_INT8, pgoid.F_STDDEV_NUMERIC},
}

// numAggCols are the columns of table num_a of tests/golden/types/numeric/agg.sql, by row.
var numAggCols = struct{ i2, i4, i8, n []pgtypes.Datum }{
	i2: []pgtypes.Datum{int64(1), int64(-2), int64(3), int64(4), nil},
	i4: []pgtypes.Datum{int64(10), int64(20), int64(30), int64(40), nil},
	i8: []pgtypes.Datum{int64(10000000000), int64(-5), int64(7), int64(math.MaxInt64), nil},
	n:  []pgtypes.Datum{"1.5", "2.25", "0.125", "3", nil},
}

// numAggRows picks the rows with the given 1-based ids from column col (0 int2, 1 int4, 2 int8,
// 3 numeric) of num_a.
func numAggRows(col int, ids []int) (rows []pgtypes.Datum) {
	src := [][]pgtypes.Datum{numAggCols.i2, numAggCols.i4, numAggCols.i8, numAggCols.n}[col]
	for _, id := range ids {
		rows = append(rows, src[id-1])
	}
	return
}

// TestNumericAggregates replays the aggregates of agg.sql that have no NaN or infinity, with the
// texts of agg.out (recorded on PostgreSQL 18.7). A row of the table is one aggregate over
// the four columns (int2, int4, int8, numeric) of the rows with the listed ids.
func TestNumericAggregates(t *testing.T) {
	all := []int{1, 2, 3, 4, 5}
	for _, c := range []struct {
		name string
		ids  []int
		cols []int // the columns that want covers, from int2
		want []pgtypes.Datum
	}{
		{"sum", all, []int{0, 1, 2, 3}, []pgtypes.Datum{int64(6), int64(100), "9223372046854775809", "6.875"}},
		{"avg", all, []int{0, 1, 2, 3}, []pgtypes.Datum{"1.5000000000000000", "25.0000000000000000", "2305843011713693952", "1.7187500000000000"}},
		{"var_pop", all, []int{0, 1, 2, 3}, []pgtypes.Datum{"5.2500000000000000", "125.0000000000000000", "15950735937889775441762607439079900051", "1.1279296875000000"}},
		{"var_samp", all, []int{0, 1, 2, 3}, []pgtypes.Datum{"7.0000000000000000", "166.6666666666666667", "21267647917186367255683476585439866734", "1.5039062500000000"}},
		{"variance", all, []int{0, 1, 2, 3}, []pgtypes.Datum{"7.0000000000000000", "166.6666666666666667", "21267647917186367255683476585439866734", "1.5039062500000000"}},
		{"stddev_pop", all, []int{0, 1, 2, 3}, []pgtypes.Datum{"2.2912878474779200", "11.1803398874989485", "3993837244792253104", "1.0620403417479018"}},
		{"stddev_samp", all, []int{0, 1, 2, 3}, []pgtypes.Datum{"2.6457513110645906", "12.9099444873580563", "4611686016760721239", "1.2263385543967865"}},
		{"stddev", all, []int{0, 1, 2, 3}, []pgtypes.Datum{"2.6457513110645906", "12.9099444873580563", "4611686016760721239", "1.2263385543967865"}},
		// empty input and only NULLs: NULL
		{"sum", nil, []int{0, 1, 2, 3}, []pgtypes.Datum{nil, nil, nil, nil}},
		{"avg", nil, []int{0, 1, 2, 3}, []pgtypes.Datum{nil, nil, nil, nil}},
		{"var_pop", nil, []int{0, 1, 2, 3}, []pgtypes.Datum{nil, nil, nil, nil}},
		{"stddev_pop", nil, []int{0, 1, 2, 3}, []pgtypes.Datum{nil, nil, nil, nil}},
		{"var_samp", nil, []int{0, 1, 2, 3}, []pgtypes.Datum{nil, nil, nil, nil}},
		{"stddev_samp", nil, []int{0, 1, 2, 3}, []pgtypes.Datum{nil, nil, nil, nil}},
		{"sum", []int{5}, []int{3, 0}, []pgtypes.Datum{nil, nil}},
		{"avg", []int{5}, []int{3}, []pgtypes.Datum{nil}},
		{"var_pop", []int{5}, []int{3}, []pgtypes.Datum{nil}},
		{"stddev_samp", []int{5}, []int{1}, []pgtypes.Datum{nil}},
		// one row: the population functions give 0, the sample functions NULL
		{"sum", []int{1}, []int{0, 2, 3}, []pgtypes.Datum{int64(1), "10000000000", "1.5"}},
		{"avg", []int{1}, []int{1, 3}, []pgtypes.Datum{"10.0000000000000000", "1.50000000000000000000"}},
		{"var_pop", []int{1}, []int{0, 3}, []pgtypes.Datum{"0", "0"}},
		{"stddev_pop", []int{1}, []int{0, 3}, []pgtypes.Datum{"0", "0"}},
		{"var_samp", []int{1}, []int{1, 3}, []pgtypes.Datum{nil, nil}},
		{"variance", []int{1}, []int{2}, []pgtypes.Datum{nil}},
		{"stddev_samp", []int{1}, []int{2, 3}, []pgtypes.Datum{nil, nil}},
		{"stddev", []int{1}, []int{3}, []pgtypes.Datum{nil}},
		// two rows
		{"var_pop", []int{1, 2}, []int{3}, []pgtypes.Datum{"0.14062500000000000000"}},
		{"var_samp", []int{1, 2}, []int{3, 1}, []pgtypes.Datum{"0.28125000000000000000", "50.0000000000000000"}},
		{"stddev_pop", []int{1, 2}, []int{3}, []pgtypes.Datum{"0.37500000000000000000"}},
		{"stddev_samp", []int{1, 2}, []int{3, 0}, []pgtypes.Datum{"0.53033008588991064330", "2.1213203435596426"}},
		// display scale of the result
		{"sum", []int{1, 3}, []int{3}, []pgtypes.Datum{"1.625"}},
		{"avg", []int{1, 3}, []int{3}, []pgtypes.Datum{"0.81250000000000000000"}},
		{"sum", []int{4}, []int{3}, []pgtypes.Datum{"3"}},
		{"avg", []int{4}, []int{3}, []pgtypes.Datum{"3.0000000000000000"}},
		// FILTER: the aggregate sees only the rows that pass
		{"sum", []int{3, 4, 5}, []int{3}, []pgtypes.Datum{"3.125"}},
		{"avg", []int{2, 3, 4}, []int{1}, []pgtypes.Datum{"30.0000000000000000"}},
		{"sum", []int{1}, []int{3}, []pgtypes.Datum{"1.5"}},
		// GROUP BY id % 2
		{"sum", []int{2, 4}, []int{0, 2, 3}, []pgtypes.Datum{int64(2), "9223372036854775802", "5.25"}},
		{"avg", []int{2, 4}, []int{3}, []pgtypes.Datum{"2.6250000000000000"}},
		{"sum", []int{1, 3, 5}, []int{0, 2, 3}, []pgtypes.Datum{int64(4), "10000000007", "1.625"}},
		{"var_pop", []int{2, 4}, []int{3}, []pgtypes.Datum{"0.14062500000000000000"}},
		{"var_samp", []int{2, 4}, []int{3}, []pgtypes.Datum{"0.28125000000000000000"}},
		{"var_pop", []int{1, 3, 5}, []int{3}, []pgtypes.Datum{"0.47265625000000000000"}},
		{"var_samp", []int{1, 3, 5}, []int{3}, []pgtypes.Datum{"0.94531250000000000000"}},
		{"stddev_pop", []int{2, 4}, []int{1}, []pgtypes.Datum{"10.0000000000000000"}},
		{"stddev_samp", []int{2, 4}, []int{1}, []pgtypes.Datum{"14.1421356237309505"}},
	} {
		oids := numAggOIDs[c.name]
		for k, col := range c.cols {
			rows := numAggRows(col, c.ids)
			if got := aggValue(t, oids[col], rows...); !reflect.DeepEqual(got, c.want[k]) {
				t.Errorf("%s(%s) over ids %v = %#v; want %#v", c.name, numAggTypes[col], c.ids, got, c.want[k])
			}
		}
	}
}

var numAggTypes = [4]string{"int2", "int4", "int8", "numeric"}

// TestNumericMinMax is min(numeric) and max(numeric), numeric_smaller and numeric_larger: they
// compare by value, not by text, and a tie gives the later value.
func TestNumericMinMax(t *testing.T) {
	for _, c := range []struct {
		rows     []pgtypes.Datum
		min, max pgtypes.Datum
	}{
		{[]pgtypes.Datum{"1.5", "2.25", "0.125", "3", nil}, "0.125", "3"},
		{[]pgtypes.Datum{"9", "10", "-2", "-10"}, "-10", "10"}, // by text, "9" > "10"
		{[]pgtypes.Datum{"1.0", "1.00", "1"}, "1", "1"},        // ties give the later value
		{[]pgtypes.Datum{"1.00", "1.0"}, "1.0", "1.0"},
		{[]pgtypes.Datum{nil, "5"}, "5", "5"},
		{[]pgtypes.Datum{nil, nil}, nil, nil},
		{nil, nil, nil},
		// NaN is larger than every number, infinity included
		{[]pgtypes.Datum{"1", "NaN"}, "1", "NaN"},
		{[]pgtypes.Datum{"Infinity", "-Infinity"}, "-Infinity", "Infinity"},
		{[]pgtypes.Datum{"NaN", "Infinity", "1"}, "1", "NaN"},
		{[]pgtypes.Datum{"-Infinity", "2"}, "-Infinity", "2"},
	} {
		if got := aggValue(t, pgoid.F_MIN_NUMERIC, c.rows...); !reflect.DeepEqual(got, c.min) {
			t.Errorf("min(numeric) over %v = %#v; want %#v", c.rows, got, c.min)
		}
		if got := aggValue(t, pgoid.F_MAX_NUMERIC, c.rows...); !reflect.DeepEqual(got, c.max) {
			t.Errorf("max(numeric) over %v = %#v; want %#v", c.rows, got, c.max)
		}
	}
}

// TestAggNaNInfinity replays the NaN and infinity groups of agg.sql (num_sp, agg.out): the grouping
// is by the rows listed.
func TestAggNaNInfinity(t *testing.T) {
	n := func(v ...string) (rows []pgtypes.Datum) {
		for _, s := range v {
			rows = append(rows, s)
		}
		return
	}
	for _, c := range []struct {
		rows                                   []pgtypes.Datum
		sum, avg, min, max                     pgtypes.Datum
		varPop, varSamp, stddevPop, stddevSamp pgtypes.Datum
	}{
		{n("1", "NaN"), "NaN", "NaN", "1", "NaN", "NaN", "NaN", "NaN", "NaN"},
		{n("1", "Infinity"), "Infinity", "Infinity", "1", "Infinity", "NaN", "NaN", "NaN", "NaN"},
		{n("Infinity", "-Infinity"), "NaN", "NaN", "-Infinity", "Infinity", "NaN", "NaN", "NaN", "NaN"},
		{n("Infinity"), "Infinity", "Infinity", "Infinity", "Infinity", "NaN", nil, "NaN", nil},
		{n("-Infinity", "2"), "-Infinity", "-Infinity", "-Infinity", "2", "NaN", "NaN", "NaN", "NaN"},
		{n("NaN"), "NaN", "NaN", "NaN", "NaN", "NaN", nil, "NaN", nil},
		{n("1", "2", "NaN", "Infinity"), "NaN", "NaN", "1", "NaN", "NaN", "NaN", "NaN", "NaN"},
		{n("Infinity", "Infinity"), "Infinity", "Infinity", "Infinity", "Infinity", "NaN", "NaN", "NaN", "NaN"},
		{n("1.5"), "1.5", "1.50000000000000000000", "1.5", "1.5", "0", nil, "0", nil},
	} {
		for _, a := range []struct {
			oid  int32
			want pgtypes.Datum
		}{
			{pgoid.F_SUM_NUMERIC, c.sum}, {pgoid.F_AVG_NUMERIC, c.avg},
			{pgoid.F_MIN_NUMERIC, c.min}, {pgoid.F_MAX_NUMERIC, c.max},
			{pgoid.F_VAR_POP_NUMERIC, c.varPop}, {pgoid.F_VAR_SAMP_NUMERIC, c.varSamp},
			{pgoid.F_STDDEV_POP_NUMERIC, c.stddevPop}, {pgoid.F_STDDEV_SAMP_NUMERIC, c.stddevSamp},
		} {
			if got := aggValue(t, a.oid, c.rows...); !reflect.DeepEqual(got, a.want) {
				t.Errorf("aggregate %d over %v = %#v; want %#v", a.oid, c.rows, got, a.want)
			}
		}
	}
}

// TestAggBigint is the "large values" part of agg.sql: the sums of bigints, integers and smallints
// do not overflow, and the averages and deviations are PostgreSQL's.
func TestAggBigint(t *testing.T) {
	i8 := []pgtypes.Datum{int64(math.MaxInt64), int64(math.MaxInt64), int64(math.MinInt64), int64(1)}
	i4 := []pgtypes.Datum{int64(math.MaxInt32), int64(math.MaxInt32), int64(math.MinInt32), int64(1)}
	i2 := []pgtypes.Datum{int64(math.MaxInt16), int64(math.MaxInt16), int64(math.MinInt16), int64(1)}
	for _, c := range []struct {
		oid  int32
		rows []pgtypes.Datum
		want pgtypes.Datum
	}{
		{pgoid.F_SUM_INT8, i8, "9223372036854775807"},
		{pgoid.F_AVG_INT8, i8, "2305843009213693952"},
		{pgoid.F_SUM_INT4, i4, int64(2147483647)},
		{pgoid.F_AVG_INT4, i4, "536870911.75000000"},
		{pgoid.F_SUM_INT2, i2, int64(32767)},
		{pgoid.F_AVG_INT2, i2, "8191.7500000000000000"},
		{pgoid.F_VAR_POP_INT8, i8, "58486031814536298399697060120087232513"},
		{pgoid.F_VAR_SAMP_INT8, i8, "77981375752715064532929413493449643350"},
		{pgoid.F_STDDEV_POP_INT8, i8, "7647616087025832026"},
		{pgoid.F_STDDEV_SAMP_INT8, i8, "8830706413006553154"},
		{pgoid.F_VAR_POP_INT4, i4, "3170534135789780993"},
		{pgoid.F_STDDEV_POP_INT2, i2, "27169.26264527"},
	} {
		if got := aggValue(t, c.oid, c.rows...); !reflect.DeepEqual(got, c.want) {
			t.Errorf("aggregate %d = %#v; want %#v", c.oid, got, c.want)
		}
	}
}

// TestNumericAggRegistered checks that every aggregate of D14 is registered, so a golden file that
// uses one does not reach the 0A000 of the rewriter.
func TestNumericAggRegistered(t *testing.T) {
	for name, oids := range numAggOIDs {
		for i, oid := range oids {
			if _, ok := pgfunc.LookupAgg(int64(oid)); !ok {
				t.Errorf("%s(%s) (%d): not registered", name, numAggTypes[i], oid)
			}
		}
	}
	for _, oid := range []int32{pgoid.F_MIN_NUMERIC, pgoid.F_MAX_NUMERIC} {
		if _, ok := pgfunc.LookupAgg(int64(oid)); !ok {
			t.Errorf("aggregate %d: not registered", oid)
		}
	}
}

// TestAggRunningSumLimits checks that only the final value is held to the limits of the stored
// format, as in PostgreSQL (accum_sum_add has none; make_result checks the result). The cases were
// recorded on PostgreSQL 18.7.
func TestAggRunningSumLimits(t *testing.T) {
	str := func(d pgtypes.Datum) string {
		s, _ := d.(string)
		return s
	}
	// the sum of squares has weight above 32767
	big := "1" + strings.Repeat("0", 70000)
	if got := aggValue(t, pgoid.F_VAR_POP_NUMERIC, big); got != "0" {
		t.Errorf("var_pop(1e70000) = %#v; want 0", got)
	}
	// the sum of squares has a display scale above 16383
	tiny := "0." + strings.Repeat("0", 8191) + "1"
	for _, oid := range []int32{pgoid.F_VAR_POP_NUMERIC, pgoid.F_VAR_SAMP_NUMERIC, pgoid.F_STDDEV_NUMERIC} {
		if got := aggValue(t, oid, tiny, tiny); got != "0" {
			t.Errorf("aggregate %d over two copies of 1e-8192 = %#v; want 0", oid, got)
		}
	}
	// the text of the result is "0." and 1000 zeros
	if got := str(aggValue(t, pgoid.F_VAR_SAMP_NUMERIC, tiny, "0."+strings.Repeat("0", 8191)+"2")); len(got) != 1002 {
		t.Errorf("var_samp(x, 2x) has %d characters; want 1002", len(got))
	}
	// M + M does not fit, M + M - M does
	m := strings.Repeat("9", 131072)
	if got := aggValue(t, pgoid.F_SUM_NUMERIC, m, m, "-"+m); got != m {
		t.Errorf("sum(M, M, -M) != M")
	}
}
