package pgfunc

import (
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

// What HelperWindowArg checks, its first argument.
const (
	WindowNtile    = 0 // the bucket count of ntile
	WindowNthValue = 1 // the position of nth_value
)

// windowArg is HelperWindowArg(what, value): the argument of ntile or nth_value, checked where
// PostgreSQL checks it, when the function runs for a row (ntile at windowfuncs.c:440, nth_value at
// :704). It gives the value, or 1 for NULL, because PostgreSQL gives NULL for a NULL argument without
// the check, and the rewriter makes that NULL itself.
func windowArg(args []pgtypes.Datum) (pgtypes.Datum, error) {
	if len(args) != 2 {
		return nil, badArgs(HelperWindowArg, "two arguments")
	}
	what, ok := args[0].(int64)
	if !ok {
		return nil, badArgs(HelperWindowArg, "an integer first argument")
	}
	if args[1] == nil {
		return int64(1), nil
	}
	v, ok := args[1].(int64)
	if !ok {
		return nil, badArgs(HelperWindowArg, "an integer second argument")
	}
	if v > 0 {
		return v, nil
	}
	switch what {
	case WindowNtile:
		return nil, pgerr.New(pgerr.InvalidArgumentForNtile, "argument of ntile must be greater than zero")
	case WindowNthValue:
		return nil, pgerr.New(pgerr.InvalidArgumentForNthValue, "argument of nth_value must be greater than zero")
	}
	return nil, badArgs(HelperWindowArg, "0 or 1 as the first argument")
}
