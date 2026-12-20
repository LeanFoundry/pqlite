package ddl

import (
	"cmp"
	"context"
	"slices"

	"github.com/LeanFoundry/pqlite/internal/analyze"
	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
)

// refWalker is find_expr_references_context (dependency.c:139-143): the references found so far, and
// the range tables that the Vars at each level of a query resolve in, the innermost last.
type refWalker struct {
	ctx     context.Context
	cat     *catalog.Snapshot
	rtables [][]*analyze.RangeTblEntry
	addrs   []catalog.ObjectAddress
	// tempScan makes the walk look for the relations of range tables only, in rels: the constants that
	// name an object are not examined (isQueryUsingTempRelation, parse_relation.c:3962).
	tempScan bool
	rels     []uint32
}

// exprRefs is find_expr_references_walker (dependency.c:1891): the objects that e refers to, in the
// order of the walk and with duplicates; dedupRefs sorts them. A Var of level 0 names a column of
// the relation rel, which is range table entry 1; rel 0 means there is no range table, as in
// recordDependencyOnExpr with no rtable. A node that the walker does not know is an error, as
// expression_tree_walker's is. cat is for the OID-alias constants, which count only when their object
// exists.
func exprRefs(ctx context.Context, cat *catalog.Snapshot, e analyze.Expr, rel uint32) ([]catalog.ObjectAddress, error) {
	w := &refWalker{ctx: ctx, cat: cat}
	var rt []*analyze.RangeTblEntry
	if rel != 0 {
		rt = []*analyze.RangeTblEntry{{Kind: analyze.RTERelation, RelID: rel}}
	}
	w.rtables = [][]*analyze.RangeTblEntry{rt}
	if err := w.expr(e); err != nil {
		return nil, err
	}
	return w.addrs, nil
}

func (w *refWalker) add(class, oid uint32, sub int32) {
	w.addrs = append(w.addrs, catalog.ObjectAddress{ClassID: class, ObjectID: oid, SubID: sub})
}

// coll adds a collation other than the default, which is pinned and common enough to skip here.
func (w *refWalker) coll(oid uint32) {
	if oid != 0 && oid != pgoid.DEFAULT_COLLATION_OID {
		w.add(collationRelationID, oid, 0)
	}
}

func (w *refWalker) list(l []analyze.Expr) error {
	for _, e := range l {
		if err := w.expr(e); err != nil {
			return err
		}
	}
	return nil
}

func (w *refWalker) sortGroup(l []*analyze.SortGroupClause) {
	for _, sgc := range l {
		w.add(operatorRelationID, sgc.EqOp, 0)
		if sgc.SortOp != 0 {
			w.add(operatorRelationID, sgc.SortOp, 0)
		}
	}
}

