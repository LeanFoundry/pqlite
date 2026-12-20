package analyze

import (
	"context"

	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// storedExprName is the plural of the construct for the kinds of expression that are stored with a
// table, and for the EXECUTE parameters and MERGE WHEN conditions, which allow no aggregate, window function or
// set-returning function either, as the messages of parse_agg.c, parse_func.c and parse_expr.c name them; "" for the others.
func storedExprName(k ExprKind) string {
	switch k {
	case ExprKindColumnDefault:
		return "DEFAULT expressions"
	case ExprKindCheckConstraint, ExprKindDomainCheck:
		return "check constraints"
	case ExprKindIndexExpression:
		return "index expressions"
	case ExprKindIndexPredicate:
		return "index predicates"
	case ExprKindAlterColTransform:
		return "transform expressions"
	case ExprKindTriggerWhen:
		return "trigger WHEN conditions"
	case ExprKindGeneratedColumn:
		return "column generation expressions"
	case ExprKindPartitionBound:
		return "partition bound expressions"
	case ExprKindExecuteParameter:
		return "EXECUTE parameters"
	case ExprKindMergeWhen:
		return "MERGE WHEN conditions"
	}
	return ""
}

// storedExprSubquery is the construct that transformSubLink names in "cannot use subquery in ...",
// "" for the kinds that allow a sub-SELECT; EXECUTE parameters do not either.
func storedExprSubquery(k ExprKind) string {
	switch k {
	case ExprKindColumnDefault:
		return "DEFAULT expression"
	case ExprKindCheckConstraint, ExprKindDomainCheck:
		return "check constraint"
	case ExprKindIndexExpression:
		return "index expression"
	case ExprKindIndexPredicate:
		return "index predicate"
	case ExprKindAlterColTransform:
		return "transform expression"
	case ExprKindTriggerWhen:
		return "trigger WHEN condition"
	case ExprKindGeneratedColumn:
		return "column generation expression"
	case ExprKindPartitionBound:
		return "partition bound"
	case ExprKindExecuteParameter:
		return "EXECUTE parameter"
	}
	return ""
}

// CookDefault is cookDefault (heap.c:3717) for a column default: the raw expression raw, found in
// src, analyzed as a DEFAULT and coerced to the type and typmod of column col as an assignment
// does. The result still has to be stored; a constant NULL is the caller's to notice.
func (a *Analyzer) CookDefault(ctx context.Context, src string, raw nodes.Node, typ uint32, typmod int32, col string) (Expr, error) {
	p := a.state(ctx, src, nil, ExprKindColumnDefault)
	e, err := p.transformExpr(raw)
	if err != nil {
		return nil, err
	}
	r, err := p.coerceToTargetType(e, ExprType(e), typ, typmod, coerceAssignment, CoerceImplicitCast, -1)
	if err != nil {
		return nil, err
	}
	if r == nil {
		have, err := p.typeName(ExprType(e))
		if err != nil {
			return nil, err
		}
		want, err := p.typeName(typ)
		if err != nil {
			return nil, err
		}
		pe := p.errAt(pgerr.DatatypeMismatch, -1, "column \"%s\" is of type %s but default expression is of type %s", col, want, have)
		pe.Hint = "You will need to rewrite or cast the expression."
		return nil, pe
	}
	if err := p.fenceComposite(r, typ, ExprLocation(e)); err != nil {
		return nil, err
	}
	if err := p.assignExprCollations(r); err != nil {
		return nil, err
	}
	return r, nil
}

// CookPartitionBound is transformPartitionBoundValue (parse_utilcmd.c:4608): the raw value raw of a
// FOR VALUES clause, found in src, analyzed as a partition bound, coerced to the type typ and typmod of
// the key column col as an assignment does, and folded to a constant with the key's collation coll. A value
// that folding leaves as an expression is 0A000.
func (a *Analyzer) CookPartitionBound(ctx context.Context, src string, raw nodes.Node, typ uint32, typmod int32, coll uint32, col string) (*Const, error) {
	p := a.state(ctx, src, nil, ExprKindPartitionBound)
	e, err := p.transformExpr(raw)
	if err != nil {
		return nil, err
	}
	r, err := p.coerceToTargetType(e, ExprType(e), typ, typmod, coerceAssignment, CoerceImplicitCast, -1)
	if err != nil {
		return nil, err
	}
	if r == nil {
		want, err := p.typeName(typ)
		if err != nil {
			return nil, err
		}
		return nil, p.errAt(pgerr.DatatypeMismatch, rawLoc(raw), "specified value cannot be cast to type %s for column \"%s\"", want, col)
	}
	if err := p.assignExprCollations(r); err != nil {
		return nil, err
	}
	if r, err = a.Fold(ctx, r); err != nil {
		return nil, err
	}
	c, ok := r.(*Const)
	if !ok {
		// evaluate_expr (parse_utilcmd.c:4652) runs what folding leaves; pqlite has no executor for it.
		return nil, p.unsupported(rawLoc(raw), "a partition bound that is not a constant after folding")
	}
	c.Coll, c.Loc = coll, rawLoc(raw)
	return c, nil
}

// relationScope is the scope of the one relation rel that a stored expression is analyzed over: the
// relation's name and its columns as they are in the catalog. Its Vars name range table entry 1.
func (a *Analyzer) relationScope(ctx context.Context, rel *catalog.Class) (*Scope, error) {
	attrs, err := a.Cat.Attributes(ctx, rel.OID)
	if err != nil {
		return nil, err
	}
	item := &ScopeItem{Name: rel.Name, RTIndex: 1, RelID: rel.OID, RelVisible: true, ColsVisible: true}
	for _, at := range attrs {
		item.Cols = append(item.Cols, ScopeCol{Name: at.Name, AttNum: at.Num, Type: at.TypeID, TypMod: at.TypMod, Coll: at.Collation, Dropped: at.IsDropped})
	}
	return &Scope{Items: []*ScopeItem{item}}, nil
}

// CookCheck is cookConstraint (heap.c:3798): the raw expression raw, found in src, analyzed as a
// CHECK over the one relation rel, with the relation's name and its columns as they are in the
// catalog, and coerced to boolean. Its Vars name range table entry 1.
func (a *Analyzer) CookCheck(ctx context.Context, src string, raw nodes.Node, rel *catalog.Class) (Expr, error) {
	sc, err := a.relationScope(ctx, rel)
	if err != nil {
		return nil, err
	}
	p := a.state(ctx, src, sc, ExprKindCheckConstraint)
	e, err := p.transformExpr(raw)
	if err != nil {
		return nil, err
	}
	if e, err = p.coerceToBoolean(e, "CHECK"); err != nil {
		return nil, err
	}
	if err := p.assignExprCollations(e); err != nil {
		return nil, err
	}
	return e, nil
}

// CookDomainCheck is the analysis of a domain's CHECK (domainAddCheckConstraint, typecmds.c:3600): the raw expression raw, found in
// src, with VALUE for a value of the base type base, typmod and collation coll, coerced to boolean.
func (a *Analyzer) CookDomainCheck(ctx context.Context, src string, raw nodes.Node, base uint32, typmod int32, coll uint32) (Expr, error) {
	p := a.state(ctx, src, &Scope{}, ExprKindDomainCheck)
	p.domainValue = &CoerceToDomainValue{Type: base, TypMod: typmod, Coll: coll}
	e, err := p.transformExpr(raw)
	if err != nil {
		return nil, err
	}
	if e, err = p.coerceToBoolean(e, "CHECK"); err != nil {
		return nil, err
	}
	if err := p.assignExprCollations(e); err != nil {
		return nil, err
	}
	return e, nil
}

// CookGenerated is cookDefault (heap.c:3717) for a generated column: the raw expression raw, found
// in src, analyzed as a generation expression over the relation rel and coerced to the type and
// typmod of column col. It refuses a reference to a generated column, as generated says, to the
// whole row, and an expression that is not immutable.
func (a *Analyzer) CookGenerated(ctx context.Context, src string, raw nodes.Node, rel *catalog.Class, typ uint32, typmod int32, col string, generated func(attnum int16) bool) (Expr, error) {
	sc, err := a.relationScope(ctx, rel)
	if err != nil {
		return nil, err
	}
	p := a.state(ctx, src, sc, ExprKindGeneratedColumn)
	e, err := p.transformExpr(raw)
	if err != nil {
		return nil, err
	}
	// check_nested_generated (heap.c:3577).
	var nested error
	Walk(e, func(n Expr) bool {
		if v, ok := n.(*Var); ok && nested == nil && v.LevelsUp == 0 && v.Att > 0 && generated(v.Att) {
			name := ""
			for _, c := range sc.Items[0].Cols {
				if c.AttNum == v.Att {
					name = c.Name
				}
			}
			pe := p.errAt(pgerr.InvalidObjectDefinition, v.Loc, "cannot use generated column \"%s\" in column generation expression", name)
			pe.Detail = "A generated column cannot reference another generated column."
			nested = pe
		}
		return nested == nil
	})
	if nested != nil {
		return nil, nested
	}
	// contain_mutable_functions_after_planning: a stable SQL function, as textanycat of "text || int", is mutable
	// only if what it inlines to is.
	planned, err := a.Planned(ctx, e)
	if err != nil {
		return nil, err
	}
	if Volatility(planned) != 'i' {
		return nil, p.errAt(pgerr.InvalidObjectDefinition, -1, "generation expression is not immutable")
	}
	r, err := p.coerceToTargetType(e, ExprType(e), typ, typmod, coerceAssignment, CoerceImplicitCast, -1)
	if err != nil {
		return nil, err
	}
	if r == nil {
		have, err := p.typeName(ExprType(e))
		if err != nil {
			return nil, err
		}
		want, err := p.typeName(typ)
		if err != nil {
			return nil, err
		}
		pe := p.errAt(pgerr.DatatypeMismatch, -1, "column \"%s\" is of type %s but default expression is of type %s", col, want, have)
		pe.Hint = "You will need to rewrite or cast the expression."
		return nil, pe
	}
	if err := p.assignExprCollations(r); err != nil {
		return nil, err
	}
	return r, nil
}

// CookIndexPredicate is the predicate part of transformIndexStmt (parse_utilcmd.c:3099): the raw
// WHERE clause raw, found in src, analyzed over the relation rel as an index predicate and coerced to
// boolean.
func (a *Analyzer) CookIndexPredicate(ctx context.Context, src string, raw nodes.Node, rel *catalog.Class) (Expr, error) {
	sc, err := a.relationScope(ctx, rel)
	if err != nil {
		return nil, err
	}
	p := a.state(ctx, src, sc, ExprKindIndexPredicate)
	e, err := p.transformExpr(raw)
	if err != nil {
		return nil, err
	}
	if e, err = p.coerceToBoolean(e, "WHERE"); err != nil {
		return nil, err
	}
	if err := p.assignExprCollations(e); err != nil {
		return nil, err
	}
	return e, nil
}

// CookIndexExpr is the expression part of transformIndexStmt (parse_utilcmd.c:3116): the raw index
// expression raw, found in src, analyzed over the relation rel.
func (a *Analyzer) CookIndexExpr(ctx context.Context, src string, raw nodes.Node, rel *catalog.Class) (Expr, error) {
	sc, err := a.relationScope(ctx, rel)
	if err != nil {
		return nil, err
	}
	p := a.state(ctx, src, sc, ExprKindIndexExpression)
	e, err := p.transformExpr(raw)
	if err != nil {
		return nil, err
	}
	if err := p.assignExprCollations(e); err != nil {
		return nil, err
	}
	return e, nil
}

// CookUsing is the transformation of the USING expression using, found in src, of ALTER COLUMN TYPE that
// transformAlterTableStmt makes (parse_utilcmd.c:3653): the expression analyzed over the relation rel
// as it is.
func (a *Analyzer) CookUsing(ctx context.Context, src string, using nodes.Node, rel *catalog.Class) (Expr, error) {
	sc, err := a.relationScope(ctx, rel)
	if err != nil {
		return nil, err
	}
	return a.state(ctx, src, sc, ExprKindAlterColTransform).transformExpr(using)
}

// CoerceColumnTransform is the expression part of ATPrepAlterColumnType (tablecmds.c:15127): the USING
// expression using that CookUsing made, or without one the column att itself, coerced to the type typ
// and typmod as an assignment does. A value that has no such cast is the error of that function, with
// its hint.
func (a *Analyzer) CoerceColumnTransform(ctx context.Context, using Expr, att *catalog.Attribute, typ uint32, typmod int32) (Expr, error) {
	p := a.state(ctx, "", nil, ExprKindAlterColTransform)
	e := using
	if e == nil {
		e = &Var{RT: 1, Att: att.Num, Type: att.TypeID, TypMod: att.TypMod, Coll: att.Collation, Loc: -1}
	}
	r, err := p.coerceToTargetType(e, ExprType(e), typ, typmod, coerceAssignment, CoerceImplicitCast, -1)
	if err != nil {
		return nil, err
	}
	if r == nil {
		want, err := p.typeName(typ)
		if err != nil {
			return nil, err
		}
		if using != nil {
			pe := p.errAt(pgerr.DatatypeMismatch, -1, `result of USING clause for column "%s" cannot be cast automatically to type %s`, att.Name, want)
			pe.Hint = "You might need to add an explicit cast."
			return nil, pe
		}
		full, err := a.FormatTypeWithTypmod(ctx, typ, typmod)
		if err != nil {
			return nil, err
		}
		pe := p.errAt(pgerr.DatatypeMismatch, -1, `column "%s" cannot be cast automatically to type %s`, att.Name, want)
		pe.Hint = `You might need to specify "USING ` + quoteIdentifier(att.Name) + "::" + full + `".`
		return nil, pe
	}
	if err := p.assignExprCollations(r); err != nil {
		return nil, err
	}
	return r, nil
}

// CoerceDefault is the coercion of the default expression def of column col in ATExecAlterColumnType
// (tablecmds.c:15605) to the new type typ and typmod: the casts that the default has at its top go,
// and an assignment cast is added.
func (a *Analyzer) CoerceDefault(ctx context.Context, def Expr, typ uint32, typmod int32, col string) (Expr, error) {
	p := a.state(ctx, "", nil, ExprKindColumnDefault)
	e := stripImplicitCoercions(def)
	r, err := p.coerceToTargetType(e, ExprType(e), typ, typmod, coerceAssignment, CoerceImplicitCast, -1)
	if err != nil {
		return nil, err
	}
	if r == nil {
		want, err := p.typeName(typ)
		if err != nil {
			return nil, err
		}
		return nil, p.errAt(pgerr.DatatypeMismatch, -1, `default for column "%s" cannot be cast automatically to type %s`, col, want)
	}
	if err := p.assignExprCollations(r); err != nil {
		return nil, err
	}
	return r, nil
}

// FigureIndexColname is FigureIndexColname (parse_target.c:1732): the name an index column gets from the
// expression as written, "" when it gives none.
func (a *Analyzer) FigureIndexColname(raw nodes.Node) string {
	var name string
	a.state(context.Background(), "", nil, ExprKindIndexExpression).figureColnameInternal(raw, &name)
	return name
}

// DefaultOpClass is GetDefaultOpClass (indexcmds.c:2366): the default operator class of the access
// method am for the type, or nil.
func (a *Analyzer) DefaultOpClass(ctx context.Context, typ, am uint32) (*catalog.Opclass, error) {
	return a.state(ctx, "", nil, ExprKindSelectTarget).getDefaultOpClass(typ, am)
}

// IsBinaryCoercible is IsBinaryCoercible (parse_coerce.c:3033).
func (a *Analyzer) IsBinaryCoercible(ctx context.Context, src, target uint32) (bool, error) {
	return a.state(ctx, "", nil, ExprKindSelectTarget).isBinaryCoercible(src, target)
}

// CanCoerceImplicitPair is can_coerce_type for two types at once, each to the same target: a polymorphic target
// such as anyenum needs both to agree on one actual type.
func (a *Analyzer) CanCoerceImplicitPair(ctx context.Context, src1, src2, target uint32) (bool, error) {
	return a.state(ctx, "", nil, ExprKindSelectTarget).canCoerce([]uint32{src1, src2}, []uint32{target, target}, coerceImplicit)
}

// TypenameType is typenameTypeIdAndMod: the type that tn names and its typmod, with the errors of
// a type that does not exist, positioned in src.
func (a *Analyzer) TypenameType(ctx context.Context, src string, tn *nodes.TypeName) (uint32, int32, error) {
	return a.state(ctx, src, nil, ExprKindSelectTarget).typenameType(tn)
}

// TypeNameToString is TypeNameToString (parse_type.c:478): the name of tn as it was written.
func (a *Analyzer) TypeNameToString(ctx context.Context, tn *nodes.TypeName) (string, error) {
	return a.state(ctx, "", nil, ExprKindSelectTarget).typeNameToString(tn)
}

// LookupCollation is LookupCollation (parse_type.c:515): the collation that names, found in src at
// byte offset loc, names for a UTF8 database, with the errors of one that does not exist.
func (a *Analyzer) LookupCollation(ctx context.Context, src string, names *nodes.List, loc int) (uint32, error) {
	return a.state(ctx, src, nil, ExprKindSelectTarget).lookupCollation(names, loc)
}
