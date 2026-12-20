package ddl

import (
	"bytes"
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/LeanFoundry/pqlite/internal/analyze"
	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

// The deparser is the part of ruleutils.c that pg_get_constraintdef, pg_get_indexdef and pg_get_expr use: the
// expression printer get_rule_expr and its helpers for the node kinds that a default, a CHECK constraint or an
// index can hold, and the workers of the two definitions. A node of another kind is an internal error rather than
// a guess at its text.

// The pretty flags of ruleutils.c (PRETTYFLAG_PAREN, PRETTYFLAG_INDENT, PRETTYFLAG_SCHEMA).
const (
	PrettyParen = 1 << iota
	PrettyIndent
	PrettySchema
)

// PrettyFlags is GET_PRETTY_FLAGS (ruleutils.c:93): every flag when pretty, else only the indentation. The
// functions without a pretty argument use PrettyIndent alone.
func PrettyFlags(pretty bool) int {
	if pretty {
		return PrettyParen | PrettyIndent | PrettySchema
	}
	return PrettyIndent
}

const (
	prettyIndentStd   = 8  // PRETTYINDENT_STD
	prettyIndentVar   = 4  // PRETTYINDENT_VAR
	prettyIndentLimit = 40 // PRETTYINDENT_LIMIT
)

// pgCatalogNamespace is the OID of pg_catalog, whose functions and operators the deparser prints without a
// schema, as generate_function_name and generate_operator_name do when they are visible on the search path
// (ruleutils.c:13389, 13494). Pqlite has no operator of another schema, and assumes pg_catalog is not shadowed.
const pgCatalogNamespace = 11

// Deparser holds what the printing depends on besides the catalog: the search path that decides which names
// need a schema (a nil Path is the path "public"), the session settings that the output of a constant follows,
// Escape, which is standard_conforming_strings off, and RegName, which writes the value of a reg* constant as its
// output function does (the name, or the number if there is none or RegName is nil).
type Deparser struct {
	Cat     *catalog.Snapshot
	Path    *catalog.SearchPath
	Env     *pgtypes.Env
	Escape  bool
	RegName func(ctx context.Context, regType, oid uint32) (name string, ok bool, err error)
}

// dp is one run of the printer: the buffer, the indentation, the flags and the columns of the relation that the
// Vars of the expressions refer to.
type dp struct {
	*Deparser
	ctx    context.Context
	flags  int
	indent int
	buf    []byte
	attrs  []*catalog.Attribute
	// rtNames names the range table entries that the Vars of the expression refer to, the first for RT 1; a Var
	// then prints with its entry's name in front, as a deparse_context with varprefix does. Nil for no prefix.
	rtNames []string
	ana     *analyze.Analyzer // for the names of types, made when the first one is needed
	// The printing of a query (deparse_query.go): query is set for it, wrapColumn is the column that a line of the
	// target list wraps at, and the state is what get_query_def makes anew for each query.
	query      bool
	wrapColumn int
	queryState
}

// deparseError carries an error out of the recursion of the printer.
type deparseError struct{ err error }

func (d *dp) check(err error) {
	if err != nil {
		panic(deparseError{err})
	}
}

func (d *dp) unsupported(what any) {
	if d.query {
		kind := strings.TrimPrefix(fmt.Sprintf("%T", what), "*analyze.")
		d.notYetView("an expression of kind " + kind)
	}
	panic(deparseError{pgerr.New(pgerr.InternalError, "deparse: unsupported node %T", what)})
}

// run prints with the function f.
func (p *Deparser) run(ctx context.Context, flags int, f func(d *dp)) (s string, err error) {
	d := &dp{Deparser: p, ctx: ctx, flags: flags}
	defer func() {
		if r := recover(); r != nil {
			e, ok := r.(deparseError)
			if !ok {
				panic(r)
			}
			err = e.err
		}
	}()
	f(d)
	return string(d.buf), nil
}

func (d *dp) w(s string)    { d.buf = append(d.buf, s...) }
func (d *dp) paren() bool   { return d.flags&PrettyParen != 0 }
func (d *dp) pretty() bool  { return d.flags&PrettyIndent != 0 }
func (d *dp) noParen() bool { return d.flags&PrettyParen == 0 }

// path is the search path of the names, "public" for a nil Path.
func (d *dp) path() *catalog.SearchPath {
	if d.Path == nil {
		p, err := d.Cat.ResolveSearchPath(d.ctx, []string{"public"}, "", 0)
		d.check(err)
		d.Path = p
	}
	return d.Path
}

// sub prints with f into a buffer of its own, as deparse_expression_pretty does.
func (d *dp) sub(f func()) string {
	buf, indent := d.buf, d.indent
	d.buf, d.indent = nil, 0
	f()
	s := string(d.buf)
	d.buf, d.indent = buf, indent
	return s
}

// analyzer is the Analyzer that the names of types and the operators of a sort need, made when the first is needed.
func (d *dp) analyzer() *analyze.Analyzer {
	if d.ana == nil {
		d.ana = &analyze.Analyzer{Cat: d.Cat, Path: d.path()}
	}
	return d.ana
}

// typeName is format_type_with_typemod.
func (d *dp) typeName(typ uint32, typmod int32) string {
	s, err := d.analyzer().FormatTypeWithTypmod(d.ctx, typ, typmod)
	d.check(err)
	return s
}

// namespaceName is get_namespace_name_or_temp.
func (d *dp) namespaceName(oid uint32) string {
	if oid == d.path().Temp && oid != 0 {
		return "pg_temp"
	}
	n, err := d.Cat.Namespace(d.ctx, oid)
	d.check(err)
	if n == nil {
		d.check(pgerr.New(pgerr.InternalError, "cache lookup failed for namespace %d", oid))
	}
	return n.Name
}

func (d *dp) class(oid uint32) *catalog.Class {
	c, err := d.Cat.Class(d.ctx, oid)
	d.check(err)
	if c == nil {
		d.check(pgerr.New(pgerr.InternalError, "cache lookup failed for relation %d", oid))
	}
	return c
}

// relationName is generate_relation_name: the schema is there when the relation is not visible on the path.
func (d *dp) relationName(oid uint32) string {
	c := d.class(oid)
	id, err := d.Cat.RelationID(d.ctx, d.path(), "", c.Name)
	d.check(err)
	if id == oid {
		return analyze.QuoteIdentifier(c.Name)
	}
	return analyze.QuoteIdentifier(d.namespaceName(c.Namespace)) + "." + analyze.QuoteIdentifier(c.Name)
}

// qualifiedRelationName is generate_qualified_relation_name: always with the schema.
func (d *dp) qualifiedRelationName(oid uint32) string {
	c := d.class(oid)
	return analyze.QuoteIdentifier(d.namespaceName(c.Namespace)) + "." + analyze.QuoteIdentifier(c.Name)
}

// collationName is generate_collation_name.
func (d *dp) collationName(oid uint32) string {
	c, err := d.Cat.Collation(d.ctx, oid)
	d.check(err)
	if c == nil {
		d.check(pgerr.New(pgerr.InternalError, "cache lookup failed for collation %d", oid))
	}
	id, err := d.Cat.CollationID(d.ctx, d.path(), "", c.Name)
	d.check(err)
	if id == oid {
		return analyze.QuoteIdentifier(c.Name)
	}
	return analyze.QuoteIdentifier(d.namespaceName(c.Namespace)) + "." + analyze.QuoteIdentifier(c.Name)
}

// columnName is get_attname.
func (d *dp) columnName(relid uint32, num int16) string {
	attrs, err := d.Cat.Attributes(d.ctx, relid)
	d.check(err)
	j := slices.IndexFunc(attrs, func(a *catalog.Attribute) bool { return a.Num == num && !a.IsDropped })
	if j < 0 {
		d.check(pgerr.New(pgerr.InternalError, "cache lookup failed for attribute %d of relation %d", num, relid))
	}
	return analyze.QuoteIdentifier(attrs[j].Name)
}

// columnList is decompile_column_index_array: the names of the columns num of relid, separated by commas; the
// last is the PERIOD column if withPeriod.
func (d *dp) columnList(relid uint32, nums []int16, withPeriod bool) string {
	names := make([]string, len(nums))
	for i, n := range nums {
		names[i] = d.columnName(relid, n)
		if withPeriod && i > 0 && i == len(nums)-1 {
			names[i] = "PERIOD " + names[i]
		}
	}
	return strings.Join(names, ", ")
}

// keyword is appendContextKeyword (ruleutils.c:9121): with PrettyIndent, a line break and the indentation
// around str.
func (d *dp) keyword(str string, before, after, plus int) {
	if !d.pretty() {
		d.w(str)
		return
	}
	d.indent += before
	for len(d.buf) > 0 && d.buf[len(d.buf)-1] == ' ' {
		d.buf = d.buf[:len(d.buf)-1]
	}
	d.buf = append(d.buf, '\n')
	var amount int
	if d.indent < prettyIndentLimit {
		amount = max(d.indent, 0) + plus
	} else {
		amount = prettyIndentLimit + (d.indent-prettyIndentLimit)/(prettyIndentStd/2)
		amount %= prettyIndentLimit
		amount += plus
	}
	d.buf = append(d.buf, strings.Repeat(" ", amount)...)
	d.w(str)
	d.indent = max(d.indent+after, 0)
}

// exprList is get_rule_expr of a List: the items separated by commas.
func (d *dp) exprList(l []analyze.Expr, showImplicit bool) {
	for i, e := range l {
		if i > 0 {
			d.w(", ")
		}
		d.expr(e, showImplicit)
	}
}

// exprParen is get_rule_expr_paren (ruleutils.c:9194): the expression, in parentheses if the PAREN flag is set and
// it is not simple in the context of its parent.
func (d *dp) exprParen(e, parent analyze.Expr, showImplicit bool) {
	need := d.paren() && !d.simple(e, parent)
	if need {
		d.w("(")
	}
	d.expr(e, showImplicit)
	if need {
		d.w(")")
	}
}

// printSubscripts is printSubscripts (ruleutils.c:13131); an omitted bound prints nothing.
func (d *dp) printSubscripts(n *analyze.SubscriptingRef) {
	for i, upper := range n.Upper {
		d.w("[")
		if i < len(n.Lower) {
			if n.Lower[i] != nil {
				d.expr(n.Lower[i], false)
			}
			d.w(":")
		}
		if upper != nil {
			d.expr(upper, false)
		}
		d.w("]")
	}
}

// simple is isSimpleNode (ruleutils.c:8877) with PRETTYFLAG_PAREN, which is set whenever it is asked: whether e
// needs no parentheses as an operand of parent.
func (d *dp) simple(e, parent analyze.Expr) bool {
	switch n := e.(type) {
	case nil:
		return false
	case *analyze.Var, *analyze.Const, *analyze.Param, *analyze.SetToDefault:
		return true
	case *analyze.ArrayExpr, *analyze.CoalesceExpr, *analyze.MinMaxExpr, *analyze.SQLValueFunction, *analyze.NullIfExpr,
		*analyze.Aggref, *analyze.FuncExpr, *analyze.CaseExpr, *analyze.SubscriptingRef,
		*analyze.GroupingFunc, *analyze.WindowFunc, *analyze.JsonConstructorExpr, *analyze.JsonExpr:
		return true
	case *analyze.JsonValueExpr:
		return d.simple(n.Raw, n)
	case *analyze.RelabelType:
		return d.simple(n.Arg, n)
	case *analyze.CoerceViaIO:
		return d.simple(n.Arg, n)
	case *analyze.ArrayCoerceExpr:
		return d.simple(n.Arg, n)
	case *analyze.CoerceToDomain:
		return d.simple(n.Arg, n)
	case *analyze.CoerceToDomainValue:
		return true
	case *analyze.OpExpr:
		if p, ok := parent.(*analyze.OpExpr); ok {
			op, parentOp := d.simpleBinaryOp(n), d.simpleBinaryOp(p)
			if op == "" || parentOp == "" {
				return false
			}
			low, high := strings.ContainsAny(op, "+-"), strings.ContainsAny(op, "*/%")
			lowParent, highParent := strings.ContainsAny(parentOp, "+-"), strings.ContainsAny(parentOp, "*/%")
			switch {
			case !low && !high, !lowParent && !highParent:
				return false
			case high && lowParent:
				return true
			case low && highParent:
				return false
			}
			return p.Args[0] == analyze.Expr(n)
		}
		return d.simpleUnder(parent)
	case *analyze.SubLink, *analyze.NullTest, *analyze.BooleanTest, *analyze.DistinctExpr, *analyze.JsonIsPredicate:
		return d.simpleUnder(parent)
	case *analyze.BoolExpr:
		if p, ok := parent.(*analyze.BoolExpr); ok {
			switch n.Op {
			case analyze.NotExpr, analyze.AndExpr:
				return p.Op == analyze.AndExpr || p.Op == analyze.OrExpr
			case analyze.OrExpr:
				return p.Op == analyze.OrExpr
			}
			return false
		}
		return d.simpleUnder(parent)
	}
	return false
}

// simpleUnder is the part of isSimpleNode for the nodes that have parentheses of their own or none that
// parent could do without: it depends on the kind of the parent.
func (d *dp) simpleUnder(parent analyze.Expr) bool {
	switch p := parent.(type) {
	case *analyze.FuncExpr:
		return p.Format != analyze.CoerceExplicitCast && p.Format != analyze.CoerceImplicitCast && p.Format != analyze.CoerceSQLSyntax
	case *analyze.BoolExpr, *analyze.ArrayExpr, *analyze.CoalesceExpr, *analyze.MinMaxExpr, *analyze.NullIfExpr,
		*analyze.Aggref, *analyze.CaseExpr, *analyze.SubscriptingRef, *analyze.GroupingFunc,
		*analyze.WindowFunc, *analyze.JsonExpr:
		return true
	}
	return false
}

// simpleBinaryOp is get_simple_binary_op_name (ruleutils.c:8851): the name of a binary operator that has
// one character, else "".
func (d *dp) simpleBinaryOp(o *analyze.OpExpr) string {
	if len(o.Args) != 2 {
		return ""
	}
	if name := d.operatorName(o.OpNo); len(name) == 1 {
		return name
	}
	return ""
}

// operatorName is generate_operator_name (ruleutils.c:13494).
func (d *dp) operatorName(oid uint32) string {
	op, err := d.Cat.Operator(d.ctx, oid)
	d.check(err)
	if op == nil {
		d.check(pgerr.New(pgerr.InternalError, "cache lookup failed for operator %d", oid))
	}
	if op.Namespace == pgCatalogNamespace {
		return op.Name
	}
	return "OPERATOR(" + analyze.QuoteIdentifier(d.namespaceName(op.Namespace)) + "." + op.Name + ")"
}

// functionName is generate_function_name (ruleutils.c:13389): the schema is there when the function is not
// visible on the path. A function of pg_catalog never has one. The choice among functions of the same name
// by their argument types is not modelled.
func (d *dp) functionName(oid uint32) string {
	p, err := d.Cat.Proc(d.ctx, oid)
	d.check(err)
	if p == nil {
		d.check(pgerr.New(pgerr.InternalError, "cache lookup failed for function %d", oid))
	}
	name := analyze.QuoteIdentifier(p.Name)
	if p.Namespace == pgCatalogNamespace {
		return name
	}
	cands, err := d.Cat.FuncCandidates(d.ctx, d.path(), "", p.Name)
	d.check(err)
	if slices.ContainsFunc(catalog.DistinctProcs(cands), func(c *catalog.Proc) bool { return c.OID == oid }) {
		return name
	}
	return analyze.QuoteIdentifier(d.namespaceName(p.Namespace)) + "." + name
}

// systemColumnNames are the names of the system columns, for the attribute numbers -1 to -6.
var systemColumnNames = [...]string{"ctid", "xmin", "cmin", "xmax", "cmax", "tableoid"}

// expr is get_rule_expr (ruleutils.c:9291); showImplicit is its showimplicit.
func (d *dp) expr(e analyze.Expr, showImplicit bool) {
	switch n := e.(type) {
	case nil:
	case *analyze.Var:
		if d.query {
			d.getVariable(n, 0, false)
			return
		}
		if n.LevelsUp != 0 || n.Att == 0 {
			d.check(notYet("a whole-row or outer reference in a deparsed expression"))
		}
		if n.Att < 0 {
			if d.rtNames != nil {
				d.w(d.rtNames[n.RT-1] + ".")
			}
			d.w(systemColumnNames[-n.Att-1])
			return
		}
		j := slices.IndexFunc(d.attrs, func(a *catalog.Attribute) bool { return a.Num == n.Att && !a.IsDropped })
		if j < 0 {
			d.check(pgerr.New(pgerr.InternalError, "cache lookup failed for attribute %d of an expression", n.Att))
		}
		if d.rtNames != nil {
			d.w(d.rtNames[n.RT-1] + ".")
		}
		d.w(analyze.QuoteIdentifier(d.attrs[j].Name))
	case *analyze.Const:
		d.constant(n, 0)
	case *analyze.FuncExpr:
		d.funcExpr(n, showImplicit)
	case *analyze.OpExpr:
		d.opExpr(n)
	case *analyze.DistinctExpr:
		if d.noParen() {
			d.w("(")
		}
		d.exprParen(n.Args[0], n, true)
		d.w(" IS DISTINCT FROM ")
		d.exprParen(n.Args[1], n, true)
		if d.noParen() {
			d.w(")")
		}
	case *analyze.NullIfExpr:
		d.w("NULLIF(")
		d.exprList(n.Args, true)
		d.w(")")
	case *analyze.ScalarArrayOpExpr:
		if d.noParen() {
			d.w("(")
		}
		d.exprParen(n.Args[0], n, true)
		op := "ALL"
		if n.UseOr {
			op = "ANY"
		}
		d.w(" " + d.operatorName(n.OpNo) + " " + op + " (")
		d.exprParen(n.Args[1], n, true)
		if sl, ok := n.Args[1].(*analyze.SubLink); ok && sl.Kind == analyze.SubLinkExpr {
			d.w("::" + d.typeName(analyze.ExprType(sl), analyze.ExprTypMod(sl)))
		}
		d.w(")")
		if d.noParen() {
			d.w(")")
		}
	case *analyze.BoolExpr:
		if d.query && n.RowCmp {
			d.notYetView("a row comparison")
		}
		if d.noParen() {
			d.w("(")
		}
		switch n.Op {
		case analyze.AndExpr, analyze.OrExpr:
			sep := " AND "
			if n.Op == analyze.OrExpr {
				sep = " OR "
			}
			for i, a := range n.Args {
				if i > 0 {
					d.w(sep)
				}
				d.exprParen(a, n, false)
			}
		case analyze.NotExpr:
			d.w("NOT ")
			d.exprParen(n.Args[0], n, false)
		default:
			d.check(pgerr.New(pgerr.InternalError, "unrecognized boolop: %d", n.Op))
		}
		if d.noParen() {
			d.w(")")
		}
	case *analyze.RelabelType:
		if n.Format == analyze.CoerceImplicitCast && !showImplicit {
			d.exprParen(n.Arg, n, false)
		} else {
			d.coercion(n.Arg, n.ResultType, n.ResultTypMod, n)
		}
	case *analyze.CoerceViaIO:
		if n.Format == analyze.CoerceImplicitCast && !showImplicit {
			d.exprParen(n.Arg, n, false)
		} else {
			d.coercion(n.Arg, n.ResultType, -1, n)
		}
	case *analyze.ArrayCoerceExpr:
		if n.Format == analyze.CoerceImplicitCast && !showImplicit {
			d.exprParen(n.Arg, n, false)
		} else {
			d.coercion(n.Arg, n.ResultType, n.ResultTypMod, n)
		}
	case *analyze.CoerceToDomain:
		if n.Format == analyze.CoerceImplicitCast && !showImplicit {
			d.exprParen(n.Arg, n, false)
		} else {
			d.coercion(n.Arg, n.ResultType, n.ResultTypMod, n)
		}
	case *analyze.CoerceToDomainValue:
		d.w("VALUE")
	case *analyze.CollateExpr:
		if d.noParen() {
			d.w("(")
		}
		d.exprParen(n.Arg, n, showImplicit)
		d.w(" COLLATE " + d.collationName(n.CollOID))
		if d.noParen() {
			d.w(")")
		}
	case *analyze.CaseExpr:
		d.caseExpr(n)
	case *analyze.CaseTestExpr:
		d.w("CASE_TEST_EXPR")
	case *analyze.SubscriptingRef:
		// The container is parenthesized unless it is a Var; another SubscriptingRef must be.
		_, isVar := n.Container.(*analyze.Var)
		if !isVar {
			d.w("(")
		}
		d.expr(n.Container, showImplicit)
		if !isVar {
			d.w(")")
		}
		d.printSubscripts(n)
	case *analyze.ArrayExpr:
		d.w("ARRAY[")
		d.exprList(n.Elems, true)
		d.w("]")
		if len(n.Elems) == 0 {
			d.w("::" + d.typeName(n.ArrayType, -1))
		}
	case *analyze.CoalesceExpr:
		d.w("COALESCE(")
		d.exprList(n.Args, true)
		d.w(")")
	case *analyze.MinMaxExpr:
		if n.Op == analyze.IsGreatest {
			d.w("GREATEST(")
		} else {
			d.w("LEAST(")
		}
		d.exprList(n.Args, true)
		d.w(")")
	case *analyze.SQLValueFunction:
		d.w(svfText(n))
	case *analyze.NullTest:
		if d.noParen() {
			d.w("(")
		}
		d.exprParen(n.Arg, n, true)
		scalar := n.ArgIsRow || !d.isRowType(analyze.ExprType(n.Arg))
		switch {
		case scalar && n.Test == analyze.IsNull:
			d.w(" IS NULL")
		case scalar:
			d.w(" IS NOT NULL")
		case n.Test == analyze.IsNull:
			d.w(" IS NOT DISTINCT FROM NULL")
		default:
			d.w(" IS DISTINCT FROM NULL")
		}
		if d.noParen() {
			d.w(")")
		}
	case *analyze.BooleanTest:
		if d.noParen() {
			d.w("(")
		}
		d.exprParen(n.Arg, n, false)
		d.w([...]string{" IS TRUE", " IS NOT TRUE", " IS FALSE", " IS NOT FALSE", " IS UNKNOWN", " IS NOT UNKNOWN"}[n.Test])
		if d.noParen() {
			d.w(")")
		}
	case *analyze.Param:
		if n.Kind != 0 || !d.query {
			d.unsupported(e)
		}
		d.w("$" + strconv.Itoa(n.ID))
	case *analyze.Aggref:
		d.aggref(n)
	case *analyze.GroupingFunc:
		d.w("GROUPING(")
		d.exprList(n.Args, true)
		d.w(")")
	case *analyze.WindowFunc:
		d.windowFunc(n)
	case *analyze.JsonValueExpr:
		d.expr(n.Raw, false)
		d.jsonFormat(n.Format)
	case *analyze.JsonConstructorExpr:
		d.jsonConstructor(n)
	case *analyze.JsonIsPredicate:
		d.jsonIsPredicate(n)
	case *analyze.JsonExpr:
		d.jsonExpr(n, showImplicit)
	case *analyze.SubLink:
		d.sublink(n)
	default:
		d.unsupported(e)
	}
}

// isRowType is type_is_rowtype: a composite type or record.
func (d *dp) isRowType(typ uint32) bool {
	if typ == pgoid.RECORDOID {
		return true
	}
	t, err := d.Cat.Type(d.ctx, typ)
	d.check(err)
	return t != nil && t.Typtype == 'c'
}

func svfText(n *analyze.SQLValueFunction) string {
	switch n.Op {
	case analyze.SVFCurrentDate:
		return "CURRENT_DATE"
	case analyze.SVFCurrentTime:
		return "CURRENT_TIME"
	case analyze.SVFCurrentTimeN:
		return fmt.Sprintf("CURRENT_TIME(%d)", n.TypMod)
	case analyze.SVFCurrentTimestamp:
		return "CURRENT_TIMESTAMP"
	case analyze.SVFCurrentTimestampN:
		return fmt.Sprintf("CURRENT_TIMESTAMP(%d)", n.TypMod)
	case analyze.SVFLocalTime:
		return "LOCALTIME"
	case analyze.SVFLocalTimeN:
		return fmt.Sprintf("LOCALTIME(%d)", n.TypMod)
	case analyze.SVFLocalTimestamp:
		return "LOCALTIMESTAMP"
	case analyze.SVFLocalTimestampN:
		return fmt.Sprintf("LOCALTIMESTAMP(%d)", n.TypMod)
	case analyze.SVFCurrentRole:
		return "CURRENT_ROLE"
	case analyze.SVFCurrentUser:
		return "CURRENT_USER"
	case analyze.SVFUser:
		return "USER"
	case analyze.SVFSessionUser:
		return "SESSION_USER"
	case analyze.SVFCurrentCatalog:
		return "CURRENT_CATALOG"
	}
	return "CURRENT_SCHEMA"
}

// stripImplicitCoercions is strip_implicit_coercions (nodeFuncs.c:705).
func stripImplicitCoercions(e analyze.Expr) analyze.Expr {
	switch n := e.(type) {
	case *analyze.FuncExpr:
		if n.Format == analyze.CoerceImplicitCast {
			return stripImplicitCoercions(n.Args[0])
		}
	case *analyze.RelabelType:
		if n.Format == analyze.CoerceImplicitCast {
			return stripImplicitCoercions(n.Arg)
		}
	case *analyze.CoerceViaIO:
		if n.Format == analyze.CoerceImplicitCast {
			return stripImplicitCoercions(n.Arg)
		}
	case *analyze.ArrayCoerceExpr:
		if n.Format == analyze.CoerceImplicitCast {
			return stripImplicitCoercions(n.Arg)
		}
	case *analyze.CoerceToDomain:
		if n.Format == analyze.CoerceImplicitCast {
			return stripImplicitCoercions(n.Arg)
		}
	}
	return e
}

// caseExpr is the T_CaseExpr arm of get_rule_expr (ruleutils.c:9825).
func (d *dp) caseExpr(c *analyze.CaseExpr) {
	d.keyword("CASE", 0, prettyIndentVar, 0)
	if c.Arg != nil {
		d.w(" ")
		d.expr(c.Arg, true)
	}
	for _, when := range c.Whens {
		w := when.Cond
		if c.Arg != nil {
			// The parser writes "CaseTestExpr = RHS": show the right side alone.
			if o, ok := w.(*analyze.OpExpr); ok && len(o.Args) == 2 {
				if _, ok := stripImplicitCoercions(o.Args[0]).(*analyze.CaseTestExpr); ok {
					w = o.Args[1]
				}
			}
		}
		if !d.pretty() {
			d.w(" ")
		}
		d.keyword("WHEN ", 0, 0, 0)
		d.expr(w, false)
		d.w(" THEN ")
		d.expr(when.Result, true)
	}
	if !d.pretty() {
		d.w(" ")
	}
	d.keyword("ELSE ", 0, 0, 0)
	d.expr(c.Default, true)
	if !d.pretty() {
		d.w(" ")
	}
	d.keyword("END", -prettyIndentVar, 0, 0)
}

// opExpr is get_oper_expr (ruleutils.c:10829).
func (d *dp) opExpr(o *analyze.OpExpr) {
	if d.noParen() {
		d.w("(")
	}
	name := d.operatorName(o.OpNo)
	if len(o.Args) == 2 {
		d.exprParen(o.Args[0], o, true)
		d.w(" " + name + " ")
		d.exprParen(o.Args[1], o, true)
	} else {
		d.w(name + " ")
		d.exprParen(o.Args[0], o, true)
	}
	if d.noParen() {
		d.w(")")
	}
}

// funcExpr is get_func_expr (ruleutils.c:10869): a cast prints as arg::type, a call written in SQL syntax as
// that syntax, and any other call as name(args) with every argument's implicit casts shown.
func (d *dp) funcExpr(f *analyze.FuncExpr, showImplicit bool) {
	if f.Format == analyze.CoerceImplicitCast && !showImplicit {
		d.exprParen(f.Args[0], f, false)
		return
	}
	if f.Format == analyze.CoerceExplicitCast || f.Format == analyze.CoerceImplicitCast {
		d.coercion(f.Args[0], f.ResultType, lengthCoercion(f), f)
		return
	}
	if f.Format == analyze.CoerceSQLSyntax && d.sqlSyntax(f) {
		return
	}
	d.w(d.functionName(f.FuncID) + "(")
	args, names := d.writtenArgs(f)
	for i, a := range args {
		if i > 0 {
			d.w(", ")
		}
		if f.Variadic && i == len(args)-1 {
			d.w("VARIADIC ")
		}
		if names[i] != "" {
			d.w(analyze.QuoteIdentifier(names[i]) + " => ") // a NamedArgExpr (ruleutils.c:9416)
		}
		d.expr(a, true)
	}
	d.w(")")
}

// writtenArgs are the arguments of the call f as it was written, the form that PostgreSQL stores and prints: without
// the defaults that the analyzer filled in, in the order of the call, with the names of the arguments that had one.
func (d *dp) writtenArgs(f *analyze.FuncExpr) (args []analyze.Expr, names []string) {
	if f.ArgNums == nil {
		n := len(f.Args) - f.Defaulted
		if f.Defaulted < 0 || n < 0 {
			d.check(pgerr.New(pgerr.InternalError, "deparse: a call of function %d has %d defaulted arguments of %d", f.FuncID, f.Defaulted, len(f.Args)))
		}
		return f.Args[:n], make([]string, n)
	}
	p, err := d.Cat.Proc(d.ctx, f.FuncID)
	d.check(err)
	if p == nil {
		d.check(pgerr.New(pgerr.InternalError, "cache lookup failed for function %d", f.FuncID))
	}
	var params []string // the names of the input parameters
	for i, name := range p.ArgNames {
		if len(p.ArgModes) == 0 || p.ArgModes[i] == 'i' || p.ArgModes[i] == 'b' || p.ArgModes[i] == 'v' {
			params = append(params, name)
		}
	}
	for i, pos := range f.ArgNums {
		if pos < 0 || pos >= len(f.Args) || pos >= len(params) {
			d.check(pgerr.New(pgerr.InternalError, "deparse: argument %d of a call of function %d has no parameter", i+1, f.FuncID))
		}
		args = append(args, f.Args[pos])
		name := ""
		if i >= f.Positional {
			name = params[pos]
		}
		names = append(names, name)
	}
	return args, names
}

// lengthCoercion is the typmod of a length-coercion function, which exprIsLengthCoercion
// (nodeFuncs.c:557) takes a cast function of two or three arguments with an int4 constant second to be, else -1.
func lengthCoercion(f *analyze.FuncExpr) int32 {
	if len(f.Args) < 2 || len(f.Args) > 3 {
		return -1
	}
	if c, ok := f.Args[1].(*analyze.Const); ok && c.Type == pgoid.INT4OID && !c.IsNull {
		if v, ok := c.Val.(int64); ok {
			return int32(v)
		}
	}
	return -1
}

// The functions that get_func_sql_syntax prints in a form that func_expr_windowless does not accept.
var (
	atTimeZoneFuncs = []int32{pgoid.F_TIMEZONE_INTERVAL_TIMESTAMP, pgoid.F_TIMEZONE_INTERVAL_TIMESTAMPTZ,
		pgoid.F_TIMEZONE_INTERVAL_TIMETZ, pgoid.F_TIMEZONE_TEXT_TIMESTAMP, pgoid.F_TIMEZONE_TEXT_TIMESTAMPTZ,
		pgoid.F_TIMEZONE_TEXT_TIMETZ}
	atLocalFuncs  = []int32{pgoid.F_TIMEZONE_TIMESTAMP, pgoid.F_TIMEZONE_TIMESTAMPTZ, pgoid.F_TIMEZONE_TIMETZ}
	overlapsFuncs = []int32{
		pgoid.F_OVERLAPS_TIMESTAMPTZ_INTERVAL_TIMESTAMPTZ_INTERVAL, pgoid.F_OVERLAPS_TIMESTAMPTZ_INTERVAL_TIMESTAMPTZ_TIMESTAMPTZ,
		pgoid.F_OVERLAPS_TIMESTAMPTZ_TIMESTAMPTZ_TIMESTAMPTZ_INTERVAL, pgoid.F_OVERLAPS_TIMESTAMPTZ_TIMESTAMPTZ_TIMESTAMPTZ_TIMESTAMPTZ,
		pgoid.F_OVERLAPS_TIMESTAMP_INTERVAL_TIMESTAMP_INTERVAL, pgoid.F_OVERLAPS_TIMESTAMP_INTERVAL_TIMESTAMP_TIMESTAMP,
		pgoid.F_OVERLAPS_TIMESTAMP_TIMESTAMP_TIMESTAMP_INTERVAL, pgoid.F_OVERLAPS_TIMESTAMP_TIMESTAMP_TIMESTAMP_TIMESTAMP,
		pgoid.F_OVERLAPS_TIMETZ_TIMETZ_TIMETZ_TIMETZ, pgoid.F_OVERLAPS_TIME_INTERVAL_TIME_INTERVAL,
		pgoid.F_OVERLAPS_TIME_INTERVAL_TIME_TIME, pgoid.F_OVERLAPS_TIME_TIME_TIME_INTERVAL, pgoid.F_OVERLAPS_TIME_TIME_TIME_TIME}
	extractFuncs = []int32{pgoid.F_EXTRACT_TEXT_DATE, pgoid.F_EXTRACT_TEXT_TIME, pgoid.F_EXTRACT_TEXT_TIMETZ,
		pgoid.F_EXTRACT_TEXT_TIMESTAMP, pgoid.F_EXTRACT_TEXT_TIMESTAMPTZ, pgoid.F_EXTRACT_TEXT_INTERVAL}
	overlayFuncs = []int32{pgoid.F_OVERLAY_BIT_BIT_INT4, pgoid.F_OVERLAY_BIT_BIT_INT4_INT4, pgoid.F_OVERLAY_BYTEA_BYTEA_INT4,
		pgoid.F_OVERLAY_BYTEA_BYTEA_INT4_INT4, pgoid.F_OVERLAY_TEXT_TEXT_INT4, pgoid.F_OVERLAY_TEXT_TEXT_INT4_INT4}
	positionFuncs  = []int32{pgoid.F_POSITION_BIT_BIT, pgoid.F_POSITION_BYTEA_BYTEA, pgoid.F_POSITION_TEXT_TEXT}
	substringFuncs = []int32{pgoid.F_SUBSTRING_BIT_INT4, pgoid.F_SUBSTRING_BIT_INT4_INT4, pgoid.F_SUBSTRING_BYTEA_INT4,
		pgoid.F_SUBSTRING_BYTEA_INT4_INT4, pgoid.F_SUBSTRING_TEXT_INT4, pgoid.F_SUBSTRING_TEXT_INT4_INT4}
	btrimFuncs = []int32{pgoid.F_BTRIM_BYTEA_BYTEA, pgoid.F_BTRIM_TEXT, pgoid.F_BTRIM_TEXT_TEXT}
	ltrimFuncs = []int32{pgoid.F_LTRIM_BYTEA_BYTEA, pgoid.F_LTRIM_TEXT, pgoid.F_LTRIM_TEXT_TEXT}
	rtrimFuncs = []int32{pgoid.F_RTRIM_BYTEA_BYTEA, pgoid.F_RTRIM_TEXT, pgoid.F_RTRIM_TEXT_TEXT}
)

// textConst is the text of the constant that get_func_sql_syntax expects at args[i].
func (d *dp) textConst(args []analyze.Expr, i int) string {
	c, ok := args[i].(*analyze.Const)
	if !ok || c.Type != pgoid.TEXTOID || c.IsNull {
		d.check(pgerr.New(pgerr.InternalError, "deparse: argument %d of a function in SQL syntax is not a text constant", i+1))
	}
	s, _ := c.Val.(string)
	return s
}

// sqlSyntax is get_func_sql_syntax (ruleutils.c:11248): the call as the SQL standard writes it, false for a
// function that has no such form.
func (d *dp) sqlSyntax(f *analyze.FuncExpr) bool {
	id, a := int32(f.FuncID), f.Args
	switch {
	case slices.Contains(atTimeZoneFuncs, id):
		d.w("(")
		d.exprParen(a[1], f, false)
		d.w(" AT TIME ZONE ")
		d.exprParen(a[0], f, false)
		d.w(")")
	case slices.Contains(atLocalFuncs, id):
		d.w("(")
		d.exprParen(a[0], f, false)
		d.w(" AT LOCAL)")
	case slices.Contains(overlapsFuncs, id):
		d.w("((")
		d.expr(a[0], false)
		d.w(", ")
		d.expr(a[1], false)
		d.w(") OVERLAPS (")
		d.expr(a[2], false)
		d.w(", ")
		d.expr(a[3], false)
		d.w("))")
	case slices.Contains(extractFuncs, id):
		d.w("EXTRACT(" + analyze.QuoteIdentifier(d.textConst(a, 0)) + " FROM ")
		d.expr(a[1], false)
		d.w(")")
	case id == pgoid.F_IS_NORMALIZED:
		d.w("(")
		d.exprParen(a[0], f, false)
		d.w(" IS")
		if len(a) == 2 {
			d.w(" " + d.textConst(a, 1))
		}
		d.w(" NORMALIZED)")
	case id == pgoid.F_PG_COLLATION_FOR:
		d.w("COLLATION FOR (")
		d.expr(a[0], false)
		d.w(")")
	case id == pgoid.F_NORMALIZE:
		d.w("NORMALIZE(")
		d.expr(a[0], false)
		if len(a) == 2 {
			d.w(", " + d.textConst(a, 1))
		}
		d.w(")")
	case slices.Contains(overlayFuncs, id):
		d.w("OVERLAY(")
		d.expr(a[0], false)
		d.w(" PLACING ")
		d.expr(a[1], false)
		d.w(" FROM ")
		d.expr(a[2], false)
		if len(a) == 4 {
			d.w(" FOR ")
			d.expr(a[3], false)
		}
		d.w(")")
	case slices.Contains(positionFuncs, id):
		d.w("POSITION((")
		d.expr(a[1], false)
		d.w(") IN (")
		d.expr(a[0], false)
		d.w("))")
	case slices.Contains(substringFuncs, id):
		d.w("SUBSTRING(")
		d.expr(a[0], false)
		d.w(" FROM ")
		d.expr(a[1], false)
		if len(a) == 3 {
			d.w(" FOR ")
			d.expr(a[2], false)
		}
		d.w(")")
	case id == pgoid.F_SUBSTRING_TEXT_TEXT_TEXT:
		d.w("SUBSTRING(")
		d.expr(a[0], false)
		d.w(" SIMILAR ")
		d.expr(a[1], false)
		d.w(" ESCAPE ")
		d.expr(a[2], false)
		d.w(")")
	case slices.Contains(btrimFuncs, id), slices.Contains(ltrimFuncs, id), slices.Contains(rtrimFuncs, id):
		side := "BOTH"
		if slices.Contains(ltrimFuncs, id) {
			side = "LEADING"
		} else if slices.Contains(rtrimFuncs, id) {
			side = "TRAILING"
		}
		d.w("TRIM(" + side)
		if len(a) == 2 {
			d.w(" ")
			d.expr(a[1], false)
		}
		d.w(" FROM ")
		d.expr(a[0], false)
		d.w(")")
	case id == pgoid.F_SYSTEM_USER:
		d.w("SYSTEM_USER")
	case id == pgoid.F_XMLEXISTS:
		d.w("XMLEXISTS((")
		d.expr(a[0], false)
		d.w(") PASSING (")
		d.expr(a[1], false)
		d.w("))")
	default:
		return false
	}
	return true
}

// coercion is get_coercion_expr (ruleutils.c:11501): arg::type, a constant of that type without the
// decoration that it would get on its own.
func (d *dp) coercion(arg analyze.Expr, typ uint32, typmod int32, parent analyze.Expr) {
	if c, ok := arg.(*analyze.Const); ok && c.Type == typ && c.TypMod == -1 {
		d.constant(c, -1)
	} else {
		if d.noParen() {
			d.w("(")
		}
		d.exprParen(arg, parent, false)
		if d.noParen() {
			d.w(")")
		}
	}
	d.w("::" + d.typeName(typ, typmod))
}

// quoteLiteral is simple_quote_literal (ruleutils.c:11923).
func (d *dp) quoteLiteral(s string) string {
	var b strings.Builder
	b.WriteByte('\'')
	for i := 0; i < len(s); i++ {
		if s[i] == '\'' || s[i] == '\\' && d.Escape {
			b.WriteByte(s[i])
		}
		b.WriteByte(s[i])
	}
	b.WriteByte('\'')
	return b.String()
}

// constant is get_const_expr (ruleutils.c:11565): showType -1 never adds "::type", 0 adds it unless the
// parser would type the literal as it is.
func (d *dp) constant(c *analyze.Const, showType int) {
	if c.IsNull {
		d.w("NULL")
		if showType >= 0 {
			d.w("::" + d.typeName(c.Type, c.TypMod))
			d.constCollation(c)
		}
		return
	}
	t, ok, err := pgtypes.Resolve(c.Type, d.Env)
	d.check(err)
	if !ok {
		d.check(pgerr.New(pgerr.InternalError, "deparse: a constant of type %d has no output function", c.Type))
	}
	val, err := t.Out(c.Val, d.Env)
	d.check(err)
	if d.RegName != nil && pgtypes.IsReg(c.Type) {
		if oid, ok := c.Val.(int64); ok {
			name, found, err := d.RegName(d.ctx, c.Type, uint32(oid))
			d.check(err)
			if found {
				val = name
			}
		}
	}
	needLabel := false
	switch c.Type {
	case pgoid.INT4OID:
		// A negative number is a literal with a cast: '-1'::integer, not an operator and a constant.
		if strings.HasPrefix(val, "-") {
			d.w("'" + val + "'")
			needLabel = true
		} else {
			d.w(val)
		}
	case pgoid.NUMERICOID:
		if val != "" && val[0] >= '0' && val[0] <= '9' && strings.ContainsAny(val, "eE.") {
			d.w(val)
		} else {
			d.w("'" + val + "'")
			needLabel = true
		}
	case pgoid.BOOLOID:
		if val == "t" {
			d.w("true")
		} else {
			d.w("false")
		}
	default:
		d.w(d.quoteLiteral(val))
	}
	if showType < 0 {
		return
	}
	switch c.Type {
	case pgoid.BOOLOID, pgoid.UNKNOWNOID:
		needLabel = false
	case pgoid.INT4OID:
	case pgoid.NUMERICOID:
		needLabel = needLabel || c.TypMod >= 0
	default:
		needLabel = true
	}
	if needLabel || showType > 0 {
		d.w("::" + d.typeName(c.Type, c.TypMod))
	}
	d.constCollation(c)
}

// constCollation is get_const_collation: COLLATE if the collation of the constant is not that of its type.
func (d *dp) constCollation(c *analyze.Const) {
	if c.Coll == 0 {
		return
	}
	t, err := d.Cat.Type(d.ctx, c.Type)
	d.check(err)
	if t != nil && t.Collation != c.Coll {
		d.w(" COLLATE " + d.collationName(c.Coll))
	}
}

// looksLikeFunction is looks_like_function (ruleutils.c:10754): whether the expression prints as a call of a
// function, or as one of the things that the grammar treats like one.
func looksLikeFunction(e analyze.Expr) bool {
	switch n := e.(type) {
	case *analyze.FuncExpr:
		if n.Format == analyze.CoerceExplicitCall {
			return true
		}
		if n.Format != analyze.CoerceSQLSyntax {
			return false
		}
		id := int32(n.FuncID)
		return !slices.Contains(atTimeZoneFuncs, id) && !slices.Contains(atLocalFuncs, id) &&
			!slices.Contains(overlapsFuncs, id) && id != pgoid.F_IS_NORMALIZED
	case *analyze.NullIfExpr, *analyze.CoalesceExpr, *analyze.MinMaxExpr, *analyze.SQLValueFunction:
		return true
	}
	return false
}

// storedExprs reads the text of a pg_node_tree column: a list of expressions, or one.
func storedExprs(text string) ([]analyze.Expr, error) {
	if strings.HasPrefix(text, "(") {
		return analyze.UnmarshalExprs(text)
	}
	n, err := analyze.UnmarshalNode(text)
	if err != nil {
		return nil, err
	}
	e, ok := n.(analyze.Expr)
	if !ok {
		return nil, pgerr.New(pgerr.InternalError, "deparse: unsupported node %T", n)
	}
	return []analyze.Expr{e}, nil
}

// withRelation prepares the printing of expressions whose Vars are columns of the relation relid.
func (d *dp) withRelation(relid uint32) {
	attrs, err := d.Cat.Attributes(d.ctx, relid)
	d.check(err)
	d.attrs = attrs
}

// exprString is deparse_expression_pretty with showimplicit false, for a relation that withRelation set.
func (d *dp) exprString(e analyze.Expr) string {
	return d.sub(func() { d.expr(e, false) })
}

// IndexColumnsDef is pg_get_indexdef_columns(indexrelid, true) (ruleutils.c:1237) as a list: for each key
// column of the index ix, the quoted name of its column, or its expression as the pretty printer writes it,
// bare if it looks like a function call and in parentheses otherwise (ruleutils.c:1438-1455). A column
// that INCLUDE adds is no key and has no entry. The constants are written with the settings of env and the names
// qualified by path, as the session sees them; nil for either is the default of Deparser.
func IndexColumnsDef(ctx context.Context, cat *catalog.Snapshot, ix *catalog.Index, env *pgtypes.Env, path *catalog.SearchPath) ([]string, error) {
	p := &Deparser{Cat: cat, Env: env, Path: path}
	var out []string
	_, err := p.run(ctx, PrettyFlags(true), func(d *dp) {
		d.withRelation(ix.RelID)
		var exprs []analyze.Expr
		if ix.Exprs != "" {
			var err error
			exprs, err = analyze.UnmarshalExprs(ix.Exprs)
			d.check(err)
		}
		next := 0
		for i := 0; i < int(ix.NKeyAtts); i++ {
			if num := ix.Key[i]; num != 0 {
				out = append(out, d.columnName(ix.RelID, num))
				continue
			}
			if next >= len(exprs) {
				d.check(pgerr.New(pgerr.InternalError, "index %d has no expression for its column %d", ix.IndexRelID, i+1))
			}
			e := exprs[next]
			next++
			s := d.exprString(e)
			if !looksLikeFunction(e) {
				s = "(" + s + ")"
			}
			out = append(out, s)
		}
	})
	return out, err
}

// DeparseExpr is the expression e over the columns attrs, as pg_get_expr prints it with the flags.
func (p *Deparser) DeparseExpr(ctx context.Context, e analyze.Expr, attrs []*catalog.Attribute, flags int) (string, error) {
	return p.run(ctx, flags, func(d *dp) {
		d.attrs = attrs
		d.buf = []byte(d.exprString(e))
	})
}

// GetExpr is pg_get_expr_worker (ruleutils.c:2726): the stored expression text of a catalog column, as SQL. found
// is false for a relation that does not exist.
func (p *Deparser) GetExpr(ctx context.Context, text string, relid uint32, flags int) (s string, found bool, err error) {
	trimmed := strings.TrimLeft(text, "( ")
	if strings.HasPrefix(trimmed, "{QUERY") {
		return "", false, pgerr.New(pgerr.InvalidParameterValue, "input is a query, not an expression")
	}
	if strings.HasPrefix(trimmed, "{PARTITIONBOUNDSPEC") {
		return p.partitionBound(ctx, text, relid, flags)
	}
	exprs, err := storedExprs(text)
	if err != nil {
		return "", false, err
	}
	vars, other := false, false
	for _, e := range exprs {
		analyze.Walk(e, func(x analyze.Expr) bool {
			if v, ok := x.(*analyze.Var); ok {
				vars = true
				other = other || v.RT != 1
			}
			return true
		})
	}
	switch {
	case relid != 0 && other:
		return "", false, pgerr.New(pgerr.InvalidParameterValue, "expression contains variables of more than one relation")
	case relid == 0 && vars:
		return "", false, pgerr.New(pgerr.InvalidParameterValue, "expression contains variables")
	}
	if relid != 0 {
		c, err := p.Cat.Class(ctx, relid)
		if err != nil || c == nil {
			return "", false, err
		}
	}
	s, err = p.run(ctx, flags, func(d *dp) {
		if relid != 0 {
			d.withRelation(relid)
		}
		d.buf = []byte(d.sub(func() { d.exprList(exprs, false) }))
	})
	return s, err == nil, err
}

// partitionBound is get_rule_expr (ruleutils.c:10477) for the PartitionBoundSpec in text, the relpartbound of a
// partition: DEFAULT, or FOR VALUES IN (...) with the values as constants that carry no type.
func (p *Deparser) partitionBound(ctx context.Context, text string, relid uint32, flags int) (s string, found bool, err error) {
	n, err := analyze.UnmarshalNode(text)
	if err != nil {
		return "", false, err
	}
	spec, ok := n.(*analyze.PartitionBoundSpec)
	if !ok {
		return "", false, pgerr.New(pgerr.InternalError, "deparse: unsupported node %T", n)
	}
	if relid != 0 {
		if c, err := p.Cat.Class(ctx, relid); err != nil || c == nil {
			return "", false, err
		}
	}
	s, err = p.run(ctx, flags, func(d *dp) {
		if spec.IsDefault {
			d.w("DEFAULT")
			return
		}
		if spec.Strategy == 'r' {
			d.w("FOR VALUES FROM ")
			d.rangeBound(spec.LowerDatums)
			d.w(" TO ")
			d.rangeBound(spec.UpperDatums)
			return
		}
		d.w("FOR VALUES IN (")
		for i, v := range spec.ListDatums {
			if i > 0 {
				d.w(", ")
			}
			d.constant(v.(*analyze.Const), -1)
		}
		d.w(")")
	})
	return s, err == nil, err
}

// PartitionConstraintDef is pg_get_partition_constraintdef (ruleutils.c:2112): the partition constraint of the
// partition relid as RelationGetPartitionQual gives it, deparsed with the indentation alone. found is false for a
// relation that is no partition, and for a partition that takes every row.
func (p *Deparser) PartitionConstraintDef(ctx context.Context, relid uint32) (s string, found bool, err error) {
	cl, err := p.Cat.Class(ctx, relid)
	if err != nil || cl == nil || !cl.IsPartition {
		return "", false, err
	}
	qual, err := analyze.PartitionQual(ctx, p.Cat, cl)
	if err != nil || qual == nil {
		return "", false, err
	}
	s, err = p.run(ctx, PrettyIndent, func(d *dp) {
		d.withRelation(cl.TreeRoot())
		d.buf = []byte(d.exprString(qual))
	})
	return s, err == nil, err
}

// PartKeyDef is pg_get_partkeydef_worker (ruleutils.c:1953) for a LIST or RANGE key of plain columns, which the default
// collation and operator class leave without suffixes. found is false for a relation that is not partitioned.
func (p *Deparser) PartKeyDef(ctx context.Context, relid uint32) (s string, found bool, err error) {
	pt, err := p.Cat.PartitionedTable(ctx, relid)
	if err != nil || pt == nil {
		return "", false, err
	}
	attrs, err := p.Cat.Attributes(ctx, relid)
	if err != nil {
		return "", false, err
	}
	var cols []string
	for _, num := range pt.Attrs {
		i := slices.IndexFunc(attrs, func(a *catalog.Attribute) bool { return a.Num == num })
		if i < 0 {
			return "", false, pgerr.New(pgerr.InternalError, "cache lookup failed for attribute %d of relation %d", num, relid)
		}
		cols = append(cols, analyze.QuoteIdentifier(attrs[i].Name))
	}
	strat := "LIST"
	if pt.Strat == 'r' {
		strat = "RANGE"
	}
	return strat + " (" + strings.Join(cols, ", ") + ")", true, nil
}

// ConstraintDef is pg_get_constraintdef_worker (ruleutils.c:2209) for the constraint oid, without the ALTER TABLE
// of the full command. found is false for a constraint that does not exist.
func (p *Deparser) ConstraintDef(ctx context.Context, oid uint32, flags int) (s string, found bool, err error) {
	con, err := p.Cat.Constraint(ctx, oid)
	if err != nil || con == nil {
		return "", false, err
	}
	s, err = p.run(ctx, flags, func(d *dp) { d.constraintDef(con) })
	return s, err == nil, err
}

func (d *dp) constraintDef(con *catalog.Constraint) {
	switch con.Type {
	case 'f':
		d.w("FOREIGN KEY (" + d.columnList(con.RelID, con.Key, con.Period) + ") REFERENCES " + d.relationName(con.FRelID) +
			"(" + d.columnList(con.FRelID, con.FKey, con.Period) + ")")
		switch con.MatchType {
		case 'f':
			d.w(" MATCH FULL")
		case 'p':
			d.w(" MATCH PARTIAL")
		case 's':
		default:
			d.check(pgerr.New(pgerr.InternalError, "unrecognized confmatchtype: %d", con.MatchType))
		}
		action := func(t byte) string {
			switch t {
			case 'a':
				return ""
			case 'r':
				return "RESTRICT"
			case 'c':
				return "CASCADE"
			case 'n':
				return "SET NULL"
			case 'd':
				return "SET DEFAULT"
			}
			d.check(pgerr.New(pgerr.InternalError, "unrecognized foreign key action: %d", t))
			return ""
		}
		if a := action(con.UpdType); a != "" {
			d.w(" ON UPDATE " + a)
		}
		if a := action(con.DelType); a != "" {
			d.w(" ON DELETE " + a)
		}
		if len(con.DelSetCols) > 0 {
			d.w(" (" + d.columnList(con.RelID, con.DelSetCols, false) + ")")
		}
	case 'p', 'u':
		if con.Type == 'p' {
			d.w("PRIMARY KEY ")
		} else {
			d.w("UNIQUE ")
		}
		ix, err := d.Cat.Index(d.ctx, con.IndID)
		d.check(err)
		if ix == nil {
			d.check(pgerr.New(pgerr.InternalError, "cache lookup failed for index %d", con.IndID))
		}
		if con.Type == 'u' && ix.NullsNotDistinct {
			d.w("NULLS NOT DISTINCT ")
		}
		d.w("(" + d.columnList(con.RelID, con.Key, false))
		if con.Period {
			d.w(" WITHOUT OVERLAPS")
		}
		d.w(")")
		if keyatts := len(con.Key); int(ix.NAtts) > keyatts {
			d.w(" INCLUDE (" + d.columnList(con.RelID, ix.Key[keyatts:ix.NAtts], false) + ")")
		}
	case 'c':
		if con.RelID != 0 {
			d.withRelation(con.RelID)
		}
		exprs, err := storedExprs(con.Bin)
		d.check(err)
		d.w("CHECK (" + d.exprString(exprs[0]) + ")")
		if con.NoInherit {
			d.w(" NO INHERIT")
		}
	case 'n':
		if con.RelID != 0 && len(con.Key) > 0 {
			d.w("NOT NULL " + d.columnName(con.RelID, con.Key[0]))
			if con.NoInherit {
				d.w(" NO INHERIT")
			}
		} else if con.TypID != 0 {
			d.w("NOT NULL")
		}
	case 't':
		d.w("TRIGGER")
	default:
		d.check(pgerr.New(pgerr.InternalError, "deparse: constraints of type \"%c\" are not supported", con.Type))
	}
	if con.Deferrable {
		d.w(" DEFERRABLE")
	}
	if con.Deferred {
		d.w(" INITIALLY DEFERRED")
	}
	if !con.Enforced {
		d.w(" NOT ENFORCED")
	} else if !con.Validated {
		d.w(" NOT VALID")
	}
}

// amNames are the names of the access methods of the OIDs of indexAMs.
var amNames = map[uint32]string{btreeAM: "btree", hashAM: "hash", gistAM: "gist", ginAM: "gin", spgistAM: "spgist", brinAM: "brin"}

// reloptions is get_reloptions (ruleutils.c:13720): the options "name=value", the value bare if it needs no quotes.
func (d *dp) reloptions(opts []string) string {
	parts := make([]string, len(opts))
	for i, o := range opts {
		name, value, _ := strings.Cut(o, "=")
		if analyze.QuoteIdentifier(value) == value {
			parts[i] = analyze.QuoteIdentifier(name) + "=" + value
		} else {
			parts[i] = analyze.QuoteIdentifier(name) + "=" + d.quoteLiteral(value)
		}
	}
	return strings.Join(parts, ", ")
}

// IndexDef is pg_get_indexdef_worker (ruleutils.c:1272): the CREATE INDEX command of the index oid, or with colno > 0
// only its column number colno. found is false for an index that does not exist.
func (p *Deparser) IndexDef(ctx context.Context, oid uint32, colno int, flags int) (s string, found bool, err error) {
	ix, err := p.Cat.Index(ctx, oid)
	if err != nil || ix == nil {
		return "", false, err
	}
	s, err = p.run(ctx, flags, func(d *dp) { d.indexDef(ix, colno) })
	return s, err == nil, err
}

func (d *dp) indexDef(ix *catalog.Index, colno int) {
	idx := d.class(ix.IndexRelID)
	d.withRelation(ix.RelID)
	am, ok := amNames[idx.AM]
	if !ok {
		d.check(pgerr.New(pgerr.InternalError, "cache lookup failed for access method %d", idx.AM))
	}
	attrsOnly := colno != 0
	if !attrsOnly {
		unique := ""
		if ix.Unique {
			unique = "UNIQUE "
		}
		tbl := d.qualifiedRelationName(ix.RelID)
		if d.flags&PrettySchema != 0 {
			tbl = d.relationName(ix.RelID)
		}
		only := ""
		if idx.Kind == 'I' {
			only = "ONLY " // a partitioned index that has no parent index
		}
		d.w("CREATE " + unique + "INDEX " + analyze.QuoteIdentifier(idx.Name) + " ON " + only + tbl + " USING " + analyze.QuoteIdentifier(am) + " (")
	}
	var exprs []analyze.Expr
	if ix.Exprs != "" {
		var err error
		exprs, err = analyze.UnmarshalExprs(ix.Exprs)
		d.check(err)
	}
	ana := &analyze.Analyzer{Cat: d.Cat, Path: d.path()}
	next := 0
	sep := ""
	for keyno := 0; keyno < int(ix.NAtts); keyno++ {
		num := ix.Key[keyno]
		if colno == 0 && keyno == int(ix.NKeyAtts) {
			d.w(") INCLUDE (")
			sep = ""
		}
		if colno == 0 {
			d.w(sep)
		}
		sep = ", "
		var colType, colColl uint32
		if num != 0 {
			if colno == 0 || colno == keyno+1 {
				d.w(d.columnName(ix.RelID, num))
			}
			j := slices.IndexFunc(d.attrs, func(a *catalog.Attribute) bool { return a.Num == num })
			if j < 0 {
				d.check(pgerr.New(pgerr.InternalError, "cache lookup failed for attribute %d of relation %d", num, ix.RelID))
			}
			colType, colColl = d.attrs[j].TypeID, d.attrs[j].Collation
		} else {
			if next >= len(exprs) {
				d.check(pgerr.New(pgerr.InternalError, "too few entries in indexprs list"))
			}
			e := exprs[next]
			next++
			str := d.exprString(e)
			if colno == 0 || colno == keyno+1 {
				if looksLikeFunction(e) {
					d.w(str)
				} else {
					d.w("(" + str + ")")
				}
			}
			colType, colColl = analyze.ExprType(e), analyze.ExprCollation(e)
		}
		if attrsOnly || keyno >= int(ix.NKeyAtts) || colno != 0 && colno != keyno+1 {
			continue
		}
		opt := ix.Option[keyno]
		if coll := ix.Collation[keyno]; coll != 0 && coll != colColl {
			d.w(" COLLATE " + d.collationName(coll))
		}
		d.opclassName(ana, ix.Class[keyno], colType)
		if indexAMs[idx.AM].order {
			if opt&indoptDesc != 0 {
				d.w(" DESC")
				if opt&indoptNullsFirst == 0 {
					d.w(" NULLS LAST")
				}
			} else if opt&indoptNullsFirst != 0 {
				d.w(" NULLS FIRST")
			}
		}
	}
	if attrsOnly {
		return
	}
	d.w(")")
	if ix.NullsNotDistinct {
		d.w(" NULLS NOT DISTINCT")
	}
	if len(idx.Options) > 0 {
		d.w(" WITH (" + d.reloptions(idx.Options) + ")")
	}
	if ix.Pred != "" {
		pred, err := storedExprs(ix.Pred)
		d.check(err)
		d.w(" WHERE " + d.exprString(pred[0]))
	}
}

// opclassName is get_opclass_name (ruleutils.c:12993): the operator class, unless it is the default for typ.
func (d *dp) opclassName(ana *analyze.Analyzer, oid, typ uint32) {
	oc, err := d.Cat.Opclass(d.ctx, oid)
	d.check(err)
	if oc == nil {
		d.check(pgerr.New(pgerr.InternalError, "cache lookup failed for opclass %d", oid))
	}
	def, err := ana.DefaultOpClass(d.ctx, typ, oc.Method)
	d.check(err)
	if def != nil && def.OID == oid {
		return
	}
	if d.path().Pos(oc.Namespace) >= 0 {
		d.w(" " + analyze.QuoteIdentifier(oc.Name))
	} else {
		d.w(" " + analyze.QuoteIdentifier(d.namespaceName(oc.Namespace)) + "." + analyze.QuoteIdentifier(oc.Name))
	}
}

// TriggerDef is pg_get_triggerdef_worker (ruleutils.c:902): the CREATE TRIGGER statement of the pg_trigger
// row oid. found is false when there is no such row.
func (p *Deparser) TriggerDef(ctx context.Context, oid uint32, flags int) (s string, found bool, err error) {
	tr, err := p.Cat.TriggerByOID(ctx, oid)
	if err != nil || tr == nil {
		return "", false, err
	}
	s, err = p.run(ctx, flags, func(d *dp) { d.triggerDef(tr) })
	return s, err == nil, err
}

func (d *dp) triggerDef(tr *catalog.Trigger) {
	if tr.Constraint != 0 {
		d.w("CREATE CONSTRAINT TRIGGER ")
	} else {
		d.w("CREATE TRIGGER ")
	}
	d.w(analyze.QuoteIdentifier(tr.Name))
	d.w(" ")

	switch {
	case tr.Type&catalog.TriggerTypeBefore != 0:
		d.w("BEFORE ")
	case tr.Type&catalog.TriggerTypeInstead != 0:
		d.w("INSTEAD OF ")
	default:
		d.w("AFTER ")
	}

	// Events in PostgreSQL's canonical order: INSERT, DELETE, UPDATE [OF cols], TRUNCATE (ruleutils.c:985).
	firstEvent := true
	addEvent := func(ev string) {
		if !firstEvent {
			d.w(" OR ")
		}
		firstEvent = false
		d.w(ev)
	}
	if tr.Type&catalog.TriggerTypeInsert != 0 {
		addEvent("INSERT")
	}
	if tr.Type&catalog.TriggerTypeDelete != 0 {
		addEvent("DELETE")
	}
	if tr.Type&catalog.TriggerTypeUpdate != 0 {
		addEvent("UPDATE")
		if len(tr.Attr) > 0 {
			d.w(" OF " + d.columnList(tr.RelID, tr.Attr, false))
		}
	}
	if tr.Type&catalog.TriggerTypeTruncate != 0 {
		addEvent("TRUNCATE")
	}

	tbl := d.qualifiedRelationName(tr.RelID)
	if d.flags&PrettySchema != 0 {
		tbl = d.relationName(tr.RelID)
	}
	d.w(" ON " + tbl + " ")

	if tr.Type&catalog.TriggerTypeRow != 0 {
		d.w("FOR EACH ROW ")
	} else {
		d.w("FOR EACH STATEMENT ")
	}

	if tr.Qual != "" {
		exprs, err := storedExprs(tr.Qual)
		d.check(err)
		d.withRelation(tr.RelID)
		d.rtNames = []string{"old", "new"}
		// The condition is printed at the indentation of a rule's qualification (ruleutils.c:1118).
		d.w("WHEN (")
		d.indent = prettyIndentStd
		d.expr(exprs[0], false)
		d.indent = 0
		d.w(") ")
		d.rtNames = nil
	}

	d.w("EXECUTE FUNCTION " + d.functionName(tr.Foid) + "(")
	if tr.NArgs > 0 {
		pos := 0
		for i := 0; i < int(tr.NArgs); i++ {
			if i > 0 {
				d.w(", ")
			}
			end := bytes.IndexByte(tr.Args[pos:], 0)
			var arg string
			if end < 0 {
				arg = string(tr.Args[pos:])
				pos = len(tr.Args)
			} else {
				arg = string(tr.Args[pos : pos+end])
				pos += end + 1
			}
			d.w(d.quoteLiteral(arg))
		}
	}
	d.w(")")
}
