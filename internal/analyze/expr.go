package analyze

import (
	"context"
	"math"
	"math/big"
	"strconv"
	"strings"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// Expr analyzes the expression n: transformExpr of parse_expr.c, then assign_expr_collations.
func (a *Analyzer) Expr(ctx context.Context, src string, n nodes.Node, sc *Scope, kind ExprKind) (Expr, error) {
	p := a.state(ctx, src, sc, kind)
	e, err := p.transformExpr(n)
	if err != nil {
		return nil, err
	}
	if err := p.assignExprCollations(e); err != nil {
		return nil, err
	}
	return e, nil
}

// transformExpr is transformExprRecurse. The nodes that later steps and work packages add give
// 0A000.
func (p *pstate) transformExpr(n nodes.Node) (Expr, error) {
	switch n := n.(type) {
	case *nodes.A_Const:
		return p.makeConst(n)
	case *nodes.TypeCast:
		return p.transformTypeCast(n)
	case *nodes.A_Expr:
		return p.transformAExpr(n)
	case *nodes.BoolExpr:
		return p.transformBoolExpr(n)
	case *nodes.CaseExpr:
		return p.transformCaseExpr(n)
	case *nodes.CoalesceExpr:
		return p.transformCoalesceExpr(n)
	case *nodes.MinMaxExpr:
		return p.transformMinMaxExpr(n)
	case *nodes.SQLValueFunction:
		return p.transformSQLValueFunction(n)
	case *nodes.MergeSupportFunc:
		return p.transformMergeSupportFunc(n)
	case *nodes.NullTest:
		return p.transformNullTest(n)
	case *nodes.BooleanTest:
		return p.transformBooleanTest(n)
	case *nodes.CollateClause:
		return p.transformCollateClause(n)
	case *nodes.FuncCall:
		return p.transformFuncCall(n)
	case *nodes.ColumnRef:
		return p.transformColumnRef(n)
	case *nodes.ParamRef:
		return p.transformParamRef(n)
	case *nodes.SubLink:
		return p.transformSubLink(n)
	case *nodes.GroupingFunc:
		return p.transformGroupingFunc(n)
	case *nodes.A_ArrayExpr:
		return p.transformArrayExpr(n, 0, 0, -1)
	case *nodes.A_Indirection:
		return p.transformIndirection(n)
	case *nodes.SetToDefault:
		// Only INSERT and UPDATE accept DEFAULT, and they replace it before they get here.
		return nil, p.errAt(pgerr.SyntaxError, n.Loc.Start, "DEFAULT is not allowed in this context")
	case *nodes.RowExpr:
		return p.transformRowExpr(n, false)
	case *nodes.JsonObjectConstructor, *nodes.JsonArrayConstructor, *nodes.JsonArrayQueryConstructor, *nodes.JsonObjectAgg,
		*nodes.JsonArrayAgg, *nodes.JsonParseExpr, *nodes.JsonScalarExpr, *nodes.JsonSerializeExpr, *nodes.JsonIsPredicate:
		return p.transformJsonExpr(n)
	case *nodes.JsonFuncExpr:
		return p.transformJsonFuncExpr(n)
	case *preAnalyzed:
		return n.x, nil
	}
	if name, loc, ok := sqlFeature(n); ok {
		return nil, p.unsupported(loc, "%s", name)
	}
	return nil, p.unsupported(nodeLoc(n), "%T", n)
}

// xmlNames are the SQL names of the XML expressions.
var xmlNames = [...]string{nodes.IS_XMLCONCAT: "XMLCONCAT", nodes.IS_XMLELEMENT: "XMLELEMENT", nodes.IS_XMLFOREST: "XMLFOREST",
	nodes.IS_XMLPARSE: "XMLPARSE", nodes.IS_XMLPI: "XMLPI", nodes.IS_XMLROOT: "XMLROOT", nodes.IS_XMLSERIALIZE: "XMLSERIALIZE",
	nodes.IS_DOCUMENT: "IS DOCUMENT"}

// sqlFeature is the SQL name and position of an XML or SQL/JSON expression, which pqlite does not analyze.
func sqlFeature(n nodes.Node) (string, int, bool) {
	switch n := n.(type) {
	case *nodes.XmlExpr:
		if int(n.Op) < len(xmlNames) {
			return xmlNames[n.Op], n.Loc.Start, true
		}
		return "XML", n.Loc.Start, true
	case *nodes.XmlSerialize:
		return "XMLSERIALIZE", n.Loc.Start, true
	}
	return "", 0, false
}

// nodeLoc is the byte offset of a node, for the error of one that is not supported.
func nodeLoc(n nodes.Node) int {
	switch n := n.(type) {
	case *nodes.ColumnRef:
		return n.Loc.Start
	case *nodes.A_Expr:
		return n.Loc.Start
	case *nodes.FuncCall:
		return n.Loc.Start
	case *nodes.TypeCast:
		return n.Loc.Start
	}
	return -1
}

// makeConst is make_const (parse_node.c:347). A numeric constant is a Const of type numeric whose
// value is numeric_in of the literal (1e3 is 1000, .5 is 0.5), as there; an error of numeric_in
// carries the location of the literal (parse_node.c:416). An oversize 0x, 0o or 0b literal is read
// as its decimal text. A bit string is a Const of type bit.
func (p *pstate) makeConst(ac *nodes.A_Const) (Expr, error) {
	loc := ac.Loc.Start
	if ac.Isnull {
		return &Const{Type: pgoid.UNKNOWNOID, TypMod: -1, IsNull: true, Loc: loc}, nil
	}
	con := &Const{TypMod: -1, Loc: loc}
	switch v := ac.Val.(type) {
	case *nodes.Integer:
		con.Type, con.Val = intConstType(v.Ival), v.Ival
	case *nodes.Float:
		// Could be an oversize integer as well as a float.
		n, err := strconv.ParseInt(v.Fval, 10, 64)
		if err != nil {
			t, ok := pgtypes.Lookup(pgoid.NUMERICOID)
			if !ok {
				return nil, pgerr.New(pgerr.InternalError, "no codec for type numeric")
			}
			d, err := t.In(radixToDecimal(v.Fval), -1, p.Env)
			if err != nil {
				return nil, p.atLoc(err, loc)
			}
			con.Type, con.Val = pgoid.NUMERICOID, d
			break
		}
		con.Type, con.Val = intConstType(n), n
	case *nodes.Boolean:
		con.Type, con.Val = pgoid.BOOLOID, int64(0)
		if v.Boolval {
			con.Val = int64(1)
		}
	case *nodes.String:
		con.Type, con.Val = pgoid.UNKNOWNOID, v.Str // coerced later
	case *nodes.BitString: // bit_in(str, 0, -1)
		t, ok := pgtypes.Lookup(pgoid.BITOID)
		if !ok {
			return nil, pgerr.New(pgerr.InternalError, "no codec for type bit")
		}
		d, err := t.In(v.Bsval, -1, p.Env)
		if err != nil {
			return nil, p.atLoc(err, loc)
		}
		con.Type, con.Val = pgoid.BITOID, d
	default:
		return nil, pgerr.New(pgerr.InternalError, "unrecognized node type: %T", ac.Val)
	}
	return con, nil
}

// radixToDecimal is the decimal text of a 0x, 0o or 0b literal that does not fit int8, which
// PostgreSQL scans as a numeric of the same value (scan.l hexfail, octfail, binfail); any other
// text is returned as it is.
func radixToDecimal(text string) string {
	digits, neg := strings.TrimLeft(text, "+-"), strings.HasPrefix(text, "-")
	if len(digits) < 2 || digits[0] != '0' {
		return text
	}
	base := 0
	switch digits[1] {
	case 'x', 'X':
		base = 16
	case 'o', 'O':
		base = 8
	case 'b', 'B':
		base = 2
	default:
		return text
	}
	v, ok := new(big.Int).SetString(strings.ReplaceAll(digits[2:], "_", ""), base)
	if !ok {
		return text
	}
	if neg {
		v.Neg(v)
	}
	return v.String()
}

// intConstType is int4 for a value that fits, else int8.
func intConstType(v int64) uint32 {
	if v >= math.MinInt32 && v <= math.MaxInt32 {
		return pgoid.INT4OID
	}
	return pgoid.INT8OID
}

// transformTypeCast is transformTypeCast of parse_expr.c.
func (p *pstate) transformTypeCast(tc *nodes.TypeCast) (Expr, error) {
	// Look up the type name first.
	target, typmod, err := p.typenameType(tc.TypeName)
	if err != nil {
		return nil, err
	}
	// An ARRAY[] construct cast to an array type gets the type passed down, which avoids some
	// cases where it would be inferred wrong.
	var arg Expr
	if ac, ok := tc.Arg.(*nodes.A_ArrayExpr); ok {
		elem, err := p.elementType(target)
		if err != nil {
			return nil, err
		}
		if elem != 0 {
			arg, err = p.transformArrayExpr(ac, target, elem, typmod)
		} else {
			arg, err = p.transformExpr(tc.Arg)
		}
		if err != nil {
			return nil, err
		}
	} else if arg, err = p.transformExpr(tc.Arg); err != nil {
		return nil, err
	}
	// The location of the cast is that of :: or CAST, or else of the type name.
	loc := opLoc(tc.OpLoc, tc.Loc)
	if loc < 0 {
		loc = tc.TypeName.Loc.Start
	}
	input := ExprType(arg)
	result, err := p.coerceToTargetType(arg, input, target, typmod, coerceExplicit, CoerceExplicitCast, loc)
	if err != nil {
		return nil, err
	}
	if result == nil {
		a, err := p.typeName(input)
		if err != nil {
			return nil, err
		}
		b, err := p.typeName(target)
		if err != nil {
			return nil, err
		}
		return nil, p.errAt(pgerr.CannotCoerce, coercionErrLoc(loc, arg), "cannot cast type %s to %s", a, b)
	}
	return result, nil
}

// coercionErrLoc is the location of parser_coercion_errposition: the coercion's own when it has
// one, else the expression's.
func coercionErrLoc(loc int, e Expr) int {
	if loc >= 0 {
		return loc
	}
	return ExprLocation(e)
}
