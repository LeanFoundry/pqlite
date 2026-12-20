package rewrite

import (
	"encoding/hex"
	"strconv"

	"github.com/LeanFoundry/pqlite/internal/analyze"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgfunc"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

// A whole-row reference (a Var of attribute 0) is a record value that only a few functions read: the json functions
// that take a value of any type, count and pg_typeof. Each of them asks for the row (wholeRow, jsonValue,
// checkWholeRow); everywhere else a whole row falls to variable, which gives 0A000, so that no record leaves the
// statement as a value of another type.

// wholeRowVar is x as a whole-row Var, if it is one.
func wholeRowVar(x analyze.Expr) (*analyze.Var, bool) {
	v, ok := x.(*analyze.Var)
	return v, ok && v.Att == 0
}

// isRowType is type_is_rowtype: RECORD or a composite type, which a table or view has for its rows.
func (e *emitter) isRowType(oid uint32) (bool, error) {
	if oid == pgoid.RECORDOID {
		return true, nil
	}
	t, err := e.r.Cat.Type(e.ctx, oid)
	if err != nil || t == nil {
		return false, err
	}
	return t.Typtype == 'c', nil
}

// rowCol is a field of a whole row: its name, its type OID (RECORD for a field that is a row) and the Var of its column.
type rowCol struct {
	name string
	oid  uint32
	v    *analyze.Var
}

// checkWholeRow gives 0A000 for a whole row that cannot be read: one of the target of the statement, of OLD or NEW,
// of a CHECK expression, or of the nullable side of an outer join, which is NULL where PostgreSQL's row is not,
// and one that is not of a table, view, sub-select, WITH item or VALUES list.
func (e *emitter) checkWholeRow(v *analyze.Var) error {
	switch {
	case e.bare:
		return unsupported("a whole-row reference in a CHECK constraint")
	case v.ReturningType != 0:
		return unsupported("OLD and NEW in RETURNING")
	case len(v.NullingRels) > 0:
		return unsupported("a whole-row reference to the nullable side of an outer join")
	case v.LevelsUp >= len(e.frames):
		return pgerr.New(pgerr.InternalError, "variable refers to query level %d of %d", v.LevelsUp, len(e.frames))
	}
	f := e.frames[len(e.frames)-1-v.LevelsUp]
	if v.RT < 1 || v.RT > len(f.q.RTable) {
		return pgerr.New(pgerr.InternalError, "variable refers to range table entry %d of %d", v.RT, len(f.q.RTable))
	}
	if f.q.CommandType != analyze.CmdSelect && (f.q.ResultRelation == v.RT || f.q.OnConflict != nil && f.q.OnConflict.ExclRelIndex == v.RT) {
		return unsupported("a whole-row reference to the target of a statement that writes")
	}
	switch f.q.RTable[v.RT-1].Kind {
	case analyze.RTERelation, analyze.RTESubquery, analyze.RTEValues, analyze.RTECTE:
		return nil
	}
	return unsupported("a whole-row reference to this kind of FROM item")
}

// rowColumns are the fields of the whole row v: the columns of a table or view as the catalog names them (the column
// aliases of the FROM item do not name the fields of PostgreSQL's row type), those of any other item as the item does.
func (e *emitter) rowColumns(v *analyze.Var) ([]rowCol, error) {
	if err := e.checkWholeRow(v); err != nil {
		return nil, err
	}
	f := e.frames[len(e.frames)-1-v.LevelsUp]
	rte := f.q.RTable[v.RT-1]
	var cols []rowCol
	add := func(name string, oid uint32, att int) error {
		row, err := e.isRowType(oid)
		if err != nil {
			return err
		}
		if row {
			oid = pgoid.RECORDOID
		} else if err := e.checkType(oid); err != nil {
			return err
		}
		cols = append(cols, rowCol{name, oid, &analyze.Var{RT: v.RT, Att: int16(att), Type: oid, TypMod: -1, LevelsUp: v.LevelsUp, Loc: v.Loc}})
		return nil
	}
	switch {
	case rte.RelID != 0:
		// A table, or a view that is the sub-select of its rule: the attribute numbers of a view have no gaps.
		attrs, err := e.r.Cat.Attributes(e.ctx, rte.RelID)
		if err != nil {
			return nil, err
		}
		for _, a := range attrs {
			if a.IsDropped {
				continue
			}
			if err := add(a.Name, a.TypeID, int(a.Num)); err != nil {
				return nil, err
			}
		}
	case rte.Kind == analyze.RTESubquery:
		n := 0
		for _, te := range rte.Subquery.TargetList {
			if te.ResJunk {
				continue
			}
			if n >= len(rte.Eref.ColNames) {
				return nil, pgerr.New(pgerr.InternalError, "sub-select has no name for column %d", n+1)
			}
			if err := add(rte.Eref.ColNames[n], analyze.ExprType(te.Expr), n+1); err != nil {
				return nil, err
			}
			n++
		}
	default: // VALUES and a WITH item
		if len(rte.ColTypes) != len(rte.Eref.ColNames) {
			return nil, pgerr.New(pgerr.InternalError, "range table entry has %d column types for %d names", len(rte.ColTypes), len(rte.Eref.ColNames))
		}
		for i, name := range rte.Eref.ColNames {
			if err := add(name, rte.ColTypes[i], i+1); err != nil {
				return nil, err
			}
		}
	}
	// The call is pgi(id, header, one value for each column) in the argument limit of SQLite: maxCallElems values.
	if len(cols) > maxCallElems {
		return nil, unsupported("a whole-row reference to a row of more than " + strconv.Itoa(maxCallElems) + " columns")
	}
	return cols, nil
}

// wholeRow is the record value of the whole row v: the helper over the columns, with the names and types of the fields
// in a header that it writes once.
func (e *emitter) wholeRow(v *analyze.Var) (string, error) {
	cols, err := e.rowColumns(v)
	if err != nil {
		return "", err
	}
	names := make([]string, len(cols))
	oids := make([]uint32, len(cols))
	args := make([]string, 0, len(cols)+1)
	args = append(args, "")
	for i, c := range cols {
		names[i], oids[i] = c.name, c.oid
		s, err := e.variable(c.v)
		if err != nil {
			return "", err
		}
		args = append(args, s)
	}
	args[0] = "x'" + hex.EncodeToString(pgtypes.RecordHeader(names, oids)) + "'"
	return call('i', pgfunc.HelperRow, args...), nil
}

// jsonValue is an argument of a json function that takes a value of any type: the type OID that goes before it, which
// is that of RECORD for a whole row, and its text.
func (e *emitter) jsonValue(x analyze.Expr) (oid uint32, s string, err error) {
	if v, ok := wholeRowVar(x); ok {
		s, err = e.wholeRow(v)
		return pgoid.RECORDOID, s, err
	}
	oid = analyze.ExprType(x)
	if err = e.checkType(oid); err != nil {
		return 0, "", err
	}
	s, err = e.expr(x)
	return oid, s, err
}

// rowExpr is ROW(...) and (a, b) as the record of helper -60: the header of the named type, or for RECORD the names
// that the parser gave and the types of the arguments (an argument of unknown type is text, as in PostgreSQL).
func (e *emitter) rowExpr(x *analyze.RowExpr) (string, error) {
	// The call is pgi(id, header, one value for each field) in the argument limit of SQLite: maxCallElems values.
	if len(x.Args) > maxCallElems {
		return "", unsupported("a ROW expression of more than " + strconv.Itoa(maxCallElems) + " columns")
	}
	var header []byte
	if x.RowTypeID == pgoid.RECORDOID {
		oids := make([]uint32, len(x.Args))
		for i, a := range x.Args {
			if oids[i] = analyze.ExprType(a); oids[i] == pgoid.UNKNOWNOID {
				oids[i] = pgoid.TEXTOID
			}
			if err := e.checkType(oids[i]); err != nil {
				return "", err
			}
		}
		header = pgtypes.RecordHeader(x.ColNames, oids)
	} else {
		fields, err := e.r.Cat.CompositeFields(e.ctx, x.RowTypeID)
		if err != nil {
			return "", err
		}
		if len(fields) != len(x.Args) {
			return "", pgerr.New(pgerr.InternalError, "ROW expression of type %d has %d arguments for %d fields", x.RowTypeID, len(x.Args), len(fields))
		}
		header = pgtypes.CompositeHeader(fields)
	}
	args, err := e.exprs(x.Args)
	if err != nil {
		return "", err
	}
	vol := byte('i')
	if isVolatile(x) {
		vol = 'v'
	}
	return call(vol, pgfunc.HelperRow, append([]string{"x'" + hex.EncodeToString(header) + "'"}, args...)...), nil
}

// fieldIndex is the position of the field with attribute number att among the live fields of the row type typ, which
// is the position in a record value (dropped attributes are not stored); for RECORD the attribute number is it.
func (e *emitter) fieldIndex(typ uint32, att int16) (int, error) {
	if typ == pgoid.RECORDOID {
		return int(att) - 1, nil
	}
	fields, err := e.r.Cat.CompositeFields(e.ctx, typ)
	if err != nil {
		return 0, err
	}
	for i, f := range fields {
		if f.AttNum == att {
			return i, nil
		}
	}
	return 0, pgerr.New(pgerr.InternalError, "type %d has no field %d", typ, att)
}

// fieldSelect is (row).field. The field of a ROW expression is its argument, as the planner finds it; the field of any
// other value is helper -61 on the record.
func (e *emitter) fieldSelect(x *analyze.FieldSelect) (string, error) {
	i, err := e.fieldIndex(analyze.ExprType(x.Arg), x.FieldNum)
	if err != nil {
		return "", err
	}
	if row, ok := x.Arg.(*analyze.RowExpr); ok && i < len(row.Args) {
		return e.expr(row.Args[i])
	}
	a, err := e.expr(x.Arg)
	if err != nil {
		return "", err
	}
	vol := byte('i')
	if isVolatile(x) {
		vol = 'v'
	}
	return call(vol, pgfunc.HelperField, a, strconv.Itoa(i)), nil
}
