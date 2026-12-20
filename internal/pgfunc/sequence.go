package pgfunc

import (
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

// The sequence functions (sequence.c) and the cast of text to regclass that their legacy form needs.
// The session holds the values that a sequence caches, so each function hands its arguments to it. A
// regclass is the int64 of its OID.

func init() {
	Register(pgoid.F_REGCLASS, func(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) { // text_regclass, regproc.c:1774
		name, ok := args[0].(string)
		if !ok {
			return nil, pgerr.New(pgerr.InternalError, "pgfunc: argument 1 is %T, not text", args[0])
		}
		oid, err := c.Session.TextRegClass(name)
		if err != nil {
			return nil, err
		}
		return int64(oid), nil
	})
	Register(pgoid.F_NEXTVAL, func(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) { // nextval_oid, sequence.c:627
		oid, err := argInt(args, 0)
		if err != nil {
			return nil, err
		}
		return c.Session.NextVal(uint32(oid))
	})
	Register(pgoid.F_CURRVAL, func(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) { // currval_oid, sequence.c:878
		oid, err := argInt(args, 0)
		if err != nil {
			return nil, err
		}
		return c.Session.CurrVal(uint32(oid))
	})
	Register(pgoid.F_LASTVAL, func(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) { // lastval, sequence.c:909
		return c.Session.LastVal()
	})
	Register(pgoid.F_SETVAL_REGCLASS_INT8, func(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) { // setval_oid, sequence.c:1061
		return setval(c, args, true)
	})
	Register(pgoid.F_SETVAL_REGCLASS_INT8_BOOL, func(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) { // setval3_oid, sequence.c:1076
		called, err := argInt(args, 2)
		if err != nil {
			return nil, err
		}
		return setval(c, args, called != 0)
	})
}

// setval is setval_oid and setval3_oid: the new value of the sequence, which it returns.
func setval(c *Ctx, args []pgtypes.Datum, called bool) (pgtypes.Datum, error) {
	oid, err := argInt(args, 0)
	if err != nil {
		return nil, err
	}
	v, err := argInt(args, 1)
	if err != nil {
		return nil, err
	}
	return c.Session.SetVal(uint32(oid), v, called)
}
