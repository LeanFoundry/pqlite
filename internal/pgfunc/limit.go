package pgfunc

import (
	"math"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

// What HelperLimit gives, its first argument.
const (
	LimitCount     = 0 // the row count for SQLite's LIMIT: -1 for a NULL count
	LimitOffset    = 1 // the offset for SQLite's OFFSET: 0 for a NULL offset
	LimitTiesBound = 2 // the greatest rank that WITH TIES returns: 0 for a count of 0, the largest int64 for a NULL count
)

// limit is HelperLimit(what, offset, count). It reads the offset and then the count and gives the
// errors of recompute_limits (nodeLimit.c:353), whichever of the two values the caller asks for,
// so that LIMIT -1 OFFSET -1 gives the offset's error.
func limit(args []pgtypes.Datum) (pgtypes.Datum, error) {
	if len(args) != 3 {
		return nil, badArgs(HelperLimit, "three arguments")
	}
	what, ok := args[0].(int64)
	if !ok {
		return nil, badArgs(HelperLimit, "an integer first argument")
	}
	offset, _, err := limitArg(args[1])
	if err != nil {
		return nil, err
	}
	if offset < 0 {
		return nil, pgerr.New(pgerr.InvalidRowCountInResultOffsetClause, "OFFSET must not be negative")
	}
	count, countNull, err := limitArg(args[2])
	if err != nil {
		return nil, err
	}
	if count < 0 {
		return nil, pgerr.New(pgerr.InvalidRowCountInLimitClause, "LIMIT must not be negative")
	}
	switch what {
	case LimitCount:
		if countNull {
			return int64(-1), nil
		}
		return count, nil
	case LimitOffset:
		return offset, nil
	case LimitTiesBound:
		switch {
		case countNull || offset > math.MaxInt64-count:
			return int64(math.MaxInt64), nil
		case count == 0:
			return int64(0), nil // no row, not the rows that tie with the offset's
		}
		return offset + count, nil
	}
	return nil, badArgs(HelperLimit, "0, 1 or 2 as the first argument")
}

// limitArg is a LIMIT or OFFSET value; a NULL one is 0 and null is true.
func limitArg(a pgtypes.Datum) (v int64, null bool, err error) {
	switch n := a.(type) {
	case nil:
		return 0, true, nil
	case int64:
		return n, false, nil
	}
	return 0, false, pgerr.New(pgerr.InternalError, "helper %d: %T is not an integer", HelperLimit, a)
}
