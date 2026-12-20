package pgfunc_test

import (
	"math"
	"reflect"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgfunc"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

const (
	maxI2, minI2 = math.MaxInt16, math.MinInt16
	maxI4, minI4 = math.MaxInt32, math.MinInt32
	maxI8, minI8 = math.MaxInt64, math.MinInt64
)

// fcase is one call of a function: the Datums it gets and either the Datum it returns or the
// SQLSTATE and message of the error it raises ("22003 integer out of range"). When expected
// values come from a golden file or from the PostgreSQL source, the table says so.
type fcase struct {
	oid  int32
	args []pgtypes.Datum
	want pgtypes.Datum
	err  string
}

func runCases(t *testing.T, cases []fcase) {
	t.Helper()
	ctx := &pgfunc.Ctx{Env: pgtypes.DefaultEnv()}
	for _, c := range cases {
		got, ok, err := ctx.Call(uint32(c.oid), 0, c.args)
		if !ok {
			t.Errorf("function %d(%v): not registered", c.oid, c.args)
			continue
		}
		if c.err != "" {
			if pe, isPg := err.(*pgerr.Error); !isPg || pe.Code+" "+pe.Message != c.err {
				t.Errorf("function %d(%v) = %v, %v; want error %q", c.oid, c.args, got, err, c.err)
			}
			continue
		}
		if err != nil || !reflect.DeepEqual(got, c.want) {
			t.Errorf("function %d(%v) = %#v, %v; want %#v", c.oid, c.args, got, err, c.want)
		}
	}
}

// args builds an argument list.
func args(a ...pgtypes.Datum) []pgtypes.Datum { return a }

const (
	errI4  = "22003 integer out of range"
	errI2  = "22003 smallint out of range"
	errI8  = "22003 bigint out of range"
	errDiv = "22012 division by zero"
)
