package analyze

import (
	"fmt"
	"io"
	"strconv"
	"strings"
)

// Dump writes e as one line per node, indented two spaces per depth. A line is the node name and
// space-separated key=value fields named as in PostgreSQL's node text, in lower case, without
// locations and values. With full set, " | " and the fields that are only pqlite's (volatility,
// value, location) follow. The shape (full unset) is what the recorder derives from PostgreSQL's
// stored tree, so the two compare as strings. The children of a CASE are labelled arg:, when:,
// then: and else:.
func Dump(w io.Writer, e Expr, full bool) error {
	d := dumper{full: full}
	d.node(e, 0)
	_, err := io.WriteString(w, d.b.String())
	return err
}

type dumper struct {
	b    strings.Builder
	full bool
}

func (d *dumper) line(depth int, name, shape, extra string) {
	d.b.WriteString(strings.Repeat("  ", depth))
	d.b.WriteString(name)
	if shape != "" {
		d.b.WriteByte(' ')
		d.b.WriteString(shape)
	}
	if d.full && extra != "" {
		d.b.WriteString(" | ")
		d.b.WriteString(extra)
	}
	d.b.WriteByte('\n')
}

func (d *dumper) label(depth int, s string) {
	d.b.WriteString(strings.Repeat("  ", depth))
	d.b.WriteString(s)
	d.b.WriteString(":\n")
}

func (d *dumper) list(l []Expr, depth int) {
	for _, e := range l {
		d.node(e, depth)
	}
}

