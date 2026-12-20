package rewrite

import (
	"context"
	"slices"

	"github.com/LeanFoundry/pqlite/internal/analyze"
	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
)

// insertTargets is the target list of an INSERT into rel, in attnum order, as rewriteTargetListIU
// (rewriteHandler.c:808) builds it: the expression of every live column, which is the statement's
// target entry if it has one and otherwise the column's default. A DEFAULT of the statement, a
// SetToDefault, is replaced the same way. A multi-row VALUES list keeps its DEFAULTs in the list
// itself: the target entries are Vars of its columns, and e.valuesDefault gets the default of the
// column that each VALUES column feeds, which e.values puts in place of its SetToDefault.
//
// A stored generated column is left out of the list, because SQLite computes it, when the row is written to t<oid>. That
// is after any BEFORE ROW trigger; when trigger execution lands, NEW.<generated> must be NULL in a BEFORE ROW
// trigger and assignments to it ignored (pl_exec.c:1005-1020, ExecComputeStoredGenerated after ExecBRInsertTriggers).
func (e *emitter) insertTargets(q *analyze.Query, rel *catalog.Class) ([]*catalog.Attribute, []analyze.Expr, error) {
	attrs, err := e.r.Cat.Attributes(e.ctx, rel.OID)
	if err != nil {
		return nil, nil, err
	}
	given := make(map[int16]analyze.Expr, len(q.TargetList))
	for _, te := range q.TargetList {
		given[te.ResNo] = te.Expr
	}
	var cols []*catalog.Attribute
	var exprs []analyze.Expr
	for _, a := range attrs {
		if a.IsDropped {
			continue
		}
		x, ok := given[a.Num]
		_, isDefault := x.(*analyze.SetToDefault)
		applyDefault := !ok || isDefault
		// The VALUES list that the column's value comes from, and which of its columns.
		var values *analyze.RangeTblEntry
		valuesAttno := 0
		if v, isVar := x.(*analyze.Var); ok && isVar && v.LevelsUp == 0 && v.RT >= 1 && v.RT <= len(q.RTable) {
			if rte := q.RTable[v.RT-1]; rte.Kind == analyze.RTEValues {
				values, valuesAttno = rte, int(v.Att)
			}
		}
		// Only DEFAULT can go into a generated column, whatever OVERRIDING says (rewriteTargetListIU, rewriteHandler.c:957).
		if a.Generated != 0 {
			if !applyDefault && !(valuesAttno != 0 && defaultOnly(values, valuesAttno)) {
				pe := pgerr.New(pgerr.GeneratedAlways, `cannot insert a non-DEFAULT value into column "%s"`, a.Name)
				pe.Detail = `Column "` + a.Name + `" is a generated column.`
				return nil, nil, pe
			}
			if valuesAttno != 0 {
				e.setValuesDefault(values, valuesAttno, &analyze.Const{Type: a.TypeID, TypMod: a.TypMod, IsNull: true, Loc: -1})
			}
			continue
		}
		// Only DEFAULT can go into a GENERATED ALWAYS identity column unless OVERRIDING says otherwise, and
		// OVERRIDING USER VALUE replaces any value of an identity column by its default.
		if a.Identity == identityAlways && !applyDefault {
			switch {
			case q.Override == overridingUserValue:
				applyDefault = true
			case q.Override != overridingSystemValue:
				applyDefault = valuesAttno != 0 && defaultOnly(values, valuesAttno)
				if !applyDefault {
					pe := pgerr.New(pgerr.GeneratedAlways, `cannot insert a non-DEFAULT value into column "%s"`, a.Name)
					pe.Detail = `Column "` + a.Name + `" is an identity column defined as GENERATED ALWAYS.`
					pe.Hint = "Use OVERRIDING SYSTEM VALUE to override."
					return nil, nil, pe
				}
			}
		}
		if a.Identity == identityByDefault && q.Override == overridingUserValue {
			applyDefault = true
		}
		if valuesAttno != 0 {
			// A VALUES column that its target no longer reads has NULL for DEFAULT, as rewriteValuesRTE has it.
			// Its other items stay in the VALUES list, but SQLite does not evaluate a column that nothing reads, where PostgreSQL
			// evaluates them (a volatile one such as nextval draws): docs/differences.md.
			def := analyze.Expr(&analyze.Const{Type: a.TypeID, TypMod: a.TypMod, IsNull: true, Loc: -1})
			if !applyDefault {
				var err error
				if def, err = e.columnDefault(rel, a); err != nil {
					return nil, nil, err
				}
			}
			e.setValuesDefault(values, valuesAttno, def)
		}
		if applyDefault {
			var err error
			if x, err = e.columnDefault(rel, a); err != nil {
				return nil, nil, err
			}
		}
		if x, err = e.storeCheck(a, x); err != nil {
			return nil, nil, err
		}
		cols = append(cols, a)
		exprs = append(exprs, x)
	}
	return cols, exprs, nil
}

