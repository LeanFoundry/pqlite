package analyze

import (
	"fmt"
	"strconv"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// maxTupleAttributeNumber is MaxTupleAttributeNumber (htup_details.h): the most entries of a ROW expression.
const maxTupleAttributeNumber = 1664

// transformRowExpr is transformRowExpr (parse_expr.c:2188): the entries are transformed, the row is of type RECORD
// until a cast gives it a type, and its fields are named f1, f2 ... .
func (p *pstate) transformRowExpr(r *nodes.RowExpr, allowDefault bool) (Expr, error) {
	var args []Expr
	if r.Args != nil {
		var err error
		if args, err = p.transformExpressionList(r.Args, p.kind, allowDefault); err != nil {
			return nil, err
		}
	}
	if len(args) > maxTupleAttributeNumber {
		return nil, p.errAt(pgerr.TooManyColumns, r.Loc.Start, "ROW expressions can have at most %d entries", maxTupleAttributeNumber)
	}
	names := make([]string, len(args))
	for i := range names {
		names[i] = "f" + strconv.Itoa(i+1)
	}
	return &RowExpr{Args: args, RowTypeID: pgoid.RECORDOID, Format: CoercionForm(r.RowFormat), ColNames: names, Loc: r.Loc.Start}, nil
}

// makeRowComparison is make_row_comparison_op (parse_expr.c:2838) for the operators = and <>, which are the AND and
// the OR of the comparisons of the pairs of entries; for a pair alone it is that comparison, whatever the operator. The
// ordering operators need a RowCompareExpr and are 0A000.
func (p *pstate) makeRowComparison(n opName, left, right *RowExpr, loc int) (Expr, error) {
	if len(left.Args) != len(right.Args) {
		return nil, p.errAt(pgerr.SyntaxError, loc, "unequal number of entries in row expressions")
	}
	if len(left.Args) == 0 {
		return nil, p.errAt(pgerr.FeatureNotSupported, loc, "cannot compare rows of zero length")
	}
	cmps := make([]Expr, len(left.Args))
	for i := range cmps {
		cmp, err := p.makeOp(n, left.Args[i], right.Args[i], loc)
		if err != nil {
			return nil, err
		}
		if t := ExprType(cmp); t != pgoid.BOOLOID {
			name, err := p.typeName(t)
			if err != nil {
				return nil, err
			}
			return nil, p.errAt(pgerr.DatatypeMismatch, loc, "row comparison operator must yield type boolean, not type %s", name)
		}
		cmps[i] = cmp
	}
	if len(cmps) == 1 {
		return cmps[0], nil
	}
	switch n.name {
	case "=":
		return &BoolExpr{Op: AndExpr, Args: cmps, Loc: loc}, nil
	case "<>", "!=":
		return &BoolExpr{Op: OrExpr, Args: cmps, Loc: loc}, nil
	}
	return nil, p.unsupported(loc, "row comparison with operator %s", n.name)
}

// coerceRecordToComplex is coerce_record_to_complex (parse_coerce.c:1014): a ROW expression is the row of the composite
// type target when its entries coerce to the fields. node is the value of type RECORD.
func (p *pstate) coerceRecordToComplex(node Expr, target uint32, cctx coercionContext, cformat CoercionForm, loc int) (Expr, error) {
	tname, err := p.typeName(target)
	if err != nil {
		return nil, err
	}
	// parser_coercion_errposition: the cast, or without one (a field of a row cast to another row) the expression.
	pos := loc
	if pos < 0 {
		pos = ExprLocation(node)
	}
	cannot := func(detail string, args ...any) error {
		e := p.errAt(pgerr.CannotCoerce, pos, "cannot cast type record to %s", tname)
		if detail != "" {
			e.Detail = fmt.Sprintf(detail, args...)
		}
		return e
	}
	switch n := node.(type) {
	case *RowExpr:
		fields, err := p.Cat.CompositeFields(p.ctx, target)
		if err != nil {
			return nil, err
		}
		if len(n.Args) < len(fields) {
			return nil, cannot("Input has too few columns.")
		}
		args := make([]Expr, len(fields))
		names := make([]string, len(fields))
		for i, f := range fields {
			arg := n.Args[i]
			from := ExprType(arg)
			c, err := p.coerceToTargetType(arg, from, f.OID, f.TypMod, cctx, CoerceImplicitCast, -1)
			if err != nil {
				return nil, err
			}
			if c == nil {
				fromName, err := p.typeName(from)
				if err != nil {
					return nil, err
				}
				toName, err := p.typeName(f.OID)
				if err != nil {
					return nil, err
				}
				return nil, cannot("Cannot cast type %s to %s in column %d.", fromName, toName, i+1)
			}
			args[i], names[i] = c, f.Name
		}
		if len(n.Args) > len(fields) {
			return nil, cannot("Input has too many columns.")
		}
		return &RowExpr{Args: args, RowTypeID: target, Format: cformat, ColNames: names, Loc: loc}, nil
	case *Var:
		if n.Att == 0 {
			return nil, p.unsupported(loc, "coercion of a whole-row reference to a composite type")
		}
	}
	return nil, cannot("")
}

// itemOfVar is the item of the scope that the range table entry of v is, nil when it has left the scope.
func (p *pstate) itemOfVar(v *Var) *ScopeItem {
	sc := p.sc
	for range v.LevelsUp {
		if sc == nil {
			return nil
		}
		sc = sc.Parent
	}
	if sc == nil {
		return nil
	}
	for _, item := range sc.Items {
		if item.RTIndex == v.RT {
			return item
		}
	}
	return nil
}

// parseComplexProjection is ParseComplexProjection (parse_func.c:1967): the field name of the composite value arg. It
// returns nil when arg has no such field. A RECORD that is not a ROW expression has fields that the analyzer cannot know.
func (p *pstate) parseComplexProjection(arg Expr, name string, loc int) (Expr, error) {
	if v, ok := arg.(*Var); ok && v.Att == 0 {
		if item := p.itemOfVar(v); item != nil {
			col, err := p.scanItemForColumn(item, v.LevelsUp, name, loc)
			return varOrNil(col), err
		}
	}
	typ := ExprType(arg)
	if typ == pgoid.RECORDOID {
		cols, err := p.outFields(arg)
		if err != nil {
			return nil, err
		}
		for i, c := range cols {
			if c.Name == name {
				return &FieldSelect{Arg: arg, FieldNum: int16(i + 1), ResultType: c.Type, TypMod: c.TypMod, Coll: c.Coll}, nil
			}
		}
		if cols != nil {
			return nil, nil
		}
		row, ok := arg.(*RowExpr)
		if !ok {
			return nil, p.unsupported(loc, "selecting a field of a record whose fields are unknown")
		}
		for i, n := range row.ColNames {
			if n == name {
				// The fields of a ROW expression are those of its arguments (get_expr_result_type).
				a := row.Args[i]
				return &FieldSelect{Arg: arg, FieldNum: int16(i + 1), ResultType: ExprType(a), TypMod: ExprTypMod(a), Coll: ExprCollation(a)}, nil
			}
		}
		return nil, nil
	}
	complex, err := p.isComplex(typ)
	if err != nil || !complex {
		return nil, err
	}
	fields, err := p.Cat.CompositeFields(p.ctx, typ)
	if err != nil {
		return nil, err
	}
	for _, f := range fields {
		if f.Name != name {
			continue
		}
		return &FieldSelect{Arg: arg, FieldNum: f.AttNum, ResultType: f.OID, TypMod: f.TypMod, Coll: f.Coll}, nil
	}
	return nil, nil
}

// unknownAttribute is unknown_attribute (parse_expr.c:391): the field name does not exist in the type of relref.
func (p *pstate) unknownAttribute(relref Expr, name string, loc int) error {
	if v, ok := relref.(*Var); ok && v.Att == 0 {
		if item := p.itemOfVar(v); item != nil {
			return p.errAt(pgerr.UndefinedColumn, loc, "column %s.%s does not exist", item.Name, name)
		}
	}
	typ := ExprType(relref)
	complex, err := p.isComplex(typ)
	if err != nil {
		return err
	}
	tn, err := p.typeName(typ)
	if err != nil {
		return err
	}
	switch {
	case complex:
		return p.errAt(pgerr.UndefinedColumn, loc, "column \"%s\" not found in data type %s", name, tn)
	case typ == pgoid.RECORDOID:
		return p.errAt(pgerr.UndefinedColumn, loc, "could not identify column \"%s\" in record data type", name)
	}
	return p.errAt(pgerr.WrongObjectType, loc, "column notation .%s applied to type %s, which is not a composite type", name, tn)
}

// expandRowReference is ExpandRowReference (parse_target.c:1425): one target entry for each field of the composite
// value expr, which is what (expr).* gives.
func (p *pstate) expandRowReference(expr Expr, loc int) ([]*TargetEntry, error) {
	if v, ok := expr.(*Var); ok && v.Att == 0 {
		if item := p.itemOfVar(v); item != nil {
			return p.expandNSItemAttrs(item, v.LevelsUp, loc), nil
		}
	}
	var hasSRF bool
	Walk(expr, func(e Expr) bool {
		switch n := e.(type) {
		case *FuncExpr:
			hasSRF = hasSRF || n.RetSet
		case *OpExpr:
			hasSRF = hasSRF || n.RetSet
		}
		return !hasSRF
	})
	if hasSRF {
		return nil, p.unsupported(loc, "row expansion of a set-returning function")
	}
	var tl []*TargetEntry
	add := func(e Expr, name string) {
		tl = append(tl, &TargetEntry{Expr: e, ResNo: p.nextResNo, ResName: name})
		p.nextResNo++
	}
	typ := ExprType(expr)
	if row, ok := expr.(*RowExpr); ok && typ == pgoid.RECORDOID {
		for i, a := range row.Args {
			add(a, row.ColNames[i])
		}
		return tl, nil
	}
	cols, err := p.outFields(expr)
	if err != nil {
		return nil, err
	}
	for i, c := range cols {
		add(&FieldSelect{Arg: expr, FieldNum: int16(i + 1), ResultType: c.Type, TypMod: c.TypMod, Coll: c.Coll}, c.Name)
	}
	if cols != nil {
		return tl, nil
	}
	complex, err := p.isComplex(typ)
	if err != nil {
		return nil, err
	}
	if !complex {
		if typ == pgoid.RECORDOID {
			return nil, p.unsupported(loc, "selecting a field of a record whose fields are unknown")
		}
		tn, err := p.typeName(typ)
		if err != nil {
			return nil, err
		}
		return nil, p.errAt(pgerr.WrongObjectType, loc, "type %s is not composite", tn)
	}
	fields, err := p.Cat.CompositeFields(p.ctx, typ)
	if err != nil {
		return nil, err
	}
	for _, f := range fields {
		add(&FieldSelect{Arg: expr, FieldNum: f.AttNum, ResultType: f.OID, TypMod: f.TypMod, Coll: f.Coll}, f.Name)
	}
	return tl, nil
}

// compositeColumns are the columns of a function in FROM whose result type is composite: one for each live field.
func (p *pstate) compositeColumns(typ uint32) ([]ScopeCol, error) {
	if complex, err := p.isComplex(typ); err != nil || !complex {
		return nil, err
	}
	fields, err := p.Cat.CompositeFields(p.ctx, typ)
	if err != nil {
		return nil, err
	}
	cols := make([]ScopeCol, len(fields))
	for i, f := range fields {
		cols[i] = ScopeCol{Name: f.Name, Type: f.OID, TypMod: f.TypMod, Coll: f.Coll}
	}
	return cols, nil
}

// expandIndirectionStar is ExpandIndirectionStar (parse_target.c:1348): the indirection without its last "*" is
// transformed, and the fields of its value are the target entries.
func (p *pstate) expandIndirectionStar(ind *nodes.A_Indirection) ([]*TargetEntry, error) {
	rest := *ind
	rest.Indirection = &nodes.List{Items: ind.Indirection.Items[:len(ind.Indirection.Items)-1]}
	expr, err := p.transformExpr(&rest)
	if err != nil {
		return nil, err
	}
	return p.expandRowReference(expr, ind.Loc.Start)
}
