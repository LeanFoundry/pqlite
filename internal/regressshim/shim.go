//go:build pqlite_regress

package regressshim

import (
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgfunc"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

func init() {
	pgfunc.RegisterC("regress", "binary_coercible", binaryCoercible)
	pgfunc.RegisterC("regress", "expanded_record_identity", expandedRecordIdentity)
	pgfunc.RegisterC("regress", "expanded_record_info", compositeNotYet)
	pgfunc.RegisterC("regress", "expanded_record_field_text", compositeNotYet)
}

// binaryCoercible is binary_coercible (regress.c:1247), SQL access to IsBinaryCoercible.
func binaryCoercible(c *pgfunc.Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	src, ok1 := args[0].(int64)
	target, ok2 := args[1].(int64)
	if !ok1 || !ok2 {
		return nil, pgerr.New(pgerr.InternalError, "binary_coercible arguments are %T and %T, not oids", args[0], args[1])
	}
	ok, err := c.Session.BinaryCoercible(uint32(src), uint32(target))
	if err != nil || !ok {
		return int64(0), err
	}
	return int64(1), nil
}

// expandedRecordIdentity is expanded_record_identity (regress.c:446), which returns its argument.
func expandedRecordIdentity(_ *pgfunc.Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	return args[0], nil
}

// compositeNotYet stands for expanded_record_info (regress.c:462) and expanded_record_field_text
// (regress.c:479), which read the descriptor of an expanded record.
func compositeNotYet(*pgfunc.Ctx, []pgtypes.Datum) (pgtypes.Datum, error) {
	return nil, pgerr.UnsupportedPlural("composite types")
}
