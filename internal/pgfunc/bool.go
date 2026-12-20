package pgfunc

import (
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

func init() {
	// booleq, boolne, boollt, boolle, boolgt, boolge (bool.c:224-278): false sorts before true, and
	// a boolean is 0 or 1, so the comparisons are the integer ones.
	registerCompare([6]int32{pgoid.F_BOOLEQ, pgoid.F_BOOLNE, pgoid.F_BOOLLT, pgoid.F_BOOLLE, pgoid.F_BOOLGT, pgoid.F_BOOLGE})
	Register(pgoid.F_BOOL_INT4, un(func(a int64) (int64, error) { // int4_bool, int.c:391: not zero is true
		if a != 0 {
			return 1, nil
		}
		return 0, nil
	}))
	Register(pgoid.F_INT4_BOOL, un(identity))                                               // bool_int4, int.c:401
	Register(pgoid.F_TEXT_BOOL, func(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) { // booltext, bool.c:205
		a, err := argInt(args, 0)
		if err != nil {
			return nil, err
		}
		if a != 0 {
			return "true", nil
		}
		return "false", nil
	})
}
