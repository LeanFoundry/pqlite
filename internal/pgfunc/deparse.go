package pgfunc

import (
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

// DeparseInfo is what pg_get_constraintdef, pg_get_indexdef and pg_get_expr (ruleutils.c) need of the session: the
// catalog of the statement and the live search path, which decide how the definitions are written. pretty is the
// argument of that name, false for the forms that have none. A false found is a NULL result: the constraint,
// index or relation does not exist. The session implements it next to SessionInfo.
type DeparseInfo interface {
	ConstraintDef(oid uint32, pretty bool) (def string, found bool, err error)
	IndexDef(oid uint32, colno int, pretty bool) (def string, found bool, err error)
	TriggerDef(oid uint32, pretty bool) (def string, found bool, err error)
	GetExpr(text string, relid uint32, pretty bool) (sql string, found bool, err error)
	PartKeyDef(oid uint32) (def string, found bool, err error)
	PartitionConstraintDef(oid uint32) (def string, found bool, err error)
	// ViewDef is pg_get_viewdef of a view by oid, wrapColumn the column that the target list wraps at.
	ViewDef(oid uint32, pretty bool, wrapColumn int) (def string, found bool, err error)
	// ViewDefByName is pg_get_viewdef of a view by name, which it resolves as text_regclass does.
	ViewDefByName(name string, pretty bool) (def string, found bool, err error)
	// ViewDefOrNull is ViewDef for the plain form, with a view that ViewDef refuses (0A000) as not found.
	ViewDefOrNull(oid uint32) (def string, found bool, err error)
	// RuleDef is pg_get_ruledef.
	RuleDef(oid uint32, pretty bool) (def string, found bool, err error)
}

func deparseInfo(c *Ctx) (DeparseInfo, error) {
	di, ok := c.Session.(DeparseInfo)
	if !ok {
		return nil, pgerr.New(pgerr.InternalError, "pgfunc: the session cannot deparse")
	}
	return di, nil
}

// optPretty is the pretty argument at index i, false if the call has none.
func optPretty(args []pgtypes.Datum, i int) (bool, error) {
	if len(args) <= i {
		return false, nil
	}
	v, err := argInt(args, i)
	return v != 0, err
}

func deparseResult(def string, found bool, err error) (pgtypes.Datum, error) {
	if err != nil || !found {
		return nil, err
	}
	return def, nil
}

func init() {
	constraintDef := func(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) { // pg_get_constraintdef, ruleutils.c:2162 and :2179
		oid, err := argInt(args, 0)
		if err != nil {
			return nil, err
		}
		pretty, err := optPretty(args, 1)
		if err != nil {
			return nil, err
		}
		di, err := deparseInfo(c)
		if err != nil {
			return nil, err
		}
		return deparseResult(di.ConstraintDef(uint32(oid), pretty))
	}
	Register(pgoid.F_PG_GET_CONSTRAINTDEF_OID, constraintDef)
	Register(pgoid.F_PG_GET_CONSTRAINTDEF_OID_BOOL, constraintDef)

	indexDef := func(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) { // pg_get_indexdef and pg_get_indexdef_ext, ruleutils.c:1180 and :1200
		oid, err := argInt(args, 0)
		if err != nil {
			return nil, err
		}
		var colno int64
		if len(args) == 3 {
			if colno, err = argInt(args, 1); err != nil {
				return nil, err
			}
		}
		pretty, err := optPretty(args, 2)
		if err != nil {
			return nil, err
		}
		di, err := deparseInfo(c)
		if err != nil {
			return nil, err
		}
		return deparseResult(di.IndexDef(uint32(oid), int(colno), pretty))
	}
	Register(pgoid.F_PG_GET_INDEXDEF_OID, indexDef)
	Register(pgoid.F_PG_GET_INDEXDEF_OID_INT4_BOOL, indexDef)

	getExpr := func(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) { // pg_get_expr and pg_get_expr_ext, ruleutils.c:2691 and :2708
		text, err := argStr(args, 0)
		if err != nil {
			return nil, err
		}
		relid, err := argInt(args, 1)
		if err != nil {
			return nil, err
		}
		pretty, err := optPretty(args, 2)
		if err != nil {
			return nil, err
		}
		di, err := deparseInfo(c)
		if err != nil {
			return nil, err
		}
		return deparseResult(di.GetExpr(text, uint32(relid), pretty))
	}
	Register(pgoid.F_PG_GET_EXPR_PG_NODE_TREE_OID, getExpr)
	Register(pgoid.F_PG_GET_EXPR_PG_NODE_TREE_OID_BOOL, getExpr)

	Register(pgoid.F_PG_GET_PARTKEYDEF, func(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) { // pg_get_partkeydef, ruleutils.c:1925
		oid, err := argInt(args, 0)
		if err != nil {
			return nil, err
		}
		di, err := deparseInfo(c)
		if err != nil {
			return nil, err
		}
		return deparseResult(di.PartKeyDef(uint32(oid)))
	})

	Register(pgoid.F_PG_GET_PARTITION_CONSTRAINTDEF, func(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) { // pg_get_partition_constraintdef, ruleutils.c:2112
		oid, err := argInt(args, 0)
		if err != nil {
			return nil, err
		}
		di, err := deparseInfo(c)
		if err != nil {
			return nil, err
		}
		return deparseResult(di.PartitionConstraintDef(uint32(oid)))
	})

	triggerDef := func(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) { // pg_get_triggerdef and pg_get_triggerdef_ext, ruleutils.c:867 and :887
		oid, err := argInt(args, 0)
		if err != nil {
			return nil, err
		}
		pretty, err := optPretty(args, 1)
		if err != nil {
			return nil, err
		}
		di, err := deparseInfo(c)
		if err != nil {
			return nil, err
		}
		return deparseResult(di.TriggerDef(uint32(oid), pretty))
	}
	Register(pgoid.F_PG_GET_TRIGGERDEF_OID, triggerDef)
	Register(pgoid.F_PG_GET_TRIGGERDEF_OID_BOOL, triggerDef)

	// pg_get_viewdef and its forms, ruleutils.c:752 to :850. The forms without a pretty argument print with the
	// indentation alone, (oid, int) with every flag and the wrap column it is given.
	viewDefOID := func(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
		oid, err := argInt(args, 0)
		if err != nil {
			return nil, err
		}
		pretty, wrap := false, 0
		if len(args) == 2 {
			p, err := argInt(args, 1)
			if err != nil {
				return nil, err
			}
			pretty = p != 0
		}
		di, err := deparseInfo(c)
		if err != nil {
			return nil, err
		}
		return deparseResult(di.ViewDef(uint32(oid), pretty, wrap))
	}
	Register(pgoid.F_PG_GET_VIEWDEF_OID, viewDefOID)
	Register(pgoid.F_PG_GET_VIEWDEF_OID_BOOL, viewDefOID)
	Register(pgoid.F_PG_GET_VIEWDEF_OID_INT4, func(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
		oid, err := argInt(args, 0)
		if err != nil {
			return nil, err
		}
		wrap, err := argInt(args, 1)
		if err != nil {
			return nil, err
		}
		di, err := deparseInfo(c)
		if err != nil {
			return nil, err
		}
		return deparseResult(di.ViewDef(uint32(oid), true, int(wrap)))
	})
	viewDefText := func(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
		name, err := argStr(args, 0)
		if err != nil {
			return nil, err
		}
		pretty, err := optPretty(args, 1)
		if err != nil {
			return nil, err
		}
		di, err := deparseInfo(c)
		if err != nil {
			return nil, err
		}
		return deparseResult(di.ViewDefByName(name, pretty))
	}
	Register(pgoid.F_PG_GET_VIEWDEF_TEXT, viewDefText)
	Register(pgoid.F_PG_GET_VIEWDEF_TEXT_BOOL, viewDefText)

	ruleDef := func(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) { // pg_get_ruledef, ruleutils.c:631 and :648
		oid, err := argInt(args, 0)
		if err != nil {
			return nil, err
		}
		pretty, err := optPretty(args, 1)
		if err != nil {
			return nil, err
		}
		di, err := deparseInfo(c)
		if err != nil {
			return nil, err
		}
		return deparseResult(di.RuleDef(uint32(oid), pretty))
	}
	Register(pgoid.F_PG_GET_RULEDEF_OID, ruleDef)
	Register(pgoid.F_PG_GET_RULEDEF_OID_BOOL, ruleDef)

	// pqlite_get_viewdef(oid) is pg_get_viewdef(oid), NULL for a view that pg_get_viewdef refuses with 0A000. initdb
	// creates it as a C function, for the column view_definition of information_schema.views, which a refused view
	// would otherwise make fail for all views.
	RegisterC("pqlite", "pqlite_get_viewdef", func(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
		oid, err := argInt(args, 0)
		if err != nil {
			return nil, err
		}
		di, err := deparseInfo(c)
		if err != nil {
			return nil, err
		}
		return deparseResult(di.ViewDefOrNull(uint32(oid)))
	})
}