// storeCheckFunc is the id of the call that storeCheck makes. It is no function of pg_proc: funcCall gives it the
// helper that takes the value or refuses it.
const storeCheckFunc = 1 << 31

// storeCheck is the value x of column a of a table, checked at run time if the column has a composite type: a table
// does not store a composite value yet, so the value must be NULL, as a NULL that a query has from a column or
// a sub-select is. The analyzer has refused a value that it can see is not NULL.
func (e *emitter) storeCheck(a *catalog.Attribute, x analyze.Expr) (analyze.Expr, error) {
	if c, ok := x.(*analyze.Const); ok && c.IsNull {
		return x, nil
	}
	row, err := e.isRowType(a.TypeID)
	if err != nil || !row {
		return x, err
	}
	return &analyze.FuncExpr{FuncID: storeCheckFunc, ResultType: a.TypeID, Vol: 'i', Loc: -1, Args: []analyze.Expr{x}}, nil
}

// The kinds of OVERRIDING (Query.Override) and the values of attidentity.
const (
	overridingUserValue   = 1
	overridingSystemValue = 2
	identityAlways        = 'a'
	identityByDefault     = 'd'
)

// setValuesDefault sets what the DEFAULTs of column attno of the VALUES list rte become.
func (e *emitter) setValuesDefault(rte *analyze.RangeTblEntry, attno int, def analyze.Expr) {
	if e.valuesDefault == nil {
		e.valuesDefault = map[*analyze.RangeTblEntry][]analyze.Expr{}
	}
	if e.valuesDefault[rte] == nil {
		e.valuesDefault[rte] = make([]analyze.Expr, len(rte.ValuesLists[0]))
	}
	e.valuesDefault[rte][attno-1] = def
}

// defaultOnly is findDefaultOnlyColumns (rewriteHandler.c:1360) for one column: every row of the VALUES list rte has
// DEFAULT in column attno.
func defaultOnly(rte *analyze.RangeTblEntry, attno int) bool {
	return !slices.ContainsFunc(rte.ValuesLists, func(row []analyze.Expr) bool {
		_, ok := row[attno-1].(*analyze.SetToDefault)
		return !ok
	})
}

// updateTargets is the SET list of an UPDATE of rel, in attnum order, as rewriteTargetListIU
// (rewriteHandler.c:790, :883) leaves it, so that the draws of nextval follow the columns: a DEFAULT of the
// statement, a SetToDefault, is replaced by the default of its column.
func (e *emitter) updateTargets(q *analyze.Query, rel *catalog.Class) ([]*catalog.Attribute, []analyze.Expr, error) {
	return e.setTargets(q.TargetList, rel, q.ResultRelation)
}

