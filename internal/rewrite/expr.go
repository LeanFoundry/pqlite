package rewrite

import (
	"context"
	"encoding/hex"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/LeanFoundry/pqlite/internal/analyze"
	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgfunc"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

// frame is a query that the emitter is inside of: Var.LevelsUp counts frames from the innermost.
// id is the number in the names r<id>_<rtindex> of its relations.
type frame struct {
	q  *analyze.Query
	id int
	// ctes is the name of the SQLite common table expression of each WITH item of q that is referenced.
	ctes map[string]string
	// inline says that the WITH items of q are written out at each reference, as those of an INSERT, UPDATE or
	// DELETE are, though q is a SELECT: the frame stands for the statement that has the data-modifying items.
	inline bool
	// above is, for each range table index of q that has an outer join above it in the FROM clause, the kind of
	// the outermost one (joinsAbove); nil until it is first asked.
	above map[int]joinAbove
	// gset is the grouping set of the branch of q that is emitted, when q has grouping sets.
	gset *groupBranch
}

// caseArg is the test expression of a CASE that is being emitted: a CaseTestExpr stands for its
// text. uses counts how often the text has been repeated.
type caseArg struct {
	text     string
	volatile bool
	uses     int
}

// emitter writes the SQLite text of the expressions of one query tree. Expressions come back as
// strings, so that an operator which SQLite lacks can repeat an argument (a searched CASE, an OR
// chain); a volatile argument is never repeated (recipe R12).
type emitter struct {
	ctx    context.Context
	r      *Rewriter
	frames []*frame
	// top is the statement when it is a SELECT: the one query whose result columns may be whole rows (columns).
	top *analyze.Query
	// fromItems are the queries of FROM items (limits.fromItem).
	fromItems map[*analyze.Query]bool
	// ctes is the number of common table expressions that the statement has so far, for their names.
	ctes int
	// spools is the temporary table that holds the RETURNING rows of each data-modifying WITH item, and snap the
	// temporary copy of each table as the statement found it, which is read in place of the table (modifyingCTEs).
	spools map[*analyze.CommonTableExpr]string
	snap   map[uint32]string
	// rowids is the temporary table of the rowids that a table had when a WITH statement began, for each table that an
	// UPDATE or DELETE of the statement changes after an INSERT has added rows to it: the rows of the snapshot.
	rowids map[uint32]string
	// deferKeys and keyChanges are Plan.DeferKeys and Plan.Changes of a WITH statement (modifyingCTEs).
	deferKeys  bool
	keyChanges []Change
	// parts are the WITH items that change a table whose triggers fire, and those that are a MERGE (Plan.Parts). held says that
	// one of them keeps temporary tables until the end of the statement (an item with triggers), which no other may make.
	parts []*DrivenPart
	held  bool
	cases []*caseArg
	// domainValues are the texts that VALUE stands for in the domain checks being emitted, the innermost last.
	domainValues []string
	args         []ArgRef
	paramTypes   []uint32
	// bare writes a column of the relation as its bare physical name, for the expression of a
	// CHECK constraint, which SQLite has inside the table.
	bare bool
	// writes is set by a call of a function that changes a sequence: the plan needs the writer (R33).
	writes bool
	// leader is Plan.Leader.
	leader bool
	// rowLock is Plan.RowLock.
	rowLock string
	// plainLock is the query whose row marks return rowids instead of keeping the writer (rowMarks), and lockRefs is
	// Plan.RowLocks.
	plainLock *analyze.Query
	lockRefs  []RowLockRef
	// pre are the steps that run before the statement: the calls of the user functions in its FROM clauses, whose rows
	// it reads from temporary tables (userFunction); funcs numbers their tables.
	pre   []Step
	funcs int
	// scans is the index in pre of the step of each user function in FROM that has one: the statement and its replay
	// read the same table, and the function runs once.
	scans map[*analyze.RangeTblEntry]int
	// callsPL is set by a call of a PL/pgSQL function, which runs statements of its own.
	callsPL bool
	// callsUser is set by a call of any user function. Its writes are those of the function that it calls, which the plan cannot
	// tell, so a STABLE or IMMUTABLE one may need the writer that the statement did not take (Plan.CallsUser).
	callsUser bool
	plLang    uint32 // the OID of the language plpgsql, 0 until isPL looks it up
	// valuesDefault is set while an INSERT is emitted: for each VALUES entry, the default of the column
	// that each of its columns feeds, which replaces a DEFAULT of the list.
	valuesDefault map[*analyze.RangeTblEntry][]analyze.Expr
	// subst is the text of a Var in place of its column (RETURNING writes the target as t<oid>.c<n>).
	subst map[varKey]string
	// work, if set, takes every column of a FROM item of its statement into the worklist (plan WP2.6, Part D).
	work *worklist
	// ret, if set, is the action of a MERGE whose RETURNING list is emitted (mergeReturn).
	ret *mergeRet
	// initPlans, if set, takes the sub-selects over its table out of the expression (R21).
	initPlans *initPlans
	// subRows is the text that stands for the rows of a sub-select of ANY and ALL that initPlans has evaluated.
	subRows map[*analyze.Query]string
	// replay is the Replay of the INSERT that is emitted.
	replay *Replay
	// base is the number of parameters that precede the first of args in the text that is emitted: the row id ?1 of a replay text.
	base int
	// plainGroup writes a grouping expression as it is, where a Key type's would be first-value wrapped:
	// SQLite has no aggregate in GROUP BY.
	plainGroup bool
	// srfSlots is the column of the table function of its query level that stands for each set-returning
	// function call of a target list.
	srfSlots map[*analyze.FuncExpr]string
	// hashed are the comparisons of the test of a hashed SubPlan (hashedSubPlan), whose conflict of collations is in the hash
	// function.
	hashed map[*analyze.OpExpr]bool
}

// firstUserOID is FirstNormalObjectId (transam.h:197): the functions below it are built in.
const firstUserOID = 16384

func unsupported(what string) error {
	return pgerr.Unsupported("%s", what)
}

// unsupportedPlural is unsupported for a subject in the plural.
func unsupportedPlural(what string) error {
	return pgerr.UnsupportedPlural("%s", what)
}

func quoteString(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

// callee is the SQLite function that runs a PostgreSQL function of volatility vol: pgi for an
// immutable one and pgv for every other, which SQLite must not fold or cache (rule 5).
func callee(vol byte) string {
	if vol == 'i' {
		return "pgi"
	}
	return "pgv"
}

// call is callee(vol)(id, args...).
func call(vol byte, id int, args ...string) string {
	return callee(vol) + "(" + strings.Join(append([]string{strconv.Itoa(id)}, args...), ", ") + ")"
}

// typeName is the name of a type for an error message: the catalog name, or element[] for a true
// array that is not plain-stored. It is format_type_extended (format_type.c:112, the array test at
// :149) without the keyword names, qualification and typmod.
func (e *emitter) typeName(oid uint32) (string, error) {
	t, err := e.r.Cat.Type(e.ctx, oid)
	if err != nil {
		return "", err
	}
	if t == nil {
		return "", pgerr.New(pgerr.InternalError, "cache lookup failed for type %d", oid)
	}
	if t.Elem != 0 && t.Subscript == pgoid.F_ARRAY_SUBSCRIPT_HANDLER && t.Storage != 'p' {
		el, err := e.r.Cat.Type(e.ctx, t.Elem)
		if err != nil {
			return "", err
		}
		if el != nil {
			return el.Name + "[]", nil
		}
	}
	return t.Name, nil
}

// checkType gives 0A000 for a type without a codec in package pgtypes. A record carries the types of its fields, so
// RECORD needs none.
func (e *emitter) checkType(oid uint32) error {
	if oid == pgoid.RECORDOID {
		return nil
	}
	if _, ok, err := e.r.Cat.ValueCodec(e.ctx, oid); err != nil || ok {
		return err
	}
	name, err := e.typeName(oid)
	if err != nil {
		return err
	}
	return unsupported("type " + name)
}

// bootstrapSQLBody is the prosrc that pg_proc.dat gives a SQL function whose body is in system_functions.sql.
const bootstrapSQLBody = "see system_functions.sql"

// checkFunc gives 0A000 for a function that package pgfunc does not implement. A function of language C
// is bound to the Go function registered for its library and symbol (pgfunc.BindCProc), which the plan
// then calls by OID. A SQLite expression stored before a restart binds in exec.Dispatch. A bootstrap SQL
// function whose body is the placeholder of pg_proc.dat has no Go function either, because pqlite does not run
// system_functions.sql: it is 0A000 and not a syntax error of the placeholder.
func (e *emitter) checkFunc(oid uint32) error {
	if _, _, ok := pgfunc.Lookup(int32(oid)); ok {
		return nil
	}
	p, err := e.r.Cat.Proc(e.ctx, oid)
	if err != nil {
		return err
	}
	if p == nil {
		return pgerr.New(pgerr.InternalError, "cache lookup failed for function %d", oid)
	}
	if p.Lang == pgoid.ClanguageId {
		if pgfunc.BindCProc(oid, p.Probin, p.Src, p.Strict) {
			return nil
		}
	}
	if p.Lang == pgoid.SQLlanguageId && p.Src == bootstrapSQLBody {
		return unsupported("function " + p.Name)
	}
	if !e.bare {
		isPL, err := e.isPL(p.Lang)
		if err != nil {
			return err
		}
		if p.Lang == pgoid.SQLlanguageId || isPL {
			e.callsUser = true
			if p.Volatile == 'v' {
				e.writes = true
			}
			if isPL {
				e.callsPL = true
			}
			return nil
		}
	}
	return unsupported("function " + p.Name)
}

// isPL says that lang is the language plpgsql.
func (e *emitter) isPL(lang uint32) (bool, error) {
	if e.plLang == 0 {
		oid, _, err := e.r.Cat.LanguageByName(e.ctx, "plpgsql")
		if err != nil {
			return false, err
		}
		e.plLang = oid
	}
	return e.plLang != 0 && lang == e.plLang, nil
}

// literal is the SQLite literal of a Const in the stored form of its type. No literal is a CAST
// (rule 2). SQLite has no NaN and no infinity literal: a NaN is the string "NaN" of the stored form
// and 9e999 overflows to infinity.
func literal(c *analyze.Const) (string, error) {
	if c.IsNull {
		return "NULL", nil
	}
	switch v := c.Val.(type) {
	case nil:
		return "NULL", nil
	case int64:
		return strconv.FormatInt(v, 10), nil
	case float64:
		switch {
		case math.IsNaN(v):
			return "'NaN'", nil
		case math.IsInf(v, 1):
			return "9e999", nil
		case math.IsInf(v, -1):
			return "-9e999", nil
		}
		return strconv.FormatFloat(v, 'e', -1, 64), nil
	case string:
		return quoteString(v), nil
	case []byte:
		return "x'" + hex.EncodeToString(v) + "'", nil
	}
	return "", pgerr.New(pgerr.InternalError, "constant of type %T", c.Val)
}

// expr is the SQLite text of x: a primary expression or one in parentheses, so that a caller can
// put it next to any operator. It ports the evaluation rules of ExecInitExprRec (execExpr.c:919).
func (e *emitter) expr(x analyze.Expr) (string, error) {
	if x == nil {
		return "", pgerr.New(pgerr.InternalError, "missing expression")
	}
	switch x := x.(type) {
	case *analyze.Const:
		return literal(x)
	case *analyze.Var:
		return e.variable(x)
	case *analyze.Param:
		return e.param(x)
	case *analyze.FuncExpr:
		if s, ok := e.srfSlots[x]; ok {
			return s, nil
		}
		return e.funcCall(x.FuncID, x.Vol, x.Variadic, x.Args)
	case *analyze.OpExpr:
		if noCollation(x) {
			// The analyzer left no collation for the operands: PostgreSQL refuses it when it compares them, or hashes them.
			as, err := e.exprs(x.Args)
			if err != nil {
				return "", err
			}
			if e.hashed[x] {
				as = append(as, "1")
			}
			return call(x.Vol, pgfunc.HelperNoCollation, as...), nil
		}
		return e.funcCall(x.OpFuncID, x.Vol, false, x.Args)
	case *analyze.DistinctExpr:
		return e.distinct(x)
	case *analyze.NullIfExpr:
		return e.nullIf(x)
	case *analyze.ScalarArrayOpExpr:
		return e.scalarArrayOp(x)
	case *analyze.ArrayExpr:
		return e.arrayExpr(x)
	case *analyze.BoolExpr:
		return e.boolExpr(x)
	case *analyze.RelabelType:
		a, err := e.expr(x.Arg)
		if err != nil {
			return "", err
		}
		// int4 is stored sign extended, oid and the reg* types unsigned (applyRelabelType does this to a Const).
		from := analyze.ExprType(x.Arg)
		switch {
		case from == pgoid.INT4OID && isOIDType(x.ResultType):
			return "(" + a + " & 4294967295)", nil
		case isOIDType(from) && x.ResultType == pgoid.INT4OID:
			return "(((" + a + " + 2147483648) & 4294967295) - 2147483648)", nil
		}
		return a, nil
	case *analyze.CollateExpr:
		return e.expr(x.Arg)
	case *analyze.CoerceViaIO:
		a, err := e.expr(x.Arg)
		if err != nil {
			return "", err
		}
		return call(x.Vol, pgfunc.HelperIOCast, strconv.Itoa(int(analyze.ExprType(x.Arg))), strconv.Itoa(int(x.ResultType)), a), nil
	case *analyze.ArrayCoerceExpr:
		return e.arrayCoerce(x)
	case *analyze.SubscriptingRef:
		return e.subscriptingRef(x)
	case *analyze.CaseExpr:
		return e.caseExpr(x)
	case *analyze.CaseTestExpr:
		return e.caseTest()
	case *analyze.MergeSupportFunc:
		if e.ret == nil {
			return "", unsupported("merge_action() outside the RETURNING list of MERGE")
		}
		return quoteString(e.ret.action), nil
	case *analyze.CoerceToDomain:
		return e.coerceToDomain(x)
	case *analyze.CoerceToDomainValue:
		return e.domainValue()
	case *analyze.CoalesceExpr:
		return e.coalesce(x)
	case *analyze.MinMaxExpr:
		return e.minMax(x)
	case *analyze.RowExpr:
		return e.rowExpr(x)
	case *analyze.FieldSelect:
		return e.fieldSelect(x)
	case *analyze.NullTest:
		a, err := e.expr(x.Arg)
		if err != nil {
			return "", err
		}
		if x.ArgIsRow {
			mode := "0"
			if x.Test == analyze.IsNotNull {
				mode = "1"
			}
			vol := byte('i')
			if isVolatile(x.Arg) {
				vol = 'v'
			}
			return call(vol, pgfunc.HelperRowNull, a, mode), nil
		}
		if x.Test == analyze.IsNotNull {
			return "(" + a + " IS NOT NULL)", nil
		}
		return "(" + a + " IS NULL)", nil
	case *analyze.BooleanTest:
		return e.booleanTest(x)
	case *analyze.SQLValueFunction:
		if x.TypMod >= 0 { // CURRENT_TIME(n), CURRENT_TIMESTAMP(n), LOCALTIME(n) and LOCALTIMESTAMP(n) round to n digits
			return call('s', pgfunc.HelperSQLValue, strconv.Itoa(int(x.Op)), strconv.Itoa(int(x.TypMod))), nil
		}
		return call('s', pgfunc.HelperSQLValue, strconv.Itoa(int(x.Op))), nil
	case *analyze.Aggref:
		return e.aggref(x, false)
	case *analyze.GroupingFunc:
		return e.groupingFunc(x)
	case *analyze.WindowFunc:
		return e.windowFunc(x)
	case *analyze.JsonValueExpr:
		return e.expr(x.Formatted)
	case *analyze.JsonConstructorExpr:
		return e.jsonConstructor(x)
	case *analyze.JsonIsPredicate:
		return e.jsonIsPredicate(x)
	case *analyze.JsonExpr:
		return e.jsonExpr(x)
	case *analyze.SubLink:
		if p := e.initPlans; p != nil {
			for rel := range p.rels {
				if queryReads(x.Subselect, rel, e.scope()) {
					return e.initPlan(x)
				}
			}
		}
		return e.subLink(x)
	}
	return "", unsupported("this kind of expression")
}

// scope is the queries of the frames, from the outermost to the one that is being emitted: the chain in which a
// reference to a WITH item finds its item (queryReads).
func (e *emitter) scope() []*analyze.Query {
	qs := make([]*analyze.Query, len(e.frames))
	for i, f := range e.frames {
		qs[i] = f.q
	}
	return qs
}

// tableOIDAtt is the attribute number of the system column tableoid.
const tableOIDAtt = -6

// tableOID is tableoid of the relation relid in the range table entry that v names: the OID of the relation, of the
// partition that holds the row for a partitioned table, which is the CASE that goes down its levels as the routing
// CHECK does (a row that no partition takes, which the CHECK keeps out, would be NULL).
func (e *emitter) tableOID(f *frame, v *analyze.Var, relid uint32) (string, error) {
	cl, err := e.r.Cat.Class(e.ctx, relid)
	if err != nil {
		return "", err
	}
	if cl == nil {
		return "", pgerr.New(pgerr.InternalError, "cache lookup failed for relation %d", relid)
	}
	return e.partitionOID(f, v, cl)
}

func (e *emitter) partitionOID(f *frame, v *analyze.Var, cl *catalog.Class) (string, error) {
	if cl.Kind != 'p' {
		return strconv.FormatUint(uint64(cl.OID), 10), nil
	}
	parts, err := e.r.Cat.PartitionsOf(e.ctx, cl.OID)
	if err != nil {
		return "", err
	}
	var whens []string
	rest := "NULL"
	for _, p := range parts {
		oid, err := e.partitionOID(f, v, p)
		if err != nil {
			return "", err
		}
		spec, err := analyze.PartitionBound(p)
		if err != nil {
			return "", err
		}
		if spec.IsDefault {
			rest = oid
			continue
		}
		q, err := analyze.PartitionLocalQual(e.ctx, e.r.Cat, p)
		if err != nil {
			return "", err
		}
		analyze.Walk(q, func(x analyze.Expr) bool {
			if k, ok := x.(*analyze.Var); ok {
				k.RT, k.LevelsUp, k.ReturningType = v.RT, 0, v.ReturningType
			}
			return true
		})
		cond, err := e.exprAt(f, nil, q)
		if err != nil {
			return "", err
		}
		whens = append(whens, " WHEN "+cond+" THEN "+oid)
	}
	if len(whens) == 0 {
		return rest, nil
	}
	return "CASE" + strings.Join(whens, "") + " ELSE " + rest + " END", nil
}

// variable is the column that a Var names. A Var on a join entry stands for its alias variable
// (flatten_join_alias_vars, var.c:855), a Var on the grouping entry for the grouping expression
// (flatten_group_exprs, var.c:1073). A column of a catalog relation keeps its name; of any other
// range table entry it is c<attnum> (rule 3). A column in e.subst, or one that e.work takes, has the
// text that returning.go gives it.
func (e *emitter) variable(v *analyze.Var) (string, error) {
	switch {
	case v.Att < 0 && v.Att != tableOIDAtt:
		return "", unsupportedPlural("system columns")
	case v.Att == 0:
		return "", unsupported("a whole-row reference outside the json functions, count and pg_typeof")
	case v.ReturningType != 0 && e.ret == nil:
		return "", unsupported("OLD and NEW in RETURNING")
	case v.LevelsUp >= len(e.frames):
		return "", pgerr.New(pgerr.InternalError, "variable refers to query level %d of %d", v.LevelsUp, len(e.frames))
	}
	f := e.frames[len(e.frames)-1-v.LevelsUp]
	if v.RT < 1 || v.RT > len(f.q.RTable) {
		return "", pgerr.New(pgerr.InternalError, "variable refers to range table entry %d of %d", v.RT, len(f.q.RTable))
	}
	if r := e.ret; r != nil && f == r.frame && v.RT == r.target {
		if s, ok := r.cols[v.ReturningType][v.Att]; ok {
			return s, nil
		}
	}
	if v.Att == tableOIDAtt {
		if r := e.ret; r != nil && f == r.frame && v.RT == r.target && (v.ReturningType == 1 && r.action == "INSERT" || v.ReturningType == 2 && r.action == "DELETE") {
			return "NULL", nil // the row that the action does not have
		}
		if rte := f.q.RTable[v.RT-1]; rte.Kind == analyze.RTERelation {
			return e.tableOID(f, v, rte.RelID)
		}
		return "", unsupportedPlural("system columns")
	}
	if s, ok := e.subst[varKey{f, v.RT, v.Att}]; ok {
		return s, nil
	}
	if w := e.work; w != nil && f == w.frame && v.RT != w.target {
		return w.column(v), nil
	}
	rte := f.q.RTable[v.RT-1]
	switch rte.Kind {
	case analyze.RTESubquery:
		mode, err := e.lateralMode(f, v.RT)
		if err != nil {
			return "", err
		}
		if mode == lateralInline {
			return e.inlineVar(f, rte, int(v.Att))
		}
	case analyze.RTEFunction:
		if rte.TableFunc != nil || isUserFunction(rte) {
			break // its table has the columns c1 to c<n>
		}
		place, field, total, err := e.funcColumn(rte, int(v.Att))
		if err != nil {
			return "", err
		}
		// The column after those of the functions is the ordinality.
		if rte.FuncOrdinality && int(v.Att) == total+1 {
			return "r" + strconv.Itoa(f.id) + "_" + strconv.Itoa(v.RT) + ".ord", nil
		}
		if place > 0 {
			s := "r" + strconv.Itoa(f.id) + "_" + strconv.Itoa(v.RT) + ".c" + strconv.Itoa(place)
			if field >= 0 {
				return call('i', pgfunc.HelperField, s, strconv.Itoa(field)), nil
			}
			return s, nil
		}
	case analyze.RTEJoin:
		return e.inFrame(f, rte.JoinAliasVars, int(v.Att))
	case analyze.RTEGroup:
		var s string
		var err error
		if g := f.gset; g != nil {
			// A column that the set does not group by is NULL in its rows.
			if g.none {
				return "NULL", nil
			}
			s = g.column(int(v.Att) - 1)
		} else {
			s, err = e.inFrame(f, rte.GroupExprs, int(v.Att))
		}
		if err != nil || e.plainGroup {
			return s, err
		}
		// A group holds keys of different scales, and PostgreSQL prints the first row seen. SQLite's
		// bare column is any row of the group, the min or max row when the query has a native min or max.
		if x := rte.GroupExprs[v.Att-1]; !e.isConst(x) {
			if _, keyed, err := e.keySQL(analyze.ExprType(x), ""); err != nil {
				return "", err
			} else if keyed {
				return "pga(" + strconv.Itoa(pgfunc.HelperFirst) + ", " + s + ")", nil
			}
		}
		return s, nil
	case analyze.RTERelation:
		cl, err := e.r.Cat.Class(e.ctx, rte.RelID)
		if err != nil {
			return "", err
		}
		if cl == nil {
			return "", pgerr.New(pgerr.InternalError, "cache lookup failed for relation %d", rte.RelID)
		}
		attrs, err := e.r.Cat.Attributes(e.ctx, rte.RelID)
		if err != nil {
			return "", err
		}
		for _, a := range attrs {
			if a.Num == v.Att {
				if e.bare {
					return catalog.PhysColumn(cl, a), nil
				}
				return "r" + strconv.Itoa(f.id) + "_" + strconv.Itoa(v.RT) + "." + catalog.PhysColumn(cl, a), nil
			}
		}
		return "", pgerr.New(pgerr.InternalError, "no column %d in relation %d", v.Att, rte.RelID)
	}
	return "r" + strconv.Itoa(f.id) + "_" + strconv.Itoa(v.RT) + ".c" + strconv.Itoa(int(v.Att)), nil
}

// inFrame emits the att-th of list as an expression of the query of frame f, whose Vars count
// their levels from f.
func (e *emitter) inFrame(f *frame, list []analyze.Expr, att int) (string, error) {
	if att > len(list) || list[att-1] == nil {
		return "", pgerr.New(pgerr.InternalError, "no expression for column %d", att)
	}
	return e.exprAt(f, nil, list[att-1])
}

// exprAt emits x with the frames above f dropped and, if inner is not nil, inner as the frame x is in:
// the Vars of x count their levels from there.
func (e *emitter) exprAt(f, inner *frame, x analyze.Expr) (string, error) {
	saved := e.frames
	for i, g := range e.frames {
		if g == f {
			// Clip, so that a frame pushed meanwhile cannot overwrite an entry of saved.
			e.frames = slices.Clip(e.frames[:i+1])
		}
	}
	defer func() { e.frames = saved }()
	if inner != nil {
		e.frames = append(e.frames, inner)
	}
	return e.expr(x)
}

// param is ?n for an extern parameter, bound by the n-th ArgRef, and c<id> for the output column of
// the sub-select that a sub-link parameter stands for.
func (e *emitter) param(p *analyze.Param) (string, error) {
	switch p.Kind {
	case 0:
		e.args = append(e.args, ArgRef{Param: p.ID})
		for len(e.paramTypes) < p.ID {
			e.paramTypes = append(e.paramTypes, 0)
		}
		e.paramTypes[p.ID-1] = p.Type
		// A parameter of a domain type is checked as domain_in checks the value bound to it (variable_coerce_param_hook).
		if e.r != nil && e.r.ParamsAreValues {
			return "?" + strconv.Itoa(e.base+len(e.args)), nil
		}
		return e.domainCheck(p.Type, "?"+strconv.Itoa(e.base+len(e.args)), false)
	case 2:
		return "c" + strconv.Itoa(p.ID), nil
	}
	return "", unsupported("this kind of parameter")
}

// exprs emits each of xs.
func (e *emitter) exprs(xs []analyze.Expr) ([]string, error) {
	out := make([]string, len(xs))
	for i, x := range xs {
		s, err := e.expr(x)
		if err != nil {
			return nil, err
		}
		out[i] = s
	}
	return out, nil
}

// funcCall is a call of function id on args. Functions that SQLite has itself come out as SQLite
// operators; the rest as pgi or pgv calls.
func (e *emitter) funcCall(id uint32, vol byte, variadic bool, args []analyze.Expr) (string, error) {
	switch id {
	case pgoid.F_PG_TYPEOF:
		// pg_typeof (misc.c:564) answers from the type of its argument, which the callback cannot
		// see; helper -3 takes it first.
		if len(args) == 1 {
			a := "NULL" // a whole row has no value to evaluate
			if v, ok := wholeRowVar(args[0]); ok {
				if err := e.checkWholeRow(v); err != nil {
					return "", err
				}
			} else {
				var err error
				if a, err = e.expr(args[0]); err != nil {
					return "", err
				}
			}
			return call(vol, pgfunc.HelperTypeOf, strconv.Itoa(int(analyze.ExprType(args[0]))), a), nil
		}
	case pgoid.F_ROW_TO_JSON_RECORD, pgoid.F_ROW_TO_JSON_RECORD_BOOL:
		// The record carries its field types, so the value goes as it is.
		as := make([]string, len(args))
		for i, x := range args {
			var err error
			if v, ok := wholeRowVar(x); ok {
				as[i], err = e.wholeRow(v)
			} else {
				as[i], err = e.expr(x)
			}
			if err != nil {
				return "", err
			}
		}
		return e.apply(id, vol, as...)
	case pgoid.F_TO_JSON, pgoid.F_JSON_BUILD_OBJECT_ANY, pgoid.F_JSON_BUILD_ARRAY_ANY,
		pgoid.F_TO_JSONB, pgoid.F_JSONB_BUILD_OBJECT_ANY, pgoid.F_JSONB_BUILD_ARRAY_ANY:
		// These read the type of each argument from the call expression (get_fn_expr_argtype, or
		// extract_variadic_args), which the callback cannot see: the type goes before each value.
		if variadic {
			return "", unsupported("json_build_object, json_build_array, jsonb_build_object and jsonb_build_array with VARIADIC")
		}
		parts := make([]string, 0, 2*len(args))
		for _, x := range args {
			t, s, err := e.jsonValue(x)
			if err != nil {
				return "", err
			}
			parts = append(parts, strconv.Itoa(int(t)), s)
		}
		return e.apply(id, vol, parts...)
	case pgoid.F_FORMAT_TEXT_ANY:
		// format reads the type of each argument after the format from the call expression
		// (get_fn_expr_argtype), which the callback cannot see: the type goes before each value. With VARIADIC the
		// arguments are the format and the array, whose elements carry their type.
		if variadic {
			if err := e.checkType(analyze.ExprType(args[1])); err != nil {
				return "", err
			}
			as, err := e.exprs(args)
			if err != nil {
				return "", err
			}
			return e.apply(id, vol, as...)
		}
		parts := make([]string, 0, 2*len(args)-1)
		for i, x := range args {
			if i == 0 {
				s, err := e.expr(x)
				if err != nil {
					return "", err
				}
				parts = append(parts, s)
				continue
			}
			t, s, err := e.jsonValue(x)
			if err != nil {
				return "", err
			}
			parts = append(parts, strconv.Itoa(int(t)), s)
		}
		return e.apply(id, vol, parts...)
	case pgoid.F_ENUM_FIRST, pgoid.F_ENUM_LAST, pgoid.F_ENUM_RANGE_ANYENUM, pgoid.F_ENUM_RANGE_ANYENUM_ANYENUM:
		// These read the enum type from the call expression (get_fn_expr_argtype), which the callback
		// cannot see: the type of the first argument goes first.
		if len(args) > 0 {
			as, err := e.exprs(args)
			if err != nil {
				return "", err
			}
			return e.apply(id, vol, append([]string{strconv.Itoa(int(analyze.ExprType(args[0])))}, as...)...)
		}
	case pgoid.F_ANYTEXTCAT, pgoid.F_TEXTANYCAT:
		// anytextcat and textanycat are SQL functions, select $1 || $2::text (pg_proc.dat:6251-6258):
		// the other argument goes through its cast to text.
		if len(args) == 2 {
			l, err := e.castToText(vol, args[0])
			if err != nil {
				return "", err
			}
			r, err := e.castToText(vol, args[1])
			if err != nil {
				return "", err
			}
			return "(" + l + " || " + r + ")", nil
		}
	case pgoid.F_ARRAY_APPEND, pgoid.F_ARRAY_PREPEND:
		if len(args) == 2 {
			return e.arrayAdd(id, vol, args)
		}
	case storeCheckFunc:
		as, err := e.exprs(args)
		if err != nil {
			return "", err
		}
		return call(vol, pgfunc.HelperNoRecord, as...), nil
	case pgoid.F_NUM_NULLS, pgoid.F_NUM_NONNULLS:
		// count_nulls (misc.c:82) counts the elements of a VARIADIC array, which the callback cannot
		// tell from one argument that is an array: helper -48.
		if variadic {
			a, err := e.expr(args[0])
			if err != nil {
				return "", err
			}
			which := "0"
			if id == pgoid.F_NUM_NULLS {
				which = "1"
			}
			return call(vol, pgfunc.HelperNumNulls, which, a), nil
		}
	case pgoid.F_CONCAT:
		// concat (varlena.c:5770) skips NULL and prints each argument with its output function.
		if variadic {
			return "", unsupported("concat(VARIADIC ...)")
		}
		parts := make([]string, len(args))
		for i, x := range args {
			s, err := e.outputText(vol, x)
			if err != nil {
				return "", err
			}
			parts[i] = s
		}
		return call(vol, pgfunc.HelperConcat, parts...), nil
	}
	as, err := e.exprs(args)
	if err != nil {
		return "", err
	}
	return e.apply(id, vol, as...)
}

// outputText is x as text: the value itself for a type whose stored form is its text, otherwise
// the output function through helper -10.
func (e *emitter) outputText(vol byte, x analyze.Expr) (string, error) {
	s, err := e.expr(x)
	if err != nil {
		return "", err
	}
	switch t := analyze.ExprType(x); t {
	case pgoid.TEXTOID, pgoid.VARCHAROID, pgoid.BPCHAROID, pgoid.NAMEOID, pgoid.UNKNOWNOID:
		return s, nil
	default:
		return call(vol, pgfunc.HelperIOCast, strconv.Itoa(int(t)), strconv.Itoa(pgoid.TEXTOID), s), nil
	}
}

// castToText is x::text as find_coercion_pathway resolves it (parse_coerce.c:3130): the function of
// the pg_cast entry to text for a function cast, the value itself for a binary cast and for text,
// and helper -10 (an I/O conversion) when there is no entry. A function cast that package pgfunc
// lacks gives 0A000. A domain argument is not unwrapped.
func (e *emitter) castToText(vol byte, x analyze.Expr) (string, error) {
	s, err := e.expr(x)
	if err != nil {
		return "", err
	}
	src := analyze.ExprType(x)
	if src == pgoid.TEXTOID || src == pgoid.UNKNOWNOID {
		return s, nil
	}
	cast, err := e.r.Cat.Cast(e.ctx, src, pgoid.TEXTOID)
	if err != nil {
		return "", err
	}
	if cast != nil {
		switch cast.Method {
		case 'b':
			return s, nil
		case 'f':
			p, err := e.r.Cat.Proc(e.ctx, cast.Func)
			if err != nil {
				return "", err
			}
			if p == nil {
				return "", pgerr.New(pgerr.InternalError, "cache lookup failed for function %d", cast.Func)
			}
			return e.apply(cast.Func, p.Volatile, s)
		}
	}
	return call(vol, pgfunc.HelperIOCast, strconv.Itoa(int(src)), strconv.Itoa(pgoid.TEXTOID), s), nil
}

// apply is the call of function id on emitted arguments: the SQLite operator of a native function,
// else a pgi or pgv call of a function that package pgfunc implements.
func (e *emitter) apply(id uint32, vol byte, args ...string) (string, error) {
	if n, ok := native(id); ok && len(args) == 2 {
		return n.sql(args[0], args[1]), nil
	}
	if err := e.checkFunc(id); err != nil {
		return "", err
	}
	switch id {
	case pgoid.F_NEXTVAL, pgoid.F_SETVAL_REGCLASS_INT8, pgoid.F_SETVAL_REGCLASS_INT8_BOOL:
		e.writes = true
	case pgoid.F_PG_NOTIFY, pgoid.F_PG_ADVISORY_LOCK_INT8, pgoid.F_PG_ADVISORY_LOCK_INT4_INT4, pgoid.F_PG_ADVISORY_LOCK_SHARED_INT8,
		pgoid.F_PG_ADVISORY_LOCK_SHARED_INT4_INT4, pgoid.F_PG_ADVISORY_XACT_LOCK_INT8, pgoid.F_PG_ADVISORY_XACT_LOCK_INT4_INT4,
		pgoid.F_PG_ADVISORY_XACT_LOCK_SHARED_INT8, pgoid.F_PG_ADVISORY_XACT_LOCK_SHARED_INT4_INT4, pgoid.F_PG_TRY_ADVISORY_LOCK_INT8,
		pgoid.F_PG_TRY_ADVISORY_LOCK_INT4_INT4, pgoid.F_PG_TRY_ADVISORY_LOCK_SHARED_INT8, pgoid.F_PG_TRY_ADVISORY_LOCK_SHARED_INT4_INT4,
		pgoid.F_PG_TRY_ADVISORY_XACT_LOCK_INT8, pgoid.F_PG_TRY_ADVISORY_XACT_LOCK_INT4_INT4, pgoid.F_PG_TRY_ADVISORY_XACT_LOCK_SHARED_INT8,
		pgoid.F_PG_TRY_ADVISORY_XACT_LOCK_SHARED_INT4_INT4, pgoid.F_PG_ADVISORY_UNLOCK_INT8, pgoid.F_PG_ADVISORY_UNLOCK_INT4_INT4,
		pgoid.F_PG_ADVISORY_UNLOCK_SHARED_INT8, pgoid.F_PG_ADVISORY_UNLOCK_SHARED_INT4_INT4, pgoid.F_PG_ADVISORY_UNLOCK_ALL:
		e.leader = true
	}
	return call(vol, int(id), args...), nil
}

// isVolatile says that x has a volatile function call, in a sub-select too (R12, R22), which a
// repeated copy would run twice.
func isVolatile(x analyze.Expr) bool { return analyze.Volatility(x) == 'v' || hasVolatileSubLink(x) }

// nativeEq returns the native comparison that fn is, if it is "=".
func nativeEq(fn uint32) (nativeOp, bool) {
	n, ok := native(fn)
	return n, ok && n.isComparison() && n.Op == "="
}

// distinct is IS DISTINCT FROM (ExecInitExprRec, execExpr.c:1214). With a native equality it is
// IS NOT; otherwise a CASE over the Go equality, which repeats both arguments.
func (e *emitter) distinct(d *analyze.DistinctExpr) (string, error) {
	if len(d.Args) != 2 {
		return "", pgerr.New(pgerr.InternalError, "IS DISTINCT FROM with %d arguments", len(d.Args))
	}
	as, err := e.exprs(d.Args)
	if err != nil {
		return "", err
	}
	l, r := as[0], as[1]
	if n, ok := nativeEq(d.OpFuncID); ok {
		return "(" + n.operand(l) + " IS NOT " + n.operand(r) + ")", nil
	}
	if isVolatile(d.Args[0]) || isVolatile(d.Args[1]) {
		return "", unsupported("IS DISTINCT FROM with a volatile argument")
	}
	eq, err := e.apply(d.OpFuncID, d.Vol, l, r)
	if err != nil {
		return "", err
	}
	return "CASE WHEN " + l + " IS NULL THEN " + r + " IS NOT NULL WHEN " + r + " IS NULL THEN 1 ELSE NOT " + eq + " END", nil
}

// nullIf is NULLIF (execExpr.c:1236): NULL when the arguments are equal, else the first. The first
// argument comes twice.
func (e *emitter) nullIf(n *analyze.NullIfExpr) (string, error) {
	if len(n.Args) != 2 {
		return "", pgerr.New(pgerr.InternalError, "NULLIF with %d arguments", len(n.Args))
	}
	if isVolatile(n.Args[0]) {
		return "", unsupported("NULLIF with a volatile first argument")
	}
	as, err := e.exprs(n.Args)
	if err != nil {
		return "", err
	}
	eq, err := e.apply(n.OpFuncID, n.Vol, as[0], as[1])
	if err != nil {
		return "", err
	}
	return "CASE WHEN " + eq + " THEN NULL ELSE " + as[0] + " END", nil
}

// scalarArrayOp is op ANY/ALL (array) (ExecEvalScalarArrayOp, execExprInterp.c:4031). Over an
// ArrayExpr, which is how an IN list reaches the rewriter, a native = (ANY) or <> (ALL) is IN or
// NOT IN, and any other operator an OR or AND chain that repeats the left side. Over every other
// array it is helper -40.
func (e *emitter) scalarArrayOp(s *analyze.ScalarArrayOpExpr) (string, error) {
	if len(s.Args) != 2 {
		return "", pgerr.New(pgerr.InternalError, "ANY/ALL with %d arguments", len(s.Args))
	}
	l, err := e.expr(s.Args[0])
	if err != nil {
		return "", err
	}
	if arr, ok := s.Args[1].(*analyze.ArrayExpr); ok && !arr.Multidims && len(arr.Elems) > 0 {
		elems, err := e.exprs(arr.Elems)
		if err != nil {
			return "", err
		}
		noColl := s.InputColl == 0 && collatedComparison(s.OpFuncID) // PostgreSQL refuses the comparison when it runs
		n, isNative := native(s.OpFuncID)
		if isNative && !noColl && n.isComparison() && ((s.UseOr && n.Op == "=") || (!s.UseOr && n.Op == "<>")) {
			l = n.operand(l)
			if n.isKey() {
				// A key is not a collation: both sides of the test are keys.
				for i := range elems {
					elems[i] = n.operand(elems[i])
				}
			}
			in := " IN ("
			if !s.UseOr {
				in = " NOT IN ("
			}
			return "(" + l + in + strings.Join(elems, ", ") + "))", nil
		}
		if len(elems) > 1 && isVolatile(s.Args[0]) {
			return "", unsupported("ANY/ALL over a list with a volatile left operand")
		}
		parts := make([]string, len(elems))
		for i, el := range elems {
			if noColl {
				parts[i] = call(s.Vol, pgfunc.HelperNoCollation, l, el)
			} else if parts[i], err = e.apply(s.OpFuncID, s.Vol, l, el); err != nil {
				return "", err
			}
		}
		if len(parts) == 1 {
			return parts[0], nil
		}
		join := " AND "
		if s.UseOr {
			join = " OR "
		}
		return "(" + balancedJoin(parts, join) + ")", nil
	}
	r, err := e.expr(s.Args[1])
	if err != nil {
		return "", err
	}
	if err := e.checkFunc(s.OpFuncID); err != nil {
		return "", err
	}
	useOr := "0"
	if s.UseOr {
		useOr = "1"
	}
	args := []string{strconv.Itoa(int(s.OpFuncID)), useOr, l, r}
	if s.InputColl == 0 && collatedComparison(s.OpFuncID) {
		args = append(args, "1") // the operator of a text comparison with no collation to use
	}
	return call(s.Vol, pgfunc.HelperScalarArrayOp, args...), nil
}

// balancedJoin is the parts joined by the operator join, AND or OR. SQLite parses a chain left-deep, one level of its
// expression tree for each term, and refuses a tree of more than 1000 levels (SQLITE_MAX_EXPR_DEPTH), so a chain of
// more than 64 terms is two parenthesised halves, joined, whose depth is logarithmic. AND and OR are associative, also
// over NULL.
func balancedJoin(parts []string, join string) string {
	if len(parts) <= 64 {
		return strings.Join(parts, join)
	}
	h := len(parts) / 2
	return "(" + balancedJoin(parts[:h], join) + ")" + join + "(" + balancedJoin(parts[h:], join) + ")"
}

// boolExpr is AND, OR and NOT (execExpr.c:1381).
func (e *emitter) boolExpr(b *analyze.BoolExpr) (string, error) {
	as, err := e.exprs(b.Args)
	if err != nil {
		return "", err
	}
	switch b.Op {
	case analyze.NotExpr:
		if len(as) == 1 {
			return "(NOT " + as[0] + ")", nil
		}
	case analyze.AndExpr:
		return "(" + balancedJoin(as, " AND ") + ")", nil
	case analyze.OrExpr:
		return "(" + balancedJoin(as, " OR ") + ")", nil
	}
	return "", pgerr.New(pgerr.InternalError, "boolean expression of kind %d with %d arguments", b.Op, len(as))
}

// booleanTest is IS [NOT] TRUE, FALSE and UNKNOWN (execExpr.c:2549). A boolean is stored as 1 or
// 0, so IS compares it, and NULL is the unknown value.
func (e *emitter) booleanTest(t *analyze.BooleanTest) (string, error) {
	a, err := e.expr(t.Arg)
	if err != nil {
		return "", err
	}
	var is string
	switch t.Test {
	case analyze.IsTrue:
		is = " IS 1"
	case analyze.IsNotTrue:
		is = " IS NOT 1"
	case analyze.IsFalse:
		is = " IS 0"
	case analyze.IsNotFalse:
		is = " IS NOT 0"
	case analyze.IsUnknown:
		is = " IS NULL"
	case analyze.IsNotUnknown:
		is = " IS NOT NULL"
	default:
		return "", pgerr.New(pgerr.InternalError, "boolean test of kind %d", t.Test)
	}
	return "(" + a + is + ")", nil
}

// caseExpr is CASE (execExpr.c:1777). A simple CASE, whose every WHEN is a native non-bpchar = on
// the test expression, keeps its form and evaluates the test once. Any other comes out as a
// searched CASE with the test expression written in place of each CaseTestExpr; a volatile test
// expression gives 0A000 where that repeats it (recipe R12).
func (e *emitter) caseExpr(c *analyze.CaseExpr) (string, error) {
	var b strings.Builder
	b.WriteString("CASE ")
	simple := c.Arg != nil
	for _, w := range c.Whens {
		if simple && simpleWhen(w.Cond) == nil {
			simple = false
		}
	}
	if c.Arg != nil {
		a, err := e.expr(c.Arg)
		if err != nil {
			return "", err
		}
		if simple {
			b.WriteString(a + " ")
		} else {
			e.cases = append(e.cases, &caseArg{text: a, volatile: isVolatile(c.Arg)})
			defer func() { e.cases = e.cases[:len(e.cases)-1] }()
		}
	}
	for _, w := range c.Whens {
		var cond string
		var err error
		if simple {
			cond, err = e.expr(simpleWhen(w.Cond).Args[1])
		} else {
			cond, err = e.expr(w.Cond)
		}
		if err != nil {
			return "", err
		}
		res, err := e.expr(w.Result)
		if err != nil {
			return "", err
		}
		b.WriteString("WHEN " + cond + " THEN " + res + " ")
	}
	b.WriteString("ELSE ")
	if c.Default == nil {
		b.WriteString("NULL")
	} else {
		d, err := e.expr(c.Default)
		if err != nil {
			return "", err
		}
		b.WriteString(d)
	}
	b.WriteString(" END")
	return b.String(), nil
}

// simpleWhen returns the OpExpr of a WHEN condition that is a native non-bpchar = with the
// CaseTestExpr on its left, which is how transformCaseExpr builds it; nil for any other.
func simpleWhen(cond analyze.Expr) *analyze.OpExpr {
	op, ok := cond.(*analyze.OpExpr)
	if !ok || len(op.Args) != 2 {
		return nil
	}
	if n, ok := nativeEq(op.OpFuncID); !ok || n.Kind != nativeCmp {
		return nil
	}
	if _, ok := stripRelabel(op.Args[0]).(*analyze.CaseTestExpr); !ok {
		return nil
	}
	return op
}

// isOIDType is true for oid and the reg* types, which store an unsigned 32-bit value.
func isOIDType(t uint32) bool { return t == pgoid.OIDOID || pgtypes.IsReg(t) }

// stripRelabel is x without the RelabelType nodes around it.
func stripRelabel(x analyze.Expr) analyze.Expr {
	for {
		r, ok := x.(*analyze.RelabelType)
		if !ok {
			return x
		}
		x = r.Arg
	}
}

// caseTest is the test expression of the innermost CASE, written out again.
func (e *emitter) caseTest() (string, error) {
	if len(e.cases) == 0 {
		return "", pgerr.New(pgerr.InternalError, "CASE test expression outside CASE")
	}
	c := e.cases[len(e.cases)-1]
	if c.uses++; c.uses > 1 && c.volatile {
		return "", unsupported("CASE with a volatile test expression")
	}
	return c.text, nil
}

// coalesce is COALESCE (execExpr.c:2187). SQLite wants two arguments.
func (e *emitter) coalesce(c *analyze.CoalesceExpr) (string, error) {
	as, err := e.exprs(c.Args)
	if err != nil {
		return "", err
	}
	if len(as) == 1 {
		return as[0], nil
	}
	return "COALESCE(" + strings.Join(as, ", ") + ")", nil
}

// minMax is GREATEST and LEAST (ExecEvalMinMax, execExprInterp.c:3691) through helpers -41 and
// -42, for a type that SQLite orders as PostgreSQL does or that has a sort key (the helper compares
// the Key bytes).
func (e *emitter) minMax(m *analyze.MinMaxExpr) (string, error) {
	t, ok, err := e.r.Cat.ValueCodec(e.ctx, m.Type)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", e.checkType(m.Type)
	}
	if _, keyed := KeySQL(m.Type, ""); !keyed && t.Compare() != pgtypes.Native && t.Compare() != pgtypes.NativeRTrim {
		name, err := e.typeName(m.Type)
		if err != nil {
			return "", err
		}
		return "", unsupportedPlural("GREATEST and LEAST of type " + name)
	}
	as, err := e.exprs(m.Args)
	if err != nil {
		return "", err
	}
	id := pgfunc.HelperGreatest
	if m.Op == analyze.IsLeast {
		id = pgfunc.HelperLeast
	}
	return call('i', id, append([]string{strconv.Itoa(int(m.Type))}, as...)...), nil
}

// PartitionQualSQL is the partition constraint of the partition part (analyze.PartitionQual) as SQLite text over the bare
// physical columns of its tree, which are those of the table that holds the rows, or "" for a partition that takes every row.
func PartitionQualSQL(ctx context.Context, cat *catalog.Snapshot, part *catalog.Class) (string, error) {
	qual, err := analyze.PartitionQual(ctx, cat, part)
	if err != nil || qual == nil {
		return "", err
	}
	return RelExprSQL(ctx, cat, part, qual)
}

// RelExprSQL is the SQLite text of the expression x over the one relation rel, which names its
// columns by the bare physical name, as a CHECK constraint of the table needs it. An expression that
// needs a plan step, such as a parameter, is 0A000.
func RelExprSQL(ctx context.Context, cat *catalog.Snapshot, rel *catalog.Class, x analyze.Expr) (string, error) {
	e := &emitter{ctx: ctx, r: &Rewriter{Cat: cat}, bare: true}
	e.frames = []*frame{{q: &analyze.Query{RTable: []*analyze.RangeTblEntry{{Kind: analyze.RTERelation, RelID: rel.OID}}}}}
	sql, err := e.expr(x)
	if err != nil {
		return "", err
	}
	if len(e.args) > 0 {
		return "", unsupported("a parameter in a table expression")
	}
	return sql, nil
}