func (d *dumper) node(e Expr, depth int) {
	f := fmt.Sprintf
	switch e := e.(type) {
	case *Const:
		d.line(depth, "Const", f("consttype=%d consttypmod=%d constcollid=%d constisnull=%t", e.Type, e.TypMod, e.Coll, e.IsNull),
			f("val=%s loc=%d", dumpVal(e.Val), e.Loc))
	case *Var:
		shape := f("varno=%d varattno=%d vartype=%d vartypmod=%d varcollid=%d varlevelsup=%d", e.RT, e.Att, e.Type, e.TypMod, e.Coll, e.LevelsUp)
		if len(e.NullingRels) > 0 {
			shape += f(" varnullingrels=%v", e.NullingRels)
		}
		if e.RTSyn != 0 && e.RTSyn != e.RT {
			shape += f(" varnosyn=%d", e.RTSyn)
		}
		if e.AttSyn != 0 && e.AttSyn != e.Att {
			shape += f(" varattnosyn=%d", e.AttSyn)
		}
		if e.ReturningType != 0 {
			shape += f(" varreturningtype=%d", e.ReturningType)
		}
		d.line(depth, "Var", shape, f("loc=%d", e.Loc))
	case *Param:
		shape := f("paramid=%d paramtype=%d paramtypmod=%d paramcollid=%d", e.ID, e.Type, e.TypMod, e.Coll)
		if e.Kind != 0 {
			shape += f(" paramkind=%d", e.Kind)
		}
		d.line(depth, "Param", shape, f("loc=%d", e.Loc))
	case *FuncExpr:
		d.line(depth, "FuncExpr", f("funcid=%d funcresulttype=%d funcretset=%t funcvariadic=%t funcformat=%d funccollid=%d inputcollid=%d",
			e.FuncID, e.ResultType, e.RetSet, e.Variadic, e.Format, e.Coll, e.InputColl), f("vol=%c loc=%d", e.Vol, e.Loc))
		d.list(e.Args, depth+1)
	case *OpExpr:
		d.opExpr("OpExpr", e, depth)
	case *DistinctExpr:
		d.opExpr("DistinctExpr", &e.OpExpr, depth)
	case *NullIfExpr:
		d.opExpr("NullIfExpr", &e.OpExpr, depth)
	case *ScalarArrayOpExpr:
		d.line(depth, "ScalarArrayOpExpr", f("opno=%d opfuncid=%d useor=%t inputcollid=%d", e.OpNo, e.OpFuncID, e.UseOr, e.InputColl),
			f("vol=%c loc=%d", e.Vol, e.Loc))
		d.list(e.Args, depth+1)
	case *ArrayExpr:
		d.line(depth, "ArrayExpr", f("array_typeid=%d array_collid=%d element_typeid=%d multidims=%t", e.ArrayType, e.Coll, e.ElemType, e.Multidims),
			f("loc=%d", e.Loc))
		d.list(e.Elems, depth+1)
	case *BoolExpr:
		d.line(depth, "BoolExpr", "boolop="+[...]string{"and", "or", "not"}[e.Op], f("loc=%d", e.Loc))
		d.list(e.Args, depth+1)
	case *RelabelType:
		d.line(depth, "RelabelType", f("resulttype=%d resulttypmod=%d resultcollid=%d relabelformat=%d", e.ResultType, e.ResultTypMod, e.Coll, e.Format),
			f("loc=%d", e.Loc))
		d.node(e.Arg, depth+1)
	case *CoerceViaIO:
		d.line(depth, "CoerceViaIO", f("resulttype=%d resultcollid=%d coerceformat=%d", e.ResultType, e.Coll, e.Format), f("vol=%c loc=%d", e.Vol, e.Loc))
		d.node(e.Arg, depth+1)
	case *CoerceToDomain:
		d.line(depth, "CoerceToDomain", f("resulttype=%d resulttypmod=%d resultcollid=%d coerceformat=%d", e.ResultType, e.ResultTypMod, e.Coll, e.Format), f("loc=%d", e.Loc))
		d.node(e.Arg, depth+1)
	case *CoerceToDomainValue:
		d.line(depth, "CoerceToDomainValue", f("typeid=%d typemod=%d collation=%d", e.Type, e.TypMod, e.Coll), f("loc=%d", e.Loc))
	case *ArrayCoerceExpr:
		d.line(depth, "ArrayCoerceExpr", f("resulttype=%d resulttypmod=%d resultcollid=%d coerceformat=%d", e.ResultType, e.ResultTypMod, e.Coll, e.Format),
			f("loc=%d", e.Loc))
		d.label(depth+1, "arg")
		d.node(e.Arg, depth+2)
		d.label(depth+1, "elemexpr")
		d.node(e.ElemExpr, depth+2)
	case *SubscriptingRef:
		d.line(depth, "SubscriptingRef", f("refcontainertype=%d refelemtype=%d refrestype=%d reftypmod=%d refcollid=%d", e.ContainerType, e.ElemType, e.ResultType, e.TypMod, e.Coll), "")
		for _, part := range []struct {
			label string
			l     []Expr
		}{{"refupperindexpr", e.Upper}, {"reflowerindexpr", e.Lower}} {
			if len(part.l) == 0 {
				continue
			}
			d.label(depth+1, part.label)
			for _, b := range part.l {
				if b == nil {
					d.line(depth+2, "NULL", "", "")
				} else {
					d.node(b, depth+2)
				}
			}
		}
		d.label(depth+1, "refexpr")
		d.node(e.Container, depth+2)
	case *CollateExpr:
		d.line(depth, "CollateExpr", f("colloid=%d", e.CollOID), f("loc=%d", e.Loc))
		d.node(e.Arg, depth+1)
	case *CaseExpr:
		d.line(depth, "CaseExpr", f("casetype=%d casecollid=%d", e.Type, e.Coll), f("loc=%d", e.Loc))
		if e.Arg != nil {
			d.label(depth+1, "arg")
			d.node(e.Arg, depth+2)
		}
		for _, w := range e.Whens {
			d.label(depth+1, "when")
			d.node(w.Cond, depth+2)
			d.label(depth+1, "then")
			d.node(w.Result, depth+2)
		}
		if e.Default != nil {
			d.label(depth+1, "else")
			d.node(e.Default, depth+2)
		}
	case *CaseTestExpr:
		d.line(depth, "CaseTestExpr", f("typeid=%d typemod=%d collation=%d", e.Type, e.TypMod, e.Coll), "")
	case *CoalesceExpr:
		d.line(depth, "CoalesceExpr", f("coalescetype=%d coalescecollid=%d", e.Type, e.Coll), f("loc=%d", e.Loc))
		d.list(e.Args, depth+1)
	case *MinMaxExpr:
		d.line(depth, "MinMaxExpr", f("minmaxtype=%d minmaxcollid=%d inputcollid=%d op=%d", e.Type, e.Coll, e.InputColl, e.Op), f("loc=%d", e.Loc))
		d.list(e.Args, depth+1)
	case *RowExpr:
		d.line(depth, "ROW", f("row_typeid=%d row_format=%d colnames=%q", e.RowTypeID, e.Format, e.ColNames), f("loc=%d", e.Loc))
		d.list(e.Args, depth+1)
	case *FieldSelect:
		d.line(depth, "FIELDSELECT", f("fieldnum=%d resulttype=%d resulttypmod=%d resultcollid=%d", e.FieldNum, e.ResultType, e.TypMod, e.Coll), "")
		d.node(e.Arg, depth+1)
	case *NullTest:
		d.line(depth, "NullTest", f("nulltesttype=%d argisrow=%t", e.Test, e.ArgIsRow), f("loc=%d", e.Loc))
		d.node(e.Arg, depth+1)
	case *BooleanTest:
		d.line(depth, "BooleanTest", f("booltesttype=%d", e.Test), f("loc=%d", e.Loc))
		d.node(e.Arg, depth+1)
	case *SQLValueFunction:
		d.line(depth, "SQLValueFunction", f("op=%d type=%d typmod=%d", e.Op, e.Type, e.TypMod), f("loc=%d", e.Loc))
	case *MergeSupportFunc:
		d.line(depth, "MergeSupportFunc", f("msftype=%d msfcollid=%d", e.Type, e.Coll), f("loc=%d", e.Loc))
	case *Aggref:
		d.line(depth, "Aggref", f("aggfnoid=%d aggtype=%d aggcollid=%d inputcollid=%d aggargtypes=%v aggstar=%t aggvariadic=%t aggkind=%c agglevelsup=%d",
			e.FnOID, e.Type, e.Coll, e.InputColl, e.ArgTypes, e.Star, e.Variadic, e.Kind, e.LevelsUp), f("loc=%d", e.Loc))
		d.exprs(depth, "aggdirectargs", e.DirectArgs)
		d.targets(depth, "args", e.Args)
		d.sortGroups(depth, "aggorder", e.Order)
		d.sortGroups(depth, "aggdistinct", e.Distinct)
		d.expr(depth, "aggfilter", e.Filter)
	case *JsonValueExpr:
		d.line(depth, "JsonValueExpr", f("format=%d encoding=%d", e.Format.Type, e.Format.Encoding), "")
		d.expr(depth, "raw_expr", e.Raw)
		d.expr(depth, "formatted_expr", e.Formatted)
	case *JsonConstructorExpr:
		d.line(depth, "JsonConstructorExpr", f("type=%d returning={format=%d encoding=%d typid=%d typmod=%d} unique=%t absent_on_null=%t",
			e.Kind, e.Returning.Format.Type, e.Returning.Format.Encoding, e.Returning.Type, e.Returning.TypMod, e.Unique, e.AbsentOnNull), f("loc=%d", e.Loc))
		d.exprs(depth, "args", e.Args)
		d.expr(depth, "func", e.Func)
		d.expr(depth, "coercion", e.Coercion)
	case *JsonExpr:
		d.line(depth, "JsonExpr", f("op=%d column_name=%q format=%d encoding=%d returning={format=%d encoding=%d typid=%d typmod=%d} passing_names=%q use_io_coercion=%t use_json_coercion=%t wrapper=%d omit_quotes=%t collation=%d",
			e.Op, e.ColumnName, e.Format.Type, e.Format.Encoding, e.Returning.Format.Type, e.Returning.Format.Encoding, e.Returning.Type, e.Returning.TypMod,
			e.PassingNames, e.UseIOCoercion, e.UseJSONCoercion, e.Wrapper, e.OmitQuotes, e.Collation), f("loc=%d", e.Loc))
		d.expr(depth, "formatted_expr", e.Formatted)
		d.expr(depth, "path_spec", e.PathSpec)
		d.exprs(depth, "passing_values", e.PassingValues)
		d.behavior(depth, "on_empty", e.OnEmpty)
		d.behavior(depth, "on_error", e.OnError)
	case *JsonIsPredicate:
		d.line(depth, "JsonIsPredicate", f("item_type=%d unique_keys=%t", e.ItemType, e.Unique), f("loc=%d", e.Loc))
		d.node(e.Expr, depth+1)
	case *GroupingFunc:
		d.line(depth, "GroupingFunc", f("refs=%v agglevelsup=%d", e.Refs, e.LevelsUp), f("loc=%d", e.Loc))
		d.exprs(depth, "args", e.Args)
	case *WindowFunc:
		d.line(depth, "WindowFunc", f("winfnoid=%d wintype=%d wincollid=%d inputcollid=%d winref=%d winstar=%t winagg=%t",
			e.FnOID, e.Type, e.Coll, e.InputColl, e.WinRef, e.Star, e.Agg), f("loc=%d", e.Loc))
		d.exprs(depth, "args", e.Args)
		d.expr(depth, "aggfilter", e.Filter)
	case *SetToDefault:
		d.line(depth, "SetToDefault", f("typeid=%d typemod=%d collation=%d", e.Type, e.TypMod, e.Coll), f("loc=%d", e.Loc))
	case *SubLink:
		d.line(depth, "SubLink", f("sublinktype=%d opername=%q", e.Kind, e.OperName), f("loc=%d", e.Loc))
		d.expr(depth, "testexpr", e.TestExpr)
		d.label(depth+1, "subselect")
		d.query(e.Subselect, depth+2)
	default:
		panic("analyze: Dump: unrecognized node type")
	}
}

