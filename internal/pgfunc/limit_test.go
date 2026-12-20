package pgfunc_test

import (
	"math"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgfunc"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

// TestHelperLimit: -46 gives the count, offset or WITH TIES bound, and validates the offset before
// the count whichever it is asked for (nodeLimit.c:353).
func TestHelperLimit(t *testing.T) {
	i := func(n int64) pgtypes.Datum { return n }
	const max = int64(math.MaxInt64)
	for _, c := range []struct {
		what        int64
		off, count  pgtypes.Datum
		want        pgtypes.Datum
		code, wantM string
	}{
		{pgfunc.LimitCount, i(1), i(2), int64(2), "", ""},
		{pgfunc.LimitCount, nil, nil, int64(-1), "", ""},
		{pgfunc.LimitCount, i(3), nil, int64(-1), "", ""},
		{pgfunc.LimitCount, nil, i(0), int64(0), "", ""},
		{pgfunc.LimitOffset, i(1), i(2), int64(1), "", ""},
		{pgfunc.LimitOffset, nil, i(2), int64(0), "", ""},
		{pgfunc.LimitTiesBound, i(1), i(2), int64(3), "", ""},
		{pgfunc.LimitTiesBound, i(1), i(0), int64(0), "", ""},
		{pgfunc.LimitTiesBound, nil, nil, max, "", ""},
		{pgfunc.LimitTiesBound, i(5), nil, max, "", ""},
		{pgfunc.LimitTiesBound, i(max), i(max), max, "", ""},
		{pgfunc.LimitCount, i(0), i(-1), nil, pgerr.InvalidRowCountInLimitClause, "LIMIT must not be negative"},
		{pgfunc.LimitOffset, i(0), i(-1), nil, pgerr.InvalidRowCountInLimitClause, "LIMIT must not be negative"},
		{pgfunc.LimitCount, i(-1), i(0), nil, pgerr.InvalidRowCountInResultOffsetClause, "OFFSET must not be negative"},
		{pgfunc.LimitCount, i(-1), i(-1), nil, pgerr.InvalidRowCountInResultOffsetClause, "OFFSET must not be negative"},
		{pgfunc.LimitOffset, i(-1), i(-1), nil, pgerr.InvalidRowCountInResultOffsetClause, "OFFSET must not be negative"},
		{pgfunc.LimitTiesBound, i(-1), nil, nil, pgerr.InvalidRowCountInResultOffsetClause, "OFFSET must not be negative"},
	} {
		got, err := pgfunc.Helper(&pgfunc.Ctx{}, pgfunc.HelperLimit, []pgtypes.Datum{c.what, c.off, c.count})
		if c.code == "" {
			if err != nil || got != c.want {
				t.Errorf("limit(%d, %v, %v) = %v, %v; want %v", c.what, c.off, c.count, got, err, c.want)
			}
			continue
		}
		if pe, ok := err.(*pgerr.Error); !ok || pe.Code != c.code || pe.Message != c.wantM {
			t.Errorf("limit(%d, %v, %v) = %v, %v; want %s %q", c.what, c.off, c.count, got, err, c.code, c.wantM)
		}
	}
	if _, err := pgfunc.Helper(&pgfunc.Ctx{}, pgfunc.HelperLimit, []pgtypes.Datum{int64(0), "x", nil}); err == nil {
		t.Error("a text offset: no error")
	}
}