func (w *refWalker) expr(e analyze.Expr) error {
	switch e := e.(type) {
	case nil:
	case *analyze.Var:
		if e.LevelsUp >= len(w.rtables) {
			return pgerr.New(pgerr.InternalError, "invalid varlevelsup %d", e.LevelsUp)
		}
		rtable := w.rtables[len(w.rtables)-1-e.LevelsUp]
		if e.RT <= 0 || e.RT > len(rtable) {
			return pgerr.New(pgerr.InternalError, "invalid varno %d", e.RT)
		}
		// A whole-row Var references no column. Only a plain relation has columns to reference: a
		// join alias Var is a merged USING column whose inputs the join quals reference.
		if rte := rtable[e.RT-1]; e.Att != 0 && rte.Kind == analyze.RTERelation {
			w.add(relationRelationID, rte.RelID, int32(e.Att))
		}
	case *analyze.Const:
		w.add(typeRelationID, e.Type, 0)
		w.coll(e.Coll)
		if !e.IsNull {
			return w.aliasConst(e)
		}
	case *analyze.Param:
		w.add(typeRelationID, e.Type, 0)
		w.coll(e.Coll)
	case *analyze.FuncExpr:
		w.add(procedureRelationID, e.FuncID, 0)
		return w.list(e.Args)
	case *analyze.OpExpr:
		w.add(operatorRelationID, e.OpNo, 0)
		return w.list(e.Args)
	case *analyze.DistinctExpr:
		w.add(operatorRelationID, e.OpNo, 0)
		return w.list(e.Args)
	case *analyze.NullIfExpr:
		w.add(operatorRelationID, e.OpNo, 0)
		return w.list(e.Args)
	case *analyze.ScalarArrayOpExpr:
		w.add(operatorRelationID, e.OpNo, 0)
		return w.list(e.Args)
	case *analyze.Aggref:
		w.add(procedureRelationID, e.FnOID, 0)
		if err := w.list(e.DirectArgs); err != nil {
			return err
		}
		for _, te := range e.Args {
			if err := w.expr(te.Expr); err != nil {
				return err
			}
		}
		w.sortGroup(e.Order)
		w.sortGroup(e.Distinct)
		return w.expr(e.Filter)
	case *analyze.WindowFunc:
		w.add(procedureRelationID, e.FnOID, 0)
		if err := w.list(e.Args); err != nil {
			return err
		}
		return w.expr(e.Filter)
	case *analyze.RelabelType:
		// No function stands for the coercion, so the type is a reference of its own.
		w.add(typeRelationID, e.ResultType, 0)
		w.coll(e.Coll)
		return w.expr(e.Arg)
	case *analyze.CoerceViaIO:
		w.add(typeRelationID, e.ResultType, 0)
		w.coll(e.Coll)
		return w.expr(e.Arg)
	case *analyze.SubscriptingRef:
		// The container provides the dependency on its type, and that on the type of its elements; the
		// result type is recorded when it is neither (dependency.c:2119).
		if e.ResultType != e.ContainerType && e.ResultType != e.ElemType {
			w.add(typeRelationID, e.ResultType, 0)
		}
		w.coll(e.Coll)
		if err := w.list(e.Upper); err != nil {
			return err
		}
		if err := w.list(e.Lower); err != nil {
			return err
		}
		return w.expr(e.Container)
	case *analyze.ArrayCoerceExpr:
		// As for the coercion above, the type is a reference of its own; the conversion of the
		// elements is walked with the argument.
		w.add(typeRelationID, e.ResultType, 0)
		w.coll(e.Coll)
		return w.list([]analyze.Expr{e.Arg, e.ElemExpr})
	case *analyze.CoerceToDomain:
		// A domain is a type that others refer to (dependency.c:2096).
		w.add(typeRelationID, e.ResultType, 0)
		w.coll(e.Coll)
		return w.expr(e.Arg)
	case *analyze.CoerceToDomainValue:
		// Its type is the base type of the domain, which the domain refers to.
	case *analyze.CollateExpr:
		w.add(collationRelationID, e.CollOID, 0)
		return w.expr(e.Arg)
	case *analyze.ArrayExpr:
		return w.list(e.Elems)
	case *analyze.BoolExpr:
		return w.list(e.Args)
	case *analyze.CaseExpr:
		if err := w.expr(e.Arg); err != nil {
			return err
		}
		for _, when := range e.Whens {
			if err := w.list([]analyze.Expr{when.Cond, when.Result}); err != nil {
				return err
			}
		}
		return w.expr(e.Default)
	case *analyze.CoalesceExpr:
		return w.list(e.Args)
	case *analyze.MinMaxExpr:
		return w.list(e.Args)
	case *analyze.RowExpr:
		// Neither is stored yet (the encoder refuses them), so the walk only has to reach the references of the arguments.
		return w.list(e.Args)
	case *analyze.FieldSelect:
		return w.expr(e.Arg)
	case *analyze.GroupingFunc:
		return w.list(e.Args)
	case *analyze.NullTest:
		return w.expr(e.Arg)
	case *analyze.BooleanTest:
		return w.expr(e.Arg)
	case *analyze.JsonValueExpr:
		return w.list([]analyze.Expr{e.Raw, e.Formatted})
	case *analyze.JsonConstructorExpr:
		// Its references are those of its parts: dependency.c has no case of its own for it.
		if err := w.list(e.Args); err != nil {
			return err
		}
		if err := w.expr(e.Func); err != nil {
			return err
		}
		return w.expr(e.Coercion)
	case *analyze.JsonIsPredicate:
		return w.expr(e.Expr)
	case *analyze.JsonExpr:
		// As for the constructor, the references are those of its parts, the behaviors' values included.
		if err := w.list([]analyze.Expr{e.Formatted, e.PathSpec}); err != nil {
			return err
		}
		if err := w.list(e.PassingValues); err != nil {
			return err
		}
		for _, b := range []*analyze.JsonBehavior{e.OnEmpty, e.OnError} {
			if b != nil {
				if err := w.expr(b.Expr); err != nil {
					return err
				}
			}
		}
		return nil
	case *analyze.CaseTestExpr, *analyze.SQLValueFunction, *analyze.SetToDefault, *analyze.MergeSupportFunc:
		// A leaf with no reference: its type is a pinned one or comes from another node.
	case *analyze.SubLink:
		if err := w.expr(e.TestExpr); err != nil {
			return err
		}
		return w.query(e.Subselect)
	default:
		return pgerr.New(pgerr.InternalError, "unrecognized node type: %T", e)
	}
	return nil
}

