package pgfunc

import (
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

// The functions of enum.c of PostgreSQL 18.7 on enum types. An enum value is the float64 enumsortorder of its label, which
// compares as the type orders (see package pgtypes), so the comparisons need no catalog. enum_first, enum_last and
// enum_range read the type from the call expression in PostgreSQL (get_fn_expr_argtype); here the rewriter passes
// the OID of the argument type as a first argument, as it does for helper -3, and these three are called with
// NULL arguments.

func init() {
	registerOrder([6]int32{pgoid.F_ENUM_EQ, pgoid.F_ENUM_NE, pgoid.F_ENUM_LT, pgoid.F_ENUM_LE, pgoid.F_ENUM_GT, pgoid.F_ENUM_GE}, enumOrder)
	Register(pgoid.F_ENUM_CMP, func(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
		c, err := enumOrder(args)
		return int64(c), err
	})
	Register(pgoid.F_ENUM_SMALLER, enumPick(true))
	Register(pgoid.F_ENUM_LARGER, enumPick(false))
	RegisterNonStrict(pgoid.F_ENUM_FIRST, enumEnd(true))
	RegisterNonStrict(pgoid.F_ENUM_LAST, enumEnd(false))
	RegisterNonStrict(pgoid.F_ENUM_RANGE_ANYENUM, enumRange)
	RegisterNonStrict(pgoid.F_ENUM_RANGE_ANYENUM_ANYENUM, enumRange)
}

// argOrder returns args[i] as an enumsortorder: SQLite may hand a whole number back as an integer.
func argOrder(args []pgtypes.Datum, i int) (float64, error) {
	switch v := args[i].(type) {
	case float64:
		return v, nil
	case int64:
		return float64(v), nil
	}
	return 0, pgerr.New(pgerr.InternalError, "pgfunc: argument %d is %T, not an enum value", i+1, args[i])
}

func enumOrder(args []pgtypes.Datum) (int, error) {
	a, err := argOrder(args, 0)
	if err != nil {
		return 0, err
	}
	b, err := argOrder(args, 1)
	if err != nil {
		return 0, err
	}
	switch {
	case a < b:
		return -1, nil
	case a > b:
		return 1, nil
	}
	return 0, nil
}

// enumPick is enum_smaller and enum_larger.
func enumPick(smaller bool) Func {
	return func(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
		c, err := enumOrder(args)
		if err != nil {
			return nil, err
		}
		if (c <= 0) == smaller {
			return args[0], nil
		}
		return args[1], nil
	}
}

// enumValues is the labels of the enum type that is the first argument of enum_first, enum_last and enum_range.
func enumValues(c *Ctx, args []pgtypes.Datum) (*pgtypes.EnumSet, error) {
	oid, err := argInt(args, 0)
	if err != nil {
		return nil, err
	}
	if c.Env == nil || c.Env.Enums == nil {
		return nil, pgerr.New(pgerr.InternalError, "pgfunc: no catalog to read the labels of type %d", oid)
	}
	set, err := c.Env.Enums.Enum(uint32(oid))
	if err != nil {
		return nil, err
	}
	if set == nil {
		return nil, pgerr.New(pgerr.FeatureNotSupported, "could not determine actual enum type")
	}
	return set, nil
}

// enumEnd is enum_first and enum_last (enum.c:441, 470): the argument is not examined, only its type.
func enumEnd(first bool) Func {
	return func(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
		set, err := enumValues(c, args)
		if err != nil {
			return nil, err
		}
		if len(set.Values) == 0 {
			return nil, pgerr.New(pgerr.ObjectNotInPrerequisiteState, "enum %s contains no values", c.Env.Enums.TypeName(set.Type))
		}
		v := set.Values[len(set.Values)-1]
		if first {
			v = set.Values[0]
		}
		if err := v.CheckSafe(c.Env, set.Type); err != nil {
			return nil, err
		}
		return v.Order, nil
	}
}

// enumRange is enum_range_all and enum_range_bounds (enum.c:497, 523): the values from the lower bound to the
// upper one, a NULL bound being the end of the type on its side. A lower bound after the upper gives the values from the
// lower to the end, as in PostgreSQL, whose scan stops at the upper bound only when it meets it.
func enumRange(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	set, err := enumValues(c, args)
	if err != nil {
		return nil, err
	}
	var lower, upper *float64
	for i, p := range []**float64{&lower, &upper} {
		if i+1 < len(args) && args[i+1] != nil {
			o, err := argOrder(args, i+1)
			if err != nil {
				return nil, err
			}
			*p = &o
		}
	}
	b := pgtypes.NewArrayBuilder(set.Type, pgtypes.ElemClassOf("REAL"))
	found := lower == nil
	for _, v := range set.Values {
		if !found && v.Order == *lower {
			found = true
		}
		if found {
			if err := v.CheckSafe(c.Env, set.Type); err != nil {
				return nil, err
			}
			if err := b.Append(v.Order); err != nil {
				return nil, err
			}
		}
		if upper != nil && v.Order == *upper {
			break
		}
	}
	return b.Finish1D()
}