func (d *dumper) opExpr(name string, e *OpExpr, depth int) {
	d.line(depth, name, fmt.Sprintf("opno=%d opfuncid=%d opresulttype=%d opcollid=%d inputcollid=%d", e.OpNo, e.OpFuncID, e.ResultType, e.Coll, e.InputColl),
		fmt.Sprintf("vol=%c loc=%d", e.Vol, e.Loc))
	d.list(e.Args, depth+1)
}

// dumpVal prints a Const's datum: null, an integer, a float, a quoted string or hex bytes.
func dumpVal(v any) string {
	switch v := v.(type) {
	case nil:
		return "null"
	case int64:
		return strconv.FormatInt(v, 10)
	case float64:
		return strconv.FormatFloat(v, 'g', -1, 64)
	case string:
		return strconv.Quote(v)
	case []byte:
		return fmt.Sprintf("x'%x'", v)
	}
	panic(fmt.Sprintf("analyze: Dump: unexpected datum %T", v))
}

// DumpQuery writes q in the format of Dump, a line per node. The Query line has the flags and the
// limit option, and for a statement that is not a SELECT the result relation, the OVERRIDING kind
// and the RETURNING aliases; its clauses follow under labels named as in PostgreSQL's node text, and a label
// is left out when its clause is empty. A RangeTblEntry line has the alias and eref names, as
// alias="n" aliascols=["a"] and eref=...; a TargetEntry's expression is its child. The shape
// (full unset) is what evActionQueryShape derives from the stored Query.
func DumpQuery(w io.Writer, q *Query, full bool) error {
	d := dumper{full: full}
	d.query(q, 0)
	_, err := io.WriteString(w, d.b.String())
	return err
}

