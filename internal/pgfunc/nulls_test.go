package pgfunc_test

import (
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgfunc"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
)

func TestNumNulls(t *testing.T) {
	// pg_num_nulls and pg_num_nonnulls (misc.c:162, :178), separate arguments: they are not strict,
	// and an array argument counts as one value. Golden: ddl/num_nulls.
	runCases(t, []fcase{
		{pgoid.F_NUM_NONNULLS, args(int64(1), nil, "a"), int64(2), ""},
		{pgoid.F_NUM_NULLS, args(int64(1), nil, "a"), int64(1), ""},
		{pgoid.F_NUM_NONNULLS, args(nil), int64(0), ""},
		{pgoid.F_NUM_NULLS, args(nil), int64(1), ""},
		{pgoid.F_NUM_NULLS, args(nil, nil, nil, int64(1)), int64(3), ""},
		{pgoid.F_NUM_NONNULLS, args(intArray(t, nil, nil)), int64(1), ""},
	})
}

func TestHelperNumNulls(t *testing.T) {
	// -48: the VARIADIC array form (count_nulls, misc.c:82): the elements of the array are counted,
	// and a NULL array gives NULL. The first argument is 1 for num_nulls and 0 for num_nonnulls.
	arr := intArray(t, int64(1), nil, int64(3), nil, nil)
	runHelpers(t, &pgfunc.Ctx{}, []hcase{
		{pgfunc.HelperNumNulls, args(int64(1), arr), int64(3), ""},
		{pgfunc.HelperNumNulls, args(int64(0), arr), int64(2), ""},
		{pgfunc.HelperNumNulls, args(int64(1), intArray(t)), int64(0), ""},
		{pgfunc.HelperNumNulls, args(int64(0), intArray(t)), int64(0), ""},
		{pgfunc.HelperNumNulls, args(int64(1), nil), nil, ""},
		{pgfunc.HelperNumNulls, args(int64(0), nil), nil, ""},
	})
}