// aliasConst adds the object that a non-NULL OID-alias constant points at, when it exists
// (dependency.c:1976). pg_ts_config and pg_ts_dict exist in pqlite, but their only rows are bootstrap
// ones and pinned, so a reference to one records nothing.
func (w *refWalker) aliasConst(c *analyze.Const) error {
	if w.tempScan {
		return nil
	}
	var class uint32
	var exists func(oid uint32) (bool, error)
	switch c.Type {
	case pgoid.REGPROCOID, pgoid.REGPROCEDUREOID:
		class, exists = procedureRelationID, func(oid uint32) (bool, error) {
			p, err := w.cat.Proc(w.ctx, oid)
			return p != nil, err
		}
	case pgoid.REGOPEROID, pgoid.REGOPERATOROID:
		class, exists = operatorRelationID, func(oid uint32) (bool, error) {
			o, err := w.cat.Operator(w.ctx, oid)
			return o != nil, err
		}
	case pgoid.REGCLASSOID:
		class, exists = relationRelationID, func(oid uint32) (bool, error) {
			r, err := w.cat.Class(w.ctx, oid)
			return r != nil, err
		}
	case pgoid.REGTYPEOID:
		class, exists = typeRelationID, func(oid uint32) (bool, error) {
			t, err := w.cat.Type(w.ctx, oid)
			return t != nil, err
		}
	case pgoid.REGCOLLATIONOID:
		class, exists = collationRelationID, func(oid uint32) (bool, error) {
			r, err := w.cat.Collation(w.ctx, oid)
			return r != nil, err
		}
	case pgoid.REGNAMESPACEOID:
		class, exists = namespaceRelationID, func(oid uint32) (bool, error) {
			n, err := w.cat.Namespace(w.ctx, oid)
			return n != nil, err
		}
	case pgoid.REGROLEOID:
		// Dependencies on roles are shared among databases, so PostgreSQL refuses them here.
		return pgerr.New(pgerr.FeatureNotSupported, "constant of the type %s cannot be used here", "regrole")
	default:
		return nil
	}
	oid, ok := c.Val.(int64)
	if !ok {
		return pgerr.New(pgerr.InternalError, "constant of type %d holds %T, want an OID", c.Type, c.Val)
	}
	found, err := exists(uint32(oid))
	if found {
		w.add(class, uint32(oid), 0)
	}
	return err
}