// setTargets is updateTargets for the SET list list, that of an UPDATE or of the DO UPDATE of ON CONFLICT, whose target is
// entry rt of the range table. A generated column can be set to DEFAULT only, which is what it has in any case, so it
// leaves the list; a list that is empty then assigns the first column that is not generated to itself, so that the rows
// are still updated (and counted, and returned).
func (e *emitter) setTargets(list []*analyze.TargetEntry, rel *catalog.Class, rt int) ([]*catalog.Attribute, []analyze.Expr, error) {
	attrs, err := e.r.Cat.Attributes(e.ctx, rel.OID)
	if err != nil {
		return nil, nil, err
	}
	tl := slices.Clone(list)
	slices.SortStableFunc(tl, func(a, b *analyze.TargetEntry) int { return int(a.ResNo) - int(b.ResNo) })
	cols := make([]*catalog.Attribute, 0, len(tl))
	exprs := make([]analyze.Expr, 0, len(tl))
	for _, te := range tl {
		j := slices.IndexFunc(attrs, func(a *catalog.Attribute) bool { return a.Num == te.ResNo })
		if j < 0 {
			return nil, nil, pgerr.New(pgerr.InternalError, "attribute %d of relation %d not found", te.ResNo, rel.OID)
		}
		_, isDefault := te.Expr.(*analyze.SetToDefault)
		if attrs[j].Generated != 0 {
			if !isDefault {
				pe := pgerr.New(pgerr.GeneratedAlways, `column "%s" can only be updated to DEFAULT`, attrs[j].Name)
				pe.Detail = `Column "` + attrs[j].Name + `" is a generated column.`
				return nil, nil, pe
			}
			continue
		}
		cols, exprs = append(cols, attrs[j]), append(exprs, te.Expr)
		i := len(cols) - 1
		if attrs[j].Identity == identityAlways && !isDefault {
			pe := pgerr.New(pgerr.GeneratedAlways, `column "%s" can only be updated to DEFAULT`, attrs[j].Name)
			pe.Detail = `Column "` + attrs[j].Name + `" is an identity column defined as GENERATED ALWAYS.`
			return nil, nil, pe
		}
		if isDefault {
			if exprs[i], err = e.columnDefault(rel, attrs[j]); err != nil {
				return nil, nil, err
			}
		}
		if exprs[i], err = e.storeCheck(attrs[j], exprs[i]); err != nil {
			return nil, nil, err
		}
	}
	if len(cols) == 0 && len(list) > 0 {
		j := slices.IndexFunc(attrs, func(a *catalog.Attribute) bool { return a.Num > 0 && !a.IsDropped && a.Generated == 0 })
		if j < 0 {
			return nil, nil, unsupported("an UPDATE of a table whose columns are all generated")
		}
		a := attrs[j]
		cols = append(cols, a)
		exprs = append(exprs, &analyze.Var{RT: rt, Att: a.Num, Type: a.TypeID, TypMod: a.TypMod, Coll: a.Collation, Loc: -1})
	}
	return cols, exprs, nil
}

// columnDefault is the value of column a of rel when an INSERT gives none, and for the DEFAULT of an
// UPDATE (build_column_default, rewriteHandler.c:1263): the next value of the sequence of an identity column,
// else the default of the column, else the default of its type, which is NULL until domains have their own. A stored
// generated column is never asked: SQLite computes it.
func (e *emitter) columnDefault(rel *catalog.Class, a *catalog.Attribute) (analyze.Expr, error) {
	if a.Identity != 0 {
		seq, err := e.r.Cat.IdentitySequence(e.ctx, rel.OID, a.Num)
		if err != nil {
			return nil, err
		}
		if seq == 0 {
			return nil, pgerr.New(pgerr.InternalError, "no owned sequence found")
		}
		return IdentityDefault(seq, a.TypeID), nil
	}
	if a.HasDef {
		def, err := e.r.Cat.AttrDef(e.ctx, rel.OID, a.Num)
		if err != nil {
			return nil, err
		}
		if def != nil {
			n, err := analyze.UnmarshalNode(def.Bin)
			if err != nil {
				return nil, err
			}
			x, ok := n.(analyze.Expr)
			if !ok {
				return nil, pgerr.New(pgerr.InternalError, "adbin of attribute %d of relation %d is a %T", a.Num, rel.OID, n)
			}
			if e.r.Fold == nil {
				return x, nil
			}
			return e.r.Fold(e.ctx, x)
		}
	}
	return e.typeDefault(a)
}