// alias is the " key=<name> keycols=<names>" of an Alias, empty for nil; the column names are left
// out when there are none.
func alias(key string, a *Alias) string {
	if a == nil {
		return ""
	}
	s := fmt.Sprintf(" %s=%q", key, a.Name)
	if len(a.ColNames) > 0 {
		s += fmt.Sprintf(" %scols=%q", key, a.ColNames)
	}
	return s
}

// expr writes a child under a label, unless it is nil.
func (d *dumper) expr(depth int, label string, e Expr) {
	if e != nil {
		d.label(depth+1, label)
		d.node(e, depth+2)
	}
}

// exprs writes a list of children under a label, unless it is empty.
func (d *dumper) exprs(depth int, label string, l []Expr) {
	if len(l) > 0 {
		d.label(depth+1, label)
		d.list(l, depth+2)
	}
}

func (d *dumper) targets(depth int, label string, l []*TargetEntry) {
	if len(l) > 0 {
		d.label(depth+1, label)
		for _, te := range l {
			d.line(depth+2, "TargetEntry", fmt.Sprintf("resno=%d resname=%q ressortgroupref=%d resorigtbl=%d resorigcol=%d resjunk=%t",
				te.ResNo, te.ResName, te.SortGroupRef, te.ResOrigTbl, te.ResOrigCol, te.ResJunk), "")
			d.node(te.Expr, depth+3)
		}
	}
}

