package pgfunc

import (
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

func init() {
	RegisterAgg(pgoid.F_ARRAY_AGG_ANYNONARRAY, newArrayAgg)
}

// newArrayAgg is array_agg(anynonarray): array_agg_transfn and array_agg_finalfn (array_userfuncs.c:562,
// :905). Its arguments are the element type OID, which the rewriter adds because a stored value does not
// carry its type, and the value. A NULL value is kept as a NULL element, and the state starts as NULL,
// so that no row gives NULL, which pga does by never calling Value. The elements are kept in their stored
// form in an ArrayBuilder, and what the builder holds is reserved from Ctx.Mem, as is the array that Value
// makes; Final gives all of it back.
func newArrayAgg() Agg {
	var b *pgtypes.ArrayBuilder
	var class pgtypes.ElemClass
	var held int64
	var valueHeld bool
	reserve := func(c *Ctx, n int64) error {
		if err := c.Mem.Reserve(n); err != nil {
			return err
		}
		held += n
		return nil
	}
	return Agg{
		Step: func(c *Ctx, args []pgtypes.Datum) error {
			if len(args) != 2 {
				return badArgs(pgoid.F_ARRAY_AGG_ANYNONARRAY, "the element type and one value")
			}
			if b == nil {
				var err error
				if b, class, err = elemBuilder(c.Env, pgoid.F_ARRAY_AGG_ANYNONARRAY, args); err != nil {
					return err
				}
			}
			before := b.Size()
			if err := b.Append(storedAs(class, args[1])); err != nil {
				return err
			}
			return reserve(c, int64(b.Size()-before))
		},
		Value: func(c *Ctx) (pgtypes.Datum, error) {
			if b == nil {
				return nil, nil
			}
			blob, err := b.Finish1D()
			if err != nil {
				return nil, err
			}
			if !valueHeld {
				if err := reserve(c, int64(len(blob))); err != nil {
					return nil, err
				}
				valueHeld = true
			}
			return blob, nil
		},
		Final: func(c *Ctx) {
			c.Mem.Release(held)
			held, b, valueHeld = 0, nil, false
		},
	}
}
