package pgfunc

import (
	"bytes"

	"github.com/LeanFoundry/pqlite/internal/pgjsonb"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

func init() {
	// The comparisons and jsonb_cmp (jsonb_op.c:19-107, jsonb_util.c:253), over the sort key of each value.
	for _, c := range []struct {
		oid int32
		ok  func(c int) bool
	}{
		{pgoid.F_JSONB_NE, func(c int) bool { return c != 0 }},
		{pgoid.F_JSONB_LT, func(c int) bool { return c < 0 }},
		{pgoid.F_JSONB_GT, func(c int) bool { return c > 0 }},
		{pgoid.F_JSONB_LE, func(c int) bool { return c <= 0 }},
		{pgoid.F_JSONB_GE, func(c int) bool { return c >= 0 }},
		{pgoid.F_JSONB_EQ, func(c int) bool { return c == 0 }},
	} {
		Register(c.oid, func(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
			c2, err := jsonbOrder(args)
			return boolDatum(c.ok(c2)), err
		})
	}
	Register(pgoid.F_JSONB_CMP, func(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
		c, err := jsonbOrder(args)
		return int64(c), err
	})
}

// jsonbOrder is the sign of compareJsonbContainers on the two jsonb values of args.
func jsonbOrder(args []pgtypes.Datum) (int, error) {
	var k [2][]byte
	for i := range k {
		s, err := argString(args, i)
		if err != nil {
			return 0, err
		}
		if k[i], err = pgjsonb.KeyOf(s); err != nil {
			return 0, err
		}
	}
	return bytes.Compare(k[0], k[1]), nil
}

// jsonbKey is helper -24: the sort key of a jsonb value (pgjsonb.Key), which GROUP BY, DISTINCT, ORDER BY, the
// indexes and the comparison operators of a query use in place of the stored text.
func jsonbKey(args []pgtypes.Datum) (pgtypes.Datum, error) {
	if len(args) != 1 {
		return nil, badArgs(HelperJsonbKey, "one jsonb")
	}
	if args[0] == nil {
		return nil, nil
	}
	s, err := argString(args, 0)
	if err != nil {
		return nil, err
	}
	return pgjsonb.KeyOf(s)
}