// typeDefault is the default that column a has from its type when it has none of its own: that of a domain, else NULL.
func (e *emitter) typeDefault(a *catalog.Attribute) (analyze.Expr, error) {
	x, err := domainDefault(e.ctx, e.r.Cat, a, e.r.Fold)
	if err != nil || x != nil {
		return x, err
	}
	return &analyze.Const{Type: a.TypeID, TypMod: a.TypMod, IsNull: true, Loc: -1}, nil
}

// DomainDefault is the default that column a has from its domain type when it has none of its own, or nil if its type is not
// a domain.
func DomainDefault(ctx context.Context, cat *catalog.Snapshot, a *catalog.Attribute) (analyze.Expr, error) {
	return domainDefault(ctx, cat, a, nil)
}

// domainDefault is get_typdefault (lsyscache.c:2584) for the domain type of column a, coerced to the type of the column as
// build_column_default (rewriteHandler.c:1263) does; with no default, the NULL of coerce_null_to_domain (parse_coerce.c:1196): a
// NULL of the base type that the constraints of the domain test, so that a NOT NULL domain refuses it. fold, if not nil,
// is eval_const_expressions for the stored default.
func domainDefault(ctx context.Context, cat *catalog.Snapshot, a *catalog.Attribute, fold func(context.Context, analyze.Expr) (analyze.Expr, error)) (analyze.Expr, error) {
	t, err := cat.Type(ctx, a.TypeID)
	if err != nil || t == nil || t.Typtype != 'd' {
		return nil, err
	}
	var x analyze.Expr
	if t.DefaultBin != "" {
		n, err := analyze.UnmarshalNode(t.DefaultBin)
		if err != nil {
			return nil, err
		}
		var ok bool
		if x, ok = n.(analyze.Expr); !ok {
			return nil, pgerr.New(pgerr.InternalError, "typdefaultbin of type %d is a %T", t.OID, n)
		}
		if fold != nil {
			if x, err = fold(ctx, x); err != nil {
				return nil, err
			}
		}
	} else {
		base, typmod := t, t.TypMod
		for base.Typtype == 'd' {
			typmod = base.TypMod
			if base, err = cat.Type(ctx, base.BaseType); err != nil {
				return nil, err
			}
		}
		x = &analyze.Const{Type: base.OID, TypMod: typmod, Coll: base.Collation, IsNull: true, Loc: -1}
	}
	if analyze.ExprType(x) == a.TypeID {
		return x, nil
	}
	return &analyze.CoerceToDomain{Arg: x, ResultType: a.TypeID, ResultTypMod: a.TypMod, Coll: a.Collation, Format: analyze.CoerceImplicitCast, Loc: -1}, nil
}

// IdentityDefault is the NextValueExpr of an identity column of type typ whose sequence is seq: nextval of the
// sequence, cast to the type of the column.
func IdentityDefault(seq, typ uint32) analyze.Expr {
	var next analyze.Expr = &analyze.FuncExpr{FuncID: pgoid.F_NEXTVAL, ResultType: pgoid.INT8OID, Vol: 'v', Loc: -1,
		Args: []analyze.Expr{&analyze.Const{Type: pgoid.REGCLASSOID, TypMod: -1, Val: int64(seq), Loc: -1}}}
	cast := map[uint32]uint32{pgoid.INT2OID: pgoid.F_INT2_INT8, pgoid.INT4OID: pgoid.F_INT4_INT8}[typ]
	if cast == 0 {
		return next
	}
	return &analyze.FuncExpr{FuncID: cast, ResultType: typ, Format: analyze.CoerceImplicitCast, Vol: 'i', Loc: -1, Args: []analyze.Expr{next}}
}
