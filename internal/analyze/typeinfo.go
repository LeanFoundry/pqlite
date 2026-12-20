package analyze

import (
	"strconv"
	"strings"

	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/pgdt"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgnum"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// typeRow returns the pg_type row of oid, or the XX000 error PostgreSQL's syscache lookups raise.
func (p *pstate) typeRow(oid uint32) (*catalog.Type, error) {
	t, err := p.Cat.Type(p.ctx, oid)
	if err != nil {
		return nil, err
	}
	if t == nil {
		return nil, pgerr.New(pgerr.InternalError, "cache lookup failed for type %d", oid)
	}
	return t, nil
}

// getBaseType is getBaseType of lsyscache.c: a domain's base type, any other type itself.
func (p *pstate) getBaseType(oid uint32) (uint32, error) {
	for {
		t, err := p.typeRow(oid)
		if err != nil {
			return 0, err
		}
		if t.Typtype != 'd' {
			return oid, nil
		}
		oid = t.BaseType
	}
}

// typeCategory is get_type_category_preferred.
func (p *pstate) typeCategory(oid uint32) (category byte, preferred bool, err error) {
	t, err := p.typeRow(oid)
	if err != nil {
		return 0, false, err
	}
	return t.Category, t.IsPreferred, nil
}

// elementType is get_element_type: the element type of a true array type, else 0. A type that does
// not exist gives 0.
func (p *pstate) elementType(oid uint32) (uint32, error) {
	t, err := p.Cat.Type(p.ctx, oid)
	if err != nil || t == nil {
		return 0, err
	}
	if t.Elem != 0 && t.Subscript == pgoid.F_ARRAY_SUBSCRIPT_HANDLER {
		return t.Elem, nil
	}
	return 0, nil
}

// isComplex is ISCOMPLEX: the type, or the base type of a domain, is a composite type.
func (p *pstate) isComplex(oid uint32) (bool, error) {
	base, err := p.getBaseType(oid)
	if err != nil {
		return false, err
	}
	t, err := p.typeRow(base)
	if err != nil {
		return false, err
	}
	return t.Typtype == 'c' && t.Relid != 0, nil
}

// isCollatable is type_is_collatable.
func (p *pstate) isCollatable(oid uint32) (bool, error) {
	t, err := p.typeRow(oid)
	if err != nil {
		return false, err
	}
	return t.Collation != 0, nil
}

// typeNameToString is TypeNameToString: the name as written, or that of the type for a TypeName that
// has only an OID (appendTypeNameToBuffer, parse_type.c:430), with [] for an array.
func (p *pstate) typeNameToString(tn *nodes.TypeName) (string, error) {
	var s string
	if tn.Names != nil && len(tn.Names.Items) > 0 {
		var parts []string
		for _, n := range tn.Names.Items {
			parts = append(parts, n.(*nodes.String).Str)
		}
		s = strings.Join(parts, ".")
	} else if tn.TypeOid == 0 {
		s = "-" // format_type_be of InvalidOid
	} else {
		var err error
		if s, err = p.formatTypeBE(p.ctx, uint32(tn.TypeOid)); err != nil {
			return "", err
		}
	}
	if tn.PctType {
		s += "%TYPE"
	}
	if tn.ArrayBounds != nil && len(tn.ArrayBounds.Items) > 0 {
		s += "[]"
	}
	return s, nil
}

// typenameType is typenameTypeIdAndMod: the type a TypeName names and its typmod. It raises 42704
// for a type that does not exist or is only a shell. A TypeName without names is an internally generated
// one whose OID is given (LookupTypeNameExtended, parse_type.c:84). The types that need a later work
// package (%TYPE, a catalog-qualified name) give 0A000.
func (p *pstate) typenameType(tn *nodes.TypeName) (oid uint32, typmod int32, err error) {
	loc := tn.Loc.Start
	var names []nodes.Node
	if tn.Names != nil {
		names = tn.Names.Items
	}
	if len(names) > 0 && tn.PctType {
		return 0, 0, p.unsupported(loc, "%%TYPE")
	}
	var found *catalog.Type
	switch len(names) {
	case 0:
		if tn.TypeOid != 0 {
			found, err = p.typeRow(uint32(tn.TypeOid))
		}
	case 1:
		var id uint32
		if id, err = p.Cat.TypeID(p.ctx, p.Path, "", names[0].(*nodes.String).Str); err != nil {
			return 0, 0, p.atLoc(err, loc)
		}
		if id != 0 {
			found, err = p.Cat.Type(p.ctx, id)
		}
	case 2:
		schema, name := names[0].(*nodes.String).Str, names[1].(*nodes.String).Str
		var nsp uint32
		if nsp, err = p.Cat.LookupExplicitNamespace(p.ctx, p.Path, schema); err != nil {
			return 0, 0, p.atLoc(err, loc)
		}
		found, err = p.Cat.TypeByName(p.ctx, name, nsp)
	default:
		return 0, 0, p.unsupported(loc, "a type name with a catalog")
	}
	if err != nil {
		return 0, 0, err
	}
	if found != nil && len(names) > 0 && tn.ArrayBounds != nil && len(tn.ArrayBounds.Items) > 0 {
		// get_array_type, which a type given by OID does not get
		found, err = p.Cat.Type(p.ctx, found.Array)
		if err != nil {
			return 0, 0, err
		}
	}
	if found == nil || !found.IsDefined {
		name, err := p.typeNameToString(tn)
		if err != nil {
			return 0, 0, err
		}
		if found == nil {
			return 0, 0, p.errAt(pgerr.UndefinedObject, loc, "type \"%s\" does not exist", name)
		}
		return 0, 0, p.errAt(pgerr.UndefinedObject, loc, "type \"%s\" is only a shell", name)
	}
	if typmod, err = p.typenameTypeMod(tn, found); err != nil {
		return 0, 0, err
	}
	return found.OID, typmod, nil
}

// typenameTypeMod is typenameTypeMod of parse_type.c. omni leaves TypeName.Typemod 0 where
// PostgreSQL has -1, so a TypeName without modifiers gives -1.
func (p *pstate) typenameTypeMod(tn *nodes.TypeName, t *catalog.Type) (int32, error) {
	if tn.Typmods == nil || len(tn.Typmods.Items) == 0 {
		return -1, nil
	}
	loc := tn.Loc.Start
	if t.ModIn == 0 {
		name, err := p.typeNameToString(tn)
		if err != nil {
			return 0, err
		}
		return 0, p.errAt(pgerr.SyntaxError, loc, "type modifier is not allowed for type \"%s\"", name)
	}
	// The modifiers as cstrings: a constant or an identifier. A bare Integer is how omni gives the
	// length of char and varchar.
	var mods []string
	for _, m := range tn.Typmods.Items {
		var cstr string
		found := false // an empty string is a constant too
		if ac, ok := m.(*nodes.A_Const); ok && !ac.Isnull {
			m = ac.Val
		}
		switch m := m.(type) {
		case *nodes.Integer:
			cstr, found = strconv.FormatInt(m.Ival, 10), true
		case *nodes.Float:
			cstr, found = m.Fval, true
		case *nodes.String:
			cstr, found = m.Str, true
		case *nodes.ColumnRef:
			if len(m.Fields.Items) == 1 {
				if s, ok := m.Fields.Items[0].(*nodes.String); ok {
					cstr, found = s.Str, true
				}
			}
		}
		if !found {
			return 0, p.errAt(pgerr.SyntaxError, loc, "type modifiers must be simple constants or identifiers")
		}
		mods = append(mods, cstr)
	}
	switch t.ModIn {
	case pgoid.F_NUMERICTYPMODIN:
		return p.numericTypmodIn(mods, loc)
	case pgoid.F_TIMESTAMPTYPMODIN, pgoid.F_TIMESTAMPTZTYPMODIN:
		return p.timestampTypmodIn(t.ModIn == pgoid.F_TIMESTAMPTZTYPMODIN, mods, loc)
	case pgoid.F_TIMETYPMODIN, pgoid.F_TIMETZTYPMODIN:
		return p.timeTypmodIn(t.ModIn == pgoid.F_TIMETZTYPMODIN, mods, loc)
	case pgoid.F_INTERVALTYPMODIN:
		return p.intervalTypmodIn(mods, loc)
	}
	// anychar_typmodin of varchar.c, the other typmodin function that exists so far.
	var name string
	switch t.ModIn {
	case pgoid.F_VARCHARTYPMODIN:
		name = "varchar"
	case pgoid.F_BPCHARTYPMODIN:
		name = "char"
	case pgoid.F_BITTYPMODIN, pgoid.F_VARBITTYPMODIN:
		return p.bitTypmodIn(t.ModIn == pgoid.F_VARBITTYPMODIN, mods, loc)
	default:
		tname, err := p.typeNameToString(tn)
		if err != nil {
			return 0, err
		}
		return 0, p.unsupported(loc, "a type modifier for type \"%s\"", tname)
	}
	if len(mods) != 1 {
		return 0, p.errAt(pgerr.InvalidParameterValue, loc, "invalid type modifier")
	}
	int4, _ := pgtypes.Lookup(pgoid.INT4OID)
	d, err := int4.In(mods[0], -1, p.Env) // pg_strtoint32
	if err != nil {
		return 0, p.atLoc(err, loc)
	}
	n := d.(int64)
	const maxAttrSize = 10 * 1024 * 1024
	if n < 1 {
		return 0, p.errAt(pgerr.InvalidParameterValue, loc, "length for type %s must be at least 1", name)
	}
	if n > maxAttrSize {
		return 0, p.errAt(pgerr.InvalidParameterValue, loc, "length for type %s cannot exceed %d", name, maxAttrSize)
	}
	return int32(n) + 4, nil // VARHDRSZ plus the number of characters
}

// bitTypmodIn is bittypmodin and varbittypmodin (anybit_typmodin, varbit.c:93): the length itself, 1 or more.
func (p *pstate) bitTypmodIn(varying bool, mods []string, loc int) (int32, error) {
	name := "bit"
	if varying {
		name = "varbit"
	}
	if len(mods) != 1 {
		return 0, p.errAt(pgerr.InvalidParameterValue, loc, "invalid type modifier")
	}
	int4, _ := pgtypes.Lookup(pgoid.INT4OID)
	d, err := int4.In(mods[0], -1, p.Env) // pg_strtoint32
	if err != nil {
		return 0, p.atLoc(err, loc)
	}
	n := d.(int64)
	const maxAttrSize = 10 * 1024 * 1024
	if n < 1 {
		return 0, p.errAt(pgerr.InvalidParameterValue, loc, "length for type %s must be at least 1", name)
	}
	if n > maxAttrSize {
		return 0, p.errAt(pgerr.InvalidParameterValue, loc, "length for type %s cannot exceed %d", name, maxAttrSize)
	}
	return int32(n), nil
}

// numericTypmodIn is numerictypmodin (numeric.c:1347) on the modifiers as cstrings: ArrayGetIntegerTypmods
// reads each with pg_strtoint32, then one modifier is the precision, with scale 0, and two are
// precision and scale.
func (p *pstate) numericTypmodIn(mods []string, loc int) (int32, error) {
	int4, _ := pgtypes.Lookup(pgoid.INT4OID)
	tl := make([]int, len(mods))
	for i, m := range mods {
		d, err := int4.In(m, -1, p.Env)
		if err != nil {
			return 0, p.atLoc(err, loc)
		}
		tl[i] = int(d.(int64))
	}
	var precision, scale int
	switch len(tl) {
	case 2:
		precision, scale = tl[0], tl[1]
	case 1:
		precision = tl[0]
	default:
		return 0, p.errAt(pgerr.InvalidParameterValue, loc, "invalid NUMERIC type modifier")
	}
	typmod, err := pgnum.MakeTypmod(precision, scale)
	if err != nil {
		return 0, p.atLoc(err, loc)
	}
	return typmod, nil
}

// timestampTypmodIn is timestamptypmodin and timestamptztypmodin (anytimestamp_typmodin, timestamp.c:104).
func (p *pstate) timestampTypmodIn(istz bool, mods []string, loc int) (int32, error) {
	return p.anyTypmodIn(mods, loc, func(typmod int32) (int32, error) { return p.anytimestampTypmodCheck(istz, typmod, loc) })
}

// timeTypmodIn is timetypmodin and timetztypmodin (anytime_typmodin, date.c:50).
func (p *pstate) timeTypmodIn(istz bool, mods []string, loc int) (int32, error) {
	return p.anyTypmodIn(mods, loc, func(typmod int32) (int32, error) { return p.anytimeTypmodCheck(istz, typmod, loc) })
}

// anyTypmodIn is the part that the two share: ArrayGetIntegerTypmods reads each modifier with pg_strtoint32, the
// grammar leaves no other count than one, and check validates the precision.
func (p *pstate) anyTypmodIn(mods []string, loc int, check func(typmod int32) (int32, error)) (int32, error) {
	int4, _ := pgtypes.Lookup(pgoid.INT4OID)
	tl := make([]int64, len(mods))
	for i, m := range mods {
		d, err := int4.In(m, -1, p.Env)
		if err != nil {
			return 0, p.atLoc(err, loc)
		}
		tl[i] = d.(int64)
	}
	if len(tl) != 1 {
		return 0, p.errAt(pgerr.InvalidParameterValue, loc, "invalid type modifier")
	}
	typmod, err := check(int32(tl[0]))
	if err != nil {
		return 0, p.atLoc(err, loc)
	}
	return typmod, nil
}

// anytimestampTypmodCheck is anytimestamp_typmod_check (timestamp.c:122): a negative precision is an
// error, one above 6 a WARNING and the maximum. loc is the position of the warning, -1 for none.
func (p *pstate) anytimestampTypmodCheck(istz bool, typmod int32, loc int) (int32, error) {
	tz := ""
	if istz {
		tz = " WITH TIME ZONE"
	}
	if typmod < 0 {
		return 0, pgerr.New(pgerr.InvalidParameterValue, "TIMESTAMP(%d)%s precision must not be negative", typmod, tz)
	}
	if typmod > pgdt.MaxTimestampPrecision {
		if p.Notice != nil {
			w := p.errAt(pgerr.InvalidParameterValue, loc, "TIMESTAMP(%d)%s precision reduced to maximum allowed, %d", typmod, tz, pgdt.MaxTimestampPrecision)
			w.Severity = "WARNING"
			p.Notice(w)
		}
		typmod = pgdt.MaxTimestampPrecision
	}
	return typmod, nil
}

// anytimeTypmodCheck is anytime_typmod_check (date.c:72): a negative precision is an error, one above 6 a
// WARNING and the maximum. loc is the position of the warning, -1 for none.
func (p *pstate) anytimeTypmodCheck(istz bool, typmod int32, loc int) (int32, error) {
	tz := ""
	if istz {
		tz = " WITH TIME ZONE"
	}
	if typmod < 0 {
		return 0, pgerr.New(pgerr.InvalidParameterValue, "TIME(%d)%s precision must not be negative", typmod, tz)
	}
	if typmod > pgdt.MaxTimePrecision {
		if p.Notice != nil {
			w := p.errAt(pgerr.InvalidParameterValue, loc, "TIME(%d)%s precision reduced to maximum allowed, %d", typmod, tz, pgdt.MaxTimePrecision)
			w.Severity = "WARNING"
			p.Notice(w)
		}
		typmod = pgdt.MaxTimePrecision
	}
	return typmod, nil
}

// intervalTypmodIn is intervaltypmodin (timestamp.c:1047): ArrayGetIntegerTypmods reads each modifier with
// pg_strtoint32. The grammar gives the fields as the first modifier and the precision as the second.
func (p *pstate) intervalTypmodIn(mods []string, loc int) (int32, error) {
	int4, _ := pgtypes.Lookup(pgoid.INT4OID)
	tl := make([]int32, len(mods))
	for i, m := range mods {
		d, err := int4.In(m, -1, p.Env)
		if err != nil {
			return 0, p.atLoc(err, loc)
		}
		tl[i] = int32(d.(int64))
	}
	typmod, reduced, perr := pgdt.IntervalTypmodIn(tl)
	if perr != nil {
		return 0, p.atLoc(perr, loc)
	}
	if reduced && p.Notice != nil {
		w := p.errAt(pgerr.InvalidParameterValue, loc, "INTERVAL(%d) precision reduced to maximum allowed, %d", tl[1], pgdt.MaxIntervalPrecision)
		w.Severity = "WARNING"
		p.Notice(w)
	}
	return typmod, nil
}
