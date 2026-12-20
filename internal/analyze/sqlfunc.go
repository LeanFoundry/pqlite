package analyze

import (
	"context"
	"fmt"

	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/parser"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// SQLFuncParamHook returns a ColumnRefHook that resolves named SQL function parameters
// (both unqualified "argname" and function-qualified "funcname.argname") to 1-based Param nodes.
// When col != nil, the FROM-table column wins silently, matching PostgreSQL's sql_fn_post_column_ref.
func SQLFuncParamHook(ctx context.Context, cat *catalog.Snapshot, funcName string, argNames []string, argTypes []uint32) func([]string, int, Expr) (Expr, error) {
	if len(argNames) == 0 {
		return nil
	}
	return func(names []string, loc int, col Expr) (Expr, error) {
		if col != nil {
			return col, nil
		}
		var pname string
		switch len(names) {
		case 1:
			pname = names[0]
		case 2:
			if names[0] != funcName {
				return nil, nil
			}
			pname = names[1]
		default:
			return nil, nil
		}
		if pname == "" {
			return nil, nil
		}
		for i, n := range argNames {
			if n == pname && i < len(argTypes) {
				typ := argTypes[i]
				var coll uint32
				if t, err := cat.Type(ctx, typ); err != nil {
					return nil, err
				} else if t != nil {
					coll = t.Collation
				}
				return &Param{Kind: paramExtern, ID: i + 1, Type: typ, TypMod: -1, Coll: coll, Loc: loc}, nil
			}
		}
		return nil, nil
	}
}

// AnalyzeSQLFuncStmt analyzes a single statement inside a LANGUAGE sql function body.
// When checkReturn is true and retType != VOIDOID, it checks and coerces the single
// non-junk output column to retType (matching PostgreSQL's check_sql_fn_retval for scalar returns).
func (a *Analyzer) AnalyzeSQLFuncStmt(ctx context.Context, src string, st nodes.Node, retType uint32, checkReturn bool) (*Query, error) {
	p := &pstate{Analyzer: a, ctx: ctx, src: src, sc: &Scope{}, nextResNo: 1, resolveUnknowns: true}
	q, err := p.transformStmt(st, true)
	if err != nil {
		return nil, err
	}
	if !checkReturn || retType == pgoid.VOIDOID {
		return q, nil
	}
	return q, p.checkSQLFuncRetval(q, retType)
}

// checkSQLFuncRetval validates that q returns a single scalar column compatible with retType
// and coerces it with assignment coercion if needed (matching PostgreSQL's check_sql_fn_retval).
func (p *pstate) checkSQLFuncRetval(q *Query, retType uint32) error {
	retName, err := p.typeName(retType)
	if err != nil {
		return err
	}
	var tl []*TargetEntry
	switch {
	case q.CommandType == CmdSelect:
		tl = q.TargetList
	case len(q.ReturningList) > 0:
		tl = q.ReturningList
	default:
		e := pgerr.New(pgerr.InvalidFunctionDefinition, "return type mismatch in function declared to return %s", retName)
		e.Detail = "Function's final statement must be SELECT or INSERT/UPDATE/DELETE/MERGE RETURNING."
		return e
	}
	var res *TargetEntry
	var cols []*TargetEntry
	for _, te := range tl {
		if !te.ResJunk {
			res = te
			cols = append(cols, te)
		}
	}
	if complex, err := p.isComplex(retType); err != nil {
		return err
	} else if complex {
		return p.checkSQLFuncComposite(cols, retType, retName)
	}
	if count := len(cols); count != 1 {
		e := pgerr.New(pgerr.InvalidFunctionDefinition, "return type mismatch in function declared to return %s", retName)
		e.Detail = "Final statement must return exactly one column."
		return e
	}
	inType := ExprType(res.Expr)
	if inType == retType {
		return nil
	}
	coerced, err := p.coerceToTargetType(res.Expr, inType, retType, -1, coerceAssignment, CoerceImplicitCast, ExprLocation(res.Expr))
	if err != nil {
		return err
	}
	if coerced != nil {
		res.Expr = coerced
		return nil
	}
	actualName, err := p.typeName(inType)
	if err != nil {
		return err
	}
	e := pgerr.New(pgerr.InvalidFunctionDefinition, "return type mismatch in function declared to return %s", retName)
	e.Detail = fmt.Sprintf("Actual return type is %s.", actualName)
	return e
}

// checkSQLFuncComposite is check_sql_fn_retval for a function that returns a composite type: the columns of the final
// statement are those of the type, each coerced to the type of its field if it is not of it.
func (p *pstate) checkSQLFuncComposite(cols []*TargetEntry, retType uint32, retName string) error {
	fields, err := p.Cat.CompositeFields(p.ctx, retType)
	if err != nil {
		return err
	}
	mismatch := func(detail string) error {
		e := pgerr.New(pgerr.InvalidFunctionDefinition, "return type mismatch in function declared to return %s", retName)
		e.Detail = detail
		return e
	}
	for i, te := range cols {
		if i >= len(fields) {
			return mismatch("Final statement returns too many columns.")
		}
		f := fields[i]
		inType := ExprType(te.Expr)
		if inType == f.OID && (f.TypMod < 0 || f.TypMod == ExprTypMod(te.Expr)) {
			continue
		}
		coerced, err := p.coerceToTargetType(te.Expr, inType, f.OID, f.TypMod, coerceAssignment, CoerceImplicitCast, ExprLocation(te.Expr))
		if err != nil {
			return err
		}
		if coerced == nil {
			from, err := p.typeName(inType)
			if err != nil {
				return err
			}
			to, err := p.typeName(f.OID)
			if err != nil {
				return err
			}
			return mismatch(fmt.Sprintf("Final statement returns %s instead of %s at column %d.", from, to, i+1))
		}
		te.Expr = coerced
	}
	if len(cols) < len(fields) {
		return mismatch("Final statement returns too few columns.")
	}
	return nil
}

// inlineFunction is inline_function (clauses.c:4554) for simple scalar LANGUAGE sql functions.
// It parses and analyzes single-SELECT user SQL functions, returning the inlined and folded
// expression when safe to inline, nil when the function must be called at runtime, or an error
// with SQL function inlining CONTEXT when parsing, analysis, or folding fails.
func (f *folder) inlineFunction(funcID, resultType, coll uint32, args []Expr) (Expr, error) {
	// Keep bootstrap system SQL functions (oid < 16384) on pgfunc, unless the result is only inspected.
	if funcID < 16384 && !f.inspect {
		return nil, nil
	}
	proc, err := f.proc(funcID)
	if err != nil {
		return nil, err
	}
	if proc.Lang != pgoid.SQLlanguageId || proc.RetSet || proc.SecDef || len(proc.Config) > 0 ||
		proc.RetType == pgoid.VOIDOID || proc.RetType == pgoid.RECORDOID {
		return nil, nil
	}
	if f.activeFuncs[funcID] {
		return nil, nil
	}
	if isComp, err := f.isComplex(proc.RetType); err != nil || isComp {
		return nil, err
	}
	// If STRICT, evaluateFunction already folded any constant NULL argument to NULL.
	// Only inline STRICT functions when all arguments are non-null Consts so runtime
	// NULL arguments are never passed into a body that might not be strict in every param.
	if proc.Strict && !f.inspect {
		for _, a := range args {
			c, ok := a.(*Const)
			if !ok || c.IsNull {
				return nil, nil
			}
		}
	}

	stmts, err := parser.Parse(proc.Src)
	if err != nil {
		return nil, attachInlineContext(parserToPgErr(err), proc.Name, proc.Src)
	}
	if len(stmts) != 1 {
		return nil, nil
	}
	sel, ok := stmts[0].Node.(*nodes.SelectStmt)
	if !ok || sel.IntoClause != nil {
		return nil, nil
	}

	subA := *f.Analyzer
	subA.ParamTypes = proc.ArgTypes
	subA.VarParams = false
	subA.ColumnRefHook = SQLFuncParamHook(f.ctx, f.Cat, proc.Name, proc.ArgNames, proc.ArgTypes)
	q, err := subA.AnalyzeSQLFuncStmt(f.ctx, proc.Src, sel, proc.RetType, true)
	if err != nil {
		return nil, attachInlineContext(err, proc.Name, proc.Src)
	}

	// Only inline a plain FROM-less single-expression SELECT with no clauses that could
	// alter row count or introduce aggregates/subqueries/window functions/SRFs.
	if len(q.RTable) > 0 || len(q.CTEList) > 0 || q.HasAggs || q.HasWindowFuncs ||
		q.HasSubLinks || q.HasTargetSRFs || q.HasModifyingCTE ||
		q.SetOperations != nil || len(q.WindowClause) > 0 || len(q.RowMarks) > 0 ||
		q.HasDistinctOn || len(q.TargetList) != 1 ||
		len(q.GroupClause) > 0 || len(q.GroupingSets) > 0 || q.HavingQual != nil ||
		len(q.DistinctClause) > 0 || len(q.SortClause) > 0 ||
		q.LimitCount != nil || q.LimitOffset != nil ||
		(q.JoinTree != nil && q.JoinTree.Quals != nil) {
		return nil, nil
	}
	var expr Expr
	for _, te := range q.TargetList {
		if !te.ResJunk {
			expr = te.Expr
			break
		}
	}
	if expr == nil {
		return nil, nil
	}

	// Respect volatility: do not inline if the body is more volatile than declared.
	bodyVol := bodyVolatility(expr)
	if (proc.Volatile == 'i' && bodyVol != 'i') || (proc.Volatile == 's' && bodyVol == 'v') {
		return nil, nil
	}

	// Check parameter reference counts against argument volatility and complexity.
	counts := countParams(expr, len(args))
	for i, arg := range args {
		if counts[i] == 0 {
			if Volatility(arg) == 'v' {
				return nil, nil
			}
		} else if counts[i] > 1 {
			if Volatility(arg) == 'v' || !isSimpleInlineArg(arg) {
				return nil, nil
			}
		}
	}

	active := make(map[uint32]bool, len(f.activeFuncs)+1)
	for k, v := range f.activeFuncs {
		active[k] = v
	}
	active[funcID] = true

	subF := &folder{
		pstate:      f.pstate,
		activeFuncs: active,
		paramSubs:   args,
		inspect:     f.inspect,
	}
	folded, err := subF.fold(expr)
	if err != nil {
		return nil, attachInlineContext(err, proc.Name, "")
	}
	if ExprType(folded) != resultType {
		folded = applyRelabelType(folded, resultType, -1, coll, CoerceImplicitCast, -1)
	}
	return folded, nil
}

// parserToPgErr converts a *parser.Error into a *pgerr.Error so inline error
// context can populate InternalPosition and InternalQuery.
func parserToPgErr(err error) error {
	if pe, ok := err.(*parser.Error); ok {
		return &pgerr.Error{Severity: "ERROR", Code: pe.Code, Message: pe.Message, Position: pe.Pos}
	}
	return err
}

// attachInlineContext adds PostgreSQL's sql_inline_error_callback fields to a *pgerr.Error.
// When src is non-empty (parse/analysis error), Position is moved to InternalPosition and
// InternalQuery is set to src so psql renders LINE 1 / QUERY.
func attachInlineContext(err error, funcName, src string) error {
	pe, ok := err.(*pgerr.Error)
	if !ok {
		return err
	}
	if src != "" && pe.InternalQuery == "" {
		if pe.Position > 0 {
			pe.InternalPosition = pe.Position
			pe.Position = 0
		}
		pe.InternalQuery = src
	}
	ctx := `SQL function "` + funcName + `" during inlining`
	if pe.Where != "" {
		pe.Where += "\n" + ctx
	} else {
		pe.Where = ctx
	}
	return pe
}

// bodyVolatility returns the worst volatility in expr, ignoring Param nodes (which will be
// replaced by the caller's actual arguments during inlining).
func bodyVolatility(e Expr) byte {
	worst := byte('i')
	rank := func(v byte) int {
		switch v {
		case 'v':
			return 2
		case 's':
			return 1
		}
		return 0
	}
	Walk(e, func(n Expr) bool {
		var v byte
		switch n := n.(type) {
		case *FuncExpr:
			v = n.Vol
		case *OpExpr:
			v = n.Vol
		case *DistinctExpr:
			v = n.Vol
		case *NullIfExpr:
			v = n.Vol
		case *ScalarArrayOpExpr:
			v = n.Vol
		case *CoerceViaIO:
			v = n.Vol
		case *SQLValueFunction:
			v = 's'
		}
		if rank(v) > rank(worst) {
			worst = v
		}
		return true
	})
	return worst
}

func countParams(e Expr, n int) []int {
	counts := make([]int, n)
	Walk(e, func(node Expr) bool {
		if pr, ok := node.(*Param); ok && pr.Kind == paramExtern && pr.ID >= 1 && pr.ID <= n {
			counts[pr.ID-1]++
		}
		return true
	})
	return counts
}

func isSimpleInlineArg(e Expr) bool {
	switch e.(type) {
	case *Const, *Var, *Param:
		return true
	}
	return false
}
