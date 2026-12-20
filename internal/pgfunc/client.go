package pgfunc

import (
	"errors"
	"strconv"
	"strings"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

// The catalog functions that clients call: descriptions, pg_get_serial_sequence and to_reg*. The
// session reads the catalog.

func init() {
	// obj_description(oid, name) and shobj_description (system_functions.sql:291, :303): the description of
	// the object in the catalog that the name gives, which is NULL if pg_catalog has no such relation.
	Register(pgoid.F_OBJ_DESCRIPTION_OID_NAME, func(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
		oid, class, err := objCatalog(c, args)
		if err != nil || class == 0 {
			return nil, err
		}
		return description(c.Session.Description(oid, class, 0))
	})
	Register(pgoid.F_SHOBJ_DESCRIPTION, func(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
		oid, class, err := objCatalog(c, args)
		if err != nil || class == 0 {
			return nil, err
		}
		return description(c.Session.SharedDescription(oid, class))
	})
	// obj_description(oid), system_functions.sql:314: any catalog.
	Register(pgoid.F_OBJ_DESCRIPTION_OID, func(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
		oid, err := argInt(args, 0)
		if err != nil {
			return nil, err
		}
		return description(c.Session.Description(uint32(oid), 0, 0))
	})
	// col_description(oid, integer), system_functions.sql:322: the column of a relation.
	Register(pgoid.F_COL_DESCRIPTION, func(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
		oid, err := argInt(args, 0)
		if err != nil {
			return nil, err
		}
		col, err := argInt(args, 1)
		if err != nil {
			return nil, err
		}
		return description(c.Session.Description(uint32(oid), pgClassRelationID, int32(col)))
	})
	// pg_get_serial_sequence, ruleutils.c:2858.
	Register(pgoid.F_PG_GET_SERIAL_SEQUENCE, func(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
		table, err := argStr(args, 0)
		if err != nil {
			return nil, err
		}
		column, err := argStr(args, 1)
		if err != nil {
			return nil, err
		}
		name, found, err := c.Session.SerialSequence(table, column)
		if err != nil || !found {
			return nil, err
		}
		return name, nil
	})
	// pg_*_is_visible, namespace.c:4918-5090: NULL for an OID that no object has.
	for _, v := range []struct {
		fn    int32
		table string
	}{
		{pgoid.F_PG_TABLE_IS_VISIBLE, "pg_class"}, {pgoid.F_PG_TYPE_IS_VISIBLE, "pg_type"},
		{pgoid.F_PG_FUNCTION_IS_VISIBLE, "pg_proc"}, {pgoid.F_PG_OPERATOR_IS_VISIBLE, "pg_operator"},
		{pgoid.F_PG_OPCLASS_IS_VISIBLE, "pg_opclass"}, {pgoid.F_PG_OPFAMILY_IS_VISIBLE, "pg_opfamily"},
		{pgoid.F_PG_COLLATION_IS_VISIBLE, "pg_collation"}, {pgoid.F_PG_CONVERSION_IS_VISIBLE, "pg_conversion"},
		{pgoid.F_PG_STATISTICS_OBJ_IS_VISIBLE, "pg_statistic_ext"}, {pgoid.F_PG_TS_PARSER_IS_VISIBLE, "pg_ts_parser"},
		{pgoid.F_PG_TS_DICT_IS_VISIBLE, "pg_ts_dict"}, {pgoid.F_PG_TS_TEMPLATE_IS_VISIBLE, "pg_ts_template"},
		{pgoid.F_PG_TS_CONFIG_IS_VISIBLE, "pg_ts_config"},
	} {
		Register(v.fn, func(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
			oid, err := argInt(args, 0)
			if err != nil {
				return nil, err
			}
			visible, found, err := c.Session.ObjectVisible(v.table, uint32(oid))
			if err != nil || !found {
				return nil, err
			}
			return boolDatum(visible), nil
		})
	}
	// pg_get_userbyid, ruleutils.c:2811: a role that does not exist has the name "unknown (OID=n)".
	Register(pgoid.F_PG_GET_USERBYID, func(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
		oid, err := argInt(args, 0)
		if err != nil {
			return nil, err
		}
		name, found, err := c.Session.RoleName(uint32(oid))
		if err != nil {
			return nil, err
		}
		if !found {
			return "unknown (OID=" + strconv.FormatUint(uint64(uint32(oid)), 10) + ")", nil
		}
		return name, nil
	})
	for _, r := range []struct {
		fn  int32
		typ uint32
	}{
		{pgoid.F_TO_REGCLASS, pgoid.REGCLASSOID}, {pgoid.F_TO_REGPROC, pgoid.REGPROCOID},
		{pgoid.F_TO_REGPROCEDURE, pgoid.REGPROCEDUREOID}, {pgoid.F_TO_REGTYPE, pgoid.REGTYPEOID},
		{pgoid.F_TO_REGNAMESPACE, pgoid.REGNAMESPACEOID}, {pgoid.F_TO_REGROLE, pgoid.REGROLEOID},
	} {
		Register(r.fn, toReg(r.typ))
	}
}

// pgClassRelationID is the OID of pg_class, the classoid of the descriptions of columns.
const pgClassRelationID = 1259

// objCatalog reads the object and the catalog name of obj_description(oid, name): the OID of the object and
// of the relation of pg_catalog called name, 0 if there is none.
func objCatalog(c *Ctx, args []pgtypes.Datum) (oid, class uint32, err error) {
	o, err := argInt(args, 0)
	if err != nil {
		return 0, 0, err
	}
	name, err := argStr(args, 1)
	if err != nil {
		return 0, 0, err
	}
	class, err = c.Session.CatalogClass(name)
	return uint32(o), class, err
}

// description turns the row of a description into the result: NULL if there is none.
func description(text string, found bool, err error) (pgtypes.Datum, error) {
	if err != nil || !found {
		return nil, err
	}
	return text, nil
}

// toReg is to_regclass, to_regproc, to_regprocedure, to_regtype, to_regnamespace and to_regrole
// (regproc.c): the input function of the reg* type typ called with an ErrorSaveContext, so that a soft
// error is NULL. A number or "-" is the value itself, whether or not an object has that OID.
func toReg(typ uint32) Func {
	return func(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
		text, err := argStr(args, 0)
		if err != nil {
			return nil, err
		}
		t, ok := pgtypes.Lookup(typ)
		if !ok {
			return nil, pgerr.Unsupported("type with OID %d", typ)
		}
		d, err := t.In(text, -1, c.Env)
		var nl *pgtypes.NameLookup
		if errors.As(err, &nl) {
			oid, ok, err := c.Session.RegIn(typ, nl.Text, true)
			if err != nil || !ok {
				return nil, err
			}
			return int64(oid), nil
		}
		var pe *pgerr.Error
		if errors.As(err, &pe) && strings.HasPrefix(pe.Code, "22") { // a number out of range
			return nil, nil
		}
		return d, err
	}
}