func (d *dumper) sortGroups(depth int, label string, l []*SortGroupClause) {
	if len(l) > 0 {
		d.label(depth+1, label)
		for _, sg := range l {
			d.line(depth+2, "SortGroupClause", fmt.Sprintf("tlesortgroupref=%d eqop=%d sortop=%d reverse_sort=%t nulls_first=%t hashable=%t",
				sg.TLESortGroupRef, sg.EqOp, sg.SortOp, sg.ReverseSort, sg.NullsFirst, sg.Hashable), "")
		}
	}
}

func (d *dumper) query(q *Query, depth int) {
	f := fmt.Sprintf
	shape := f("commandtype=%d hasaggs=%t haswindowfuncs=%t hassublinks=%t hasdistincton=%t hasgrouprte=%t hasforupdate=%t limitoption=%d",
		q.CommandType, q.HasAggs, q.HasWindowFuncs, q.HasSubLinks, q.HasDistinctOn, q.HasGroupRTE, q.HasForUpdate, q.LimitOption)
	if q.CommandType != CmdSelect {
		shape += f(" resultrelation=%d override=%d returningoldalias=%q returningnewalias=%q", q.ResultRelation, q.Override, q.ReturningOldAlias, q.ReturningNewAlias)
	}
	if q.CommandType == CmdMerge {
		shape += f(" mergetargetrelation=%d", q.MergeTargetRelation)
	}
	if len(q.CTEList) > 0 {
		shape += f(" hasrecursive=%t hasmodifyingcte=%t", q.HasRecursive, q.HasModifyingCTE)
	}
	d.line(depth, "Query", shape, "")
	if len(q.CTEList) > 0 {
		d.label(depth+1, "ctelist")
		for _, cte := range q.CTEList {
			d.line(depth+2, "CommonTableExpr", f("ctename=%q aliascolnames=%q ctematerialized=%d cterecursive=%t cterefcount=%d ctecolnames=%q ctecoltypes=%v ctecoltypmods=%v ctecolcollations=%v",
				cte.Name, cte.AliasColNames, cte.Materialize, cte.Recursive, cte.RefCount, cte.ColNames, cte.ColTypes, cte.ColTypMods, cte.ColCollations), "")
			d.label(depth+3, "ctequery")
			d.query(cte.Query, depth+4)
		}
	}
	if len(q.RTable) > 0 {
		d.label(depth+1, "rtable")
		for _, rte := range q.RTable {
			d.rte(rte, depth+2)
		}
	}
	if q.JoinTree != nil {
		d.label(depth+1, "jointree")
		d.fromExpr(q.JoinTree, depth+2)
	}
	d.targets(depth, "targetlist", q.TargetList)
	d.targets(depth, "returninglist", q.ReturningList)
	if oc := q.OnConflict; oc != nil {
		d.label(depth+1, "onconflict")
		d.line(depth+2, "OnConflictExpr", fmt.Sprintf("action=%d constraint=%d exclrelindex=%d", oc.Action, oc.Constraint, oc.ExclRelIndex), "")
		for _, ie := range oc.ArbiterElems {
			d.line(depth+3, "InferenceElem", fmt.Sprintf("infercollid=%d", ie.Collation), "")
			d.node(ie.Expr, depth+4)
		}
		d.expr(depth+2, "arbiterwhere", oc.ArbiterWhere)
		d.targets(depth+2, "onconflictset", oc.Set)
		d.expr(depth+2, "onconflictwhere", oc.Where)
	}
	if len(q.MergeActionList) > 0 {
		d.label(depth+1, "mergeactionlist")
		for _, a := range q.MergeActionList {
			d.line(depth+2, "MergeAction", fmt.Sprintf("matchkind=%d commandtype=%d override=%d", a.MatchKind, a.CommandType, a.Override), "")
			d.expr(depth+2, "qual", a.Qual)
			d.targets(depth+2, "targetlist", a.TargetList)
		}
	}
	d.expr(depth, "mergejoincondition", q.MergeJoinCondition)
	d.sortGroups(depth, "groupclause", q.GroupClause)
	d.expr(depth, "havingqual", q.HavingQual)
	if len(q.WindowClause) > 0 {
		d.label(depth+1, "windowclause")
		for _, wc := range q.WindowClause {
			d.line(depth+2, "WindowClause", f("name=%q refname=%q frameoptions=%d startinrangefunc=%d endinrangefunc=%d inrangecoll=%d inrangeasc=%t inrangenullsfirst=%t winref=%d copiedorder=%t",
				wc.Name, wc.RefName, wc.FrameOptions, wc.StartInRangeFunc, wc.EndInRangeFunc, wc.InRangeColl, wc.InRangeAsc, wc.InRangeNullsFirst, wc.WinRef, wc.CopiedOrder), "")
			d.sortGroups(depth+2, "partitionclause", wc.PartitionClause)
			d.sortGroups(depth+2, "orderclause", wc.OrderClause)
			d.expr(depth+2, "startoffset", wc.StartOffset)
			d.expr(depth+2, "endoffset", wc.EndOffset)
		}
	}
	d.sortGroups(depth, "distinctclause", q.DistinctClause)
	d.sortGroups(depth, "sortclause", q.SortClause)
	d.expr(depth, "limitoffset", q.LimitOffset)
	d.expr(depth, "limitcount", q.LimitCount)
	if len(q.RowMarks) > 0 {
		d.label(depth+1, "rowmarks")
		for _, rm := range q.RowMarks {
			d.line(depth+2, "RowMarkClause", f("rti=%d strength=%d waitpolicy=%d pusheddown=%t", rm.RTI, rm.Strength, rm.WaitPolicy, rm.PushedDown), "")
		}
	}
	if q.SetOperations != nil {
		d.label(depth+1, "setoperations")
		d.setOp(q.SetOperations, depth+2)
	}
}

