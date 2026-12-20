package pgfmt

import "github.com/LeanFoundry/pqlite/internal/pgnum"

// NumericToNumber is numeric_to_number (formatting.c:6463): to_number(value, format). An empty template gives
// NULL (null true).
func NumericToNumber(value, format, currency string) (v pgnum.Var, null bool, err error) {
	nodes, num, err := numToCharPrepare(format)
	num.currency = currency
	if err != nil {
		return pgnum.Var{}, false, err
	}
	if nodes == nil {
		return pgnum.Var{}, true, nil
	}

	numstr, err := NUM_processor(nodes, &num, []byte(value), nil, 0, 0, false)
	if err != nil {
		return pgnum.Var{}, false, err
	}

	scale := num.Post
	precision := num.Pre + num.Multi + scale

	v, err = pgnum.ParseTypmod(numstr, int32((precision<<16)|scale)+4) // + VARHDRSZ
	if err != nil {
		return pgnum.Var{}, false, err
	}

	if num.IS_MULTI() {
		x, err := pgnum.Power(pgnum.FromInt64(10), pgnum.FromInt64(int64(-num.Multi)))
		if err != nil {
			return pgnum.Var{}, false, err
		}
		if v, err = pgnum.Mul(v, x); err != nil {
			return pgnum.Var{}, false, err
		}
	}
	return v, false, nil
}