// query is the Query case of the walker (dependency.c:2329) with query_tree_walker's flags
// QTW_IGNORE_JOINALIASES and QTW_EXAMINE_SORTGROUP (nodeFuncs.c:2694); the node kinds that pqlite's
// Query lacks (WITH, ON CONFLICT) have no step.
func (w *refWalker) query(q *analyze.Query) error {
	for _, rte := range q.RTable {
		switch rte.Kind {
		case analyze.RTERelation:
			w.add(relationRelationID, rte.RelID, 0)
			w.rels = append(w.rels, rte.RelID)
		case analyze.RTEJoin:
			// Only a merged USING column can hold a type-coercion function; its inputs are in the join
			// quals.
			w.rtables = append(w.rtables, q.RTable)
			for _, v := range rte.JoinAliasVars[:rte.JoinMergedCols] {
				if _, isVar := v.(*analyze.Var); !isVar {
					if err := w.expr(v); err != nil {
						return err
					}
				}
			}
			w.rtables = w.rtables[:len(w.rtables)-1]
		}
	}
	// A column of the target list of an INSERT or UPDATE is a reference of its own: the walk below has
	// no context to name it.
	if q.CommandType == analyze.CmdInsert || q.CommandType == analyze.CmdUpdate {
		if q.ResultRelation <= 0 || q.ResultRelation > len(q.RTable) {
			return pgerr.New(pgerr.InternalError, "invalid resultRelation %d", q.ResultRelation)
		}
		if rte := q.RTable[q.ResultRelation-1]; rte.Kind == analyze.RTERelation {
			for _, te := range q.TargetList {
				if !te.ResJunk {
					w.add(relationRelationID, rte.RelID, int32(te.ResNo))
				}
			}
		}
	}

	w.rtables = append(w.rtables, q.RTable)
	defer func() { w.rtables = w.rtables[:len(w.rtables)-1] }()
	for _, l := range [][]*analyze.TargetEntry{q.TargetList, q.ReturningList} {
		for _, te := range l {
			if err := w.expr(te.Expr); err != nil {
				return err
			}
		}
	}
	for _, a := range q.MergeActionList {
		if err := w.expr(a.Qual); err != nil {
			return err
		}
		for _, te := range a.TargetList {
			if err := w.expr(te.Expr); err != nil {
				return err
			}
		}
	}
	if err := w.expr(q.MergeJoinCondition); err != nil {
		return err
	}
	if q.JoinTree != nil {
		for _, n := range q.JoinTree.FromList {
			if err := w.join(n); err != nil {
				return err
			}
		}
		if err := w.expr(q.JoinTree.Quals); err != nil {
			return err
		}
	}
	if err := w.setOp(q.SetOperations); err != nil {
		return err
	}
	if err := w.list([]analyze.Expr{q.HavingQual, q.LimitOffset, q.LimitCount}); err != nil {
		return err
	}
	w.sortGroup(q.GroupClause)
	for _, wc := range q.WindowClause {
		for _, fn := range []uint32{wc.StartInRangeFunc, wc.EndInRangeFunc} {
			if fn != 0 {
				w.add(procedureRelationID, fn, 0)
			}
		}
		w.coll(wc.InRangeColl)
		w.sortGroup(wc.PartitionClause)
		w.sortGroup(wc.OrderClause)
		if err := w.list([]analyze.Expr{wc.StartOffset, wc.EndOffset}); err != nil {
			return err
		}
	}
	w.sortGroup(q.SortClause)
	w.sortGroup(q.DistinctClause)
	for _, rte := range q.RTable {
		var err error
		switch rte.Kind {
		case analyze.RTERelation, analyze.RTEJoin:
		case analyze.RTESubquery:
			err = w.query(rte.Subquery)
		case analyze.RTEValues:
			for _, row := range rte.ValuesLists {
				if err = w.list(row); err != nil {
					break
				}
			}
		case analyze.RTEFunction:
			err = w.list(rte.Funcs)
		case analyze.RTEGroup:
			err = w.list(rte.GroupExprs)
		default:
			err = pgerr.New(pgerr.InternalError, "unrecognized range table entry kind: %d", rte.Kind)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (w *refWalker) join(n analyze.JoinNode) error {
	switch n := n.(type) {
	case *analyze.RangeTblRef:
	case *analyze.JoinExpr:
		if err := w.join(n.Larg); err != nil {
			return err
		}
		if err := w.join(n.Rarg); err != nil {
			return err
		}
		return w.expr(n.Quals)
	default:
		return pgerr.New(pgerr.InternalError, "unrecognized node type: %T", n)
	}
	return nil
}

// setOp is the SetOperationStmt case: the operators of its grouping, then its inputs.
func (w *refWalker) setOp(n analyze.SetOpNode) error {
	switch n := n.(type) {
	case nil, *analyze.RangeTblRef:
	case *analyze.SetOperationStmt:
		w.sortGroup(n.GroupClauses)
		if err := w.setOp(n.Larg); err != nil {
			return err
		}
		return w.setOp(n.Rarg)
	default:
		return pgerr.New(pgerr.InternalError, "unrecognized node type: %T", n)
	}
	return nil
}

// dedupRefs is eliminate_duplicate_dependencies (dependency.c:2651) with object_address_comparator:
// it sorts addrs by OID descending, then catalog, then column as an unsigned number, and drops each
// duplicate. A reference to a whole object gives way to the first one to a part of it. It reorders
// addrs and returns a prefix of it.
func dedupRefs(addrs []catalog.ObjectAddress) []catalog.ObjectAddress {
	if len(addrs) <= 1 {
		return addrs
	}
	slices.SortFunc(addrs, func(a, b catalog.ObjectAddress) int {
		return cmp.Or(cmp.Compare(b.ObjectID, a.ObjectID), cmp.Compare(a.ClassID, b.ClassID), cmp.Compare(uint32(a.SubID), uint32(b.SubID)))
	})
	out := addrs[:1]
	for _, o := range addrs[1:] {
		prior := &out[len(out)-1]
		if prior.ClassID == o.ClassID && prior.ObjectID == o.ObjectID {
			if prior.SubID == o.SubID {
				continue
			}
			if prior.SubID == 0 {
				prior.SubID = o.SubID
				continue
			}
		}
		out = append(out, o)
	}
	return out
}

// recordOnExpr is recordDependencyOnExpr (dependency.c:1591) for an expression with no Var of level
// 0: it records depender's dependency of kind behavior on everything that e refers to. A pinned
// object gets no row.
func recordOnExpr(ctx context.Context, tx *catalog.Tx, depender catalog.ObjectAddress, e analyze.Expr, behavior catalog.DepType) error {
	refs, err := exprRefs(ctx, tx.Snapshot, e, 0)
	if err != nil {
		return err
	}
	return tx.RecordDependencies(ctx, depender, behavior, dedupRefs(refs)...)
}

// recordOnTriggerWhen is recordDependencyOnExpr (dependency.c:1591) for the WHEN condition e of a trigger: its Vars
// are those of OLD and NEW, range table entries 1 and 2, both of the relation relid. It records depender's normal
// dependency on everything that e refers to.
func recordOnTriggerWhen(ctx context.Context, tx *catalog.Tx, depender catalog.ObjectAddress, e analyze.Expr, relid uint32) error {
	w := &refWalker{ctx: ctx, cat: tx.Snapshot}
	rte := &analyze.RangeTblEntry{Kind: analyze.RTERelation, RelID: relid}
	w.rtables = [][]*analyze.RangeTblEntry{{rte, rte}}
	if err := w.expr(e); err != nil {
		return err
	}
	return tx.RecordDependencies(ctx, depender, catalog.DepNormal, dedupRefs(w.addrs)...)
}

// recordOnQuery is recordDependencyOnExpr (dependency.c:1591) for a Query, the stored query of a rule:
// it records depender's dependency of kind behavior on every relation, column, function, operator and
// type that q uses. A pinned object gets no row.
func recordOnQuery(ctx context.Context, tx *catalog.Tx, depender catalog.ObjectAddress, q *analyze.Query, behavior catalog.DepType) error {
	w := &refWalker{ctx: ctx, cat: tx.Snapshot}
	if err := w.query(q); err != nil {
		return err
	}
	return tx.RecordDependencies(ctx, depender, behavior, dedupRefs(w.addrs)...)
}

// recordOnSingleRelExpr is recordDependencyOnSingleRelExpr (dependency.c:1634): es, one expression or
// the list of index expressions (index.c:1205), have Vars of the relation relid only, as range table
// entry 1. The type of each result is a reference too (dependency.c:1658-1669), and the duplicates
// are removed once across all of them. A reference to relid itself, which is to one of its columns,
// has the behavior selfBehavior instead of behavior; with reverseSelf it is recorded the other way
// round, the column depending on depender. The references to the relation come first. A whole-row
// Var gives no row: a caller that needs a dependency on the whole relation records it itself. An
// empty list records nothing.
func recordOnSingleRelExpr(ctx context.Context, tx *catalog.Tx, depender catalog.ObjectAddress, es []analyze.Expr, relid uint32,
	behavior, selfBehavior catalog.DepType, reverseSelf bool) error {
	if len(es) == 0 {
		return nil
	}
	var refs []catalog.ObjectAddress
	for _, e := range es {
		r, err := exprRefs(ctx, tx.Snapshot, e, relid)
		if err != nil {
			return err
		}
		refs = append(refs, r...)
	}
	for _, e := range es {
		refs = append(refs, catalog.ObjectAddress{ClassID: typeRelationID, ObjectID: analyze.ExprType(e)})
	}
	refs = dedupRefs(refs)
	var err error
	if (behavior != selfBehavior || reverseSelf) && len(refs) > 0 {
		var self []catalog.ObjectAddress
		others := refs[:0]
		for _, r := range refs {
			if r.ClassID == relationRelationID && r.ObjectID == relid {
				self = append(self, r)
			} else {
				others = append(others, r)
			}
		}
		refs = others
		if !reverseSelf {
			err = tx.RecordDependencies(ctx, depender, selfBehavior, self...)
		} else {
			for _, s := range self {
				if err = tx.RecordDependencies(ctx, s, selfBehavior, depender); err != nil {
					break
				}
			}
		}
		if err != nil {
			return err
		}
	}
	return tx.RecordDependencies(ctx, depender, behavior, refs...)
}