func (d *dumper) rte(r *RangeTblEntry, depth int) {
	f := fmt.Sprintf
	shape := alias("alias", r.Alias) + alias("eref", r.Eref)
	shape = shape[1:]
	shape += f(" rtekind=%d", r.Kind)
	switch r.Kind {
	case RTERelation:
		shape += f(" relid=%d inh=%t relkind=%c", r.RelID, r.Inh, r.RelKind)
	case RTEJoin:
		shape += f(" jointype=%d joinmergedcols=%d joinleftcols=%v joinrightcols=%v", r.JoinType, r.JoinMergedCols, r.JoinLeftCols, r.JoinRightCols) +
			alias("join_using_alias", r.JoinUsingAlias)
	case RTEValues:
		shape += f(" coltypes=%v coltypmods=%v colcollations=%v", r.ColTypes, r.ColTypMods, r.ColCollations)
	case RTECTE:
		shape += f(" ctename=%q ctelevelsup=%d self_reference=%t coltypes=%v coltypmods=%v colcollations=%v",
			r.CTEName, r.CTELevelsUp, r.SelfReference, r.ColTypes, r.ColTypMods, r.ColCollations)

	case RTEFunction:
		shape += f(" funcordinality=%t", r.FuncOrdinality)
	}
	d.line(depth, "RangeTblEntry", shape+f(" lateral=%t infromcl=%t", r.Lateral, r.InFromCl), "")
	switch r.Kind {
	case RTESubquery:
		d.label(depth+1, "subquery")
		d.query(r.Subquery, depth+2)
	case RTEJoin:
		d.exprs(depth, "joinaliasvars", r.JoinAliasVars)
	case RTEValues:
		if len(r.ValuesLists) > 0 {
			d.label(depth+1, "values_lists")
			for _, row := range r.ValuesLists {
				d.label(depth+2, "list")
				d.list(row, depth+3)
			}
		}
	case RTEFunction:
		d.exprs(depth, "functions", r.Funcs)
	case RTEGroup:
		d.exprs(depth, "groupexprs", r.GroupExprs)
	}
}

