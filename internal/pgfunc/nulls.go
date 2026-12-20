package pgfunc

import (
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

func init() {
	// pg_num_nulls and pg_num_nonnulls (misc.c:162, :178) are VARIADIC "any" and not strict. This is
	// the call with separate arguments; the rewriter sends a VARIADIC array to helper -48.
	RegisterNonStrict(pgoid.F_NUM_NULLS, func(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
		return int64(countNils(args)), nil
	})
	RegisterNonStrict(pgoid.F_NUM_NONNULLS, func(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
		return int64(len(args) - countNils(args)), nil
	})
}

func countNils(args []pgtypes.Datum) int {
	n := 0
	for _, a := range args {
		if a == nil {
			n++
		}
	}
	return n
}

// numNulls is helper -48, count_nulls for a VARIADIC array (misc.c:82): the first argument is 1 for
// num_nulls and 0 for num_nonnulls, the second the array. A NULL array gives NULL.
func numNulls(args []pgtypes.Datum) (pgtypes.Datum, error) {
	if len(args) != 2 {
		return nil, pgerr.New(pgerr.InternalError, "helper %d takes two arguments", HelperNumNulls)
	}
	which, ok := args[0].(int64)
	if !ok {
		return nil, pgerr.New(pgerr.InternalError, "helper %d: %T is not an integer", HelperNumNulls, args[0])
	}
	if args[1] == nil {
		return nil, nil
	}
	r, err := readerOf(args, 1)
	if err != nil {
		return nil, err
	}
	if which == 1 {
		return int64(r.Nulls), nil
	}
	return int64(r.N - r.Nulls), nil
}