func (d *dumper) fromExpr(fe *FromExpr, depth int) {
	d.line(depth, "FromExpr", "", "")
	if len(fe.FromList) > 0 {
		d.label(depth+1, "fromlist")
		for _, n := range fe.FromList {
			d.joinNode(n, depth+2)
		}
	}
	d.expr(depth, "quals", fe.Quals)
}

func (d *dumper) joinNode(n JoinNode, depth int) {
	switch n := n.(type) {
	case *RangeTblRef:
		d.line(depth, "RangeTblRef", fmt.Sprintf("rtindex=%d", n.RTIndex), "")
	case *JoinExpr:
		d.line(depth, "JoinExpr", fmt.Sprintf("jointype=%d isnatural=%t usingclause=%q rtindex=%d", n.JoinType, n.IsNatural, n.UsingClause, n.RTIndex)+
			alias("join_using_alias", n.JoinUsingAlias)+alias("alias", n.Alias), "")
		d.label(depth+1, "larg")
		d.joinNode(n.Larg, depth+2)
		d.label(depth+1, "rarg")
		d.joinNode(n.Rarg, depth+2)
		d.expr(depth, "quals", n.Quals)
	default:
		panic("analyze: DumpQuery: unrecognized join node type")
	}
}

func (d *dumper) setOp(n SetOpNode, depth int) {
	switch n := n.(type) {
	case *RangeTblRef:
		d.joinNode(n, depth)
	case *SetOperationStmt:
		d.line(depth, "SetOperationStmt", fmt.Sprintf("op=%d all=%t coltypes=%v coltypmods=%v colcollations=%v", n.Op, n.All, n.ColTypes, n.ColTypMods, n.ColCollations), "")
		d.label(depth+1, "larg")
		d.setOp(n.Larg, depth+2)
		d.label(depth+1, "rarg")
		d.setOp(n.Rarg, depth+2)
		d.sortGroups(depth, "groupclauses", n.GroupClauses)
	default:
		panic("analyze: DumpQuery: unrecognized set operation node type")
	}
}

// behavior writes an ON ERROR or ON EMPTY behavior under a label, unless it is nil.
func (d *dumper) behavior(depth int, label string, b *JsonBehavior) {
	if b == nil {
		return
	}
	d.label(depth+1, label)
	d.line(depth+2, "JsonBehavior", fmt.Sprintf("btype=%d coerce=%t", b.Type, b.Coerce), fmt.Sprintf("loc=%d", b.Loc))
	d.expr(depth+2, "expr", b.Expr)
}
