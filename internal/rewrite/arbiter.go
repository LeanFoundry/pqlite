package rewrite

import (
	"cmp"
	"context"
	"database/sql/driver"
	"io"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/LeanFoundry/pqlite/internal/analyze"
	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgfunc"
	"github.com/LeanFoundry/pqlite/internal/sqlitex"
)

// upsert is the ON CONFLICT clause of an INSERT as SQLite has it (plan WP2.6, Part G). alias is the name that DO UPDATE
// gives the target, which it reads as the existing row; clauses are the " ON CONFLICT ..." texts, one for each SQLite index
// that an arbiter has, for the INSERT to put after its source and before RETURNING, and replayClauses the same for the
// replay, whose -45 also keeps the old values of the columns old (Replay.Old). indexes are the unique indexes
// that the diagnosis of a failing row leaves out (R9). update says that the clause is DO UPDATE, which D5 checks, and
// updated is the Replay.Updated of it, which holds the first setArgs of the arguments that the clause emitted: the SET list's.
// probe is the clauses with which the INSERT finds the row that a conflicting one meets without changing it (-49), and
// conflict is updated for the WHERE of the clause too, which then holds all the arguments that the clause emitted.
type upsert struct {
	alias, clauses, replayClauses, updated string
	probe, conflict                        string
	indexes                                []uint32
	old                                    []int16
	update                                 bool
	setArgs                                int
}

// onConflict is the SQLite text of the ON CONFLICT clause of q, an INSERT of frame f into rel.
func (e *emitter) onConflict(q *analyze.Query, f *frame, rel *catalog.Class) (*upsert, error) {
	oc := q.OnConflict
	// A partition has the indexes of its tree.
	tree, err := e.treeRootClass(rel)
	if err != nil {
		return nil, err
	}
	named, tested, err := e.arbiterIndexes(q, tree)
	if err != nil {
		return nil, err
	}
	u := &upsert{indexes: tested, update: oc.Action == analyze.OnConflictUpdate}
	head, tail, keep := " DO NOTHING", "", ""
	if u.update {
		if head, tail, u.updated, u.conflict, u.setArgs, err = e.doUpdate(q, f, rel); err != nil {
			return nil, err
		}
		u.alias = " AS " + e.targetAlias(q, f)
		attrs, err := e.referencedColumns(rel, true)
		if err != nil {
			return nil, err
		}
		for _, a := range attrs {
			u.old = append(u.old, a.Num)
			keep += ", " + e.targetAlias(q, f) + "." + catalog.PhysColumn(rel, a)
		}
	}
	probe := ""
	if u.update {
		attrs, err := e.r.Cat.Attributes(e.ctx, rel.OID)
		if err != nil {
			return nil, err
		}
		if i := slices.IndexFunc(attrs, func(a *catalog.Attribute) bool { return !a.IsDropped && a.Generated == 0 }); i >= 0 {
			c := catalog.PhysColumn(rel, attrs[i])
			probe = " DO UPDATE SET " + c + " = " + c + " WHERE pgv(" + strconv.Itoa(pgfunc.HelperUpsertProbe) + ", " + e.targetAlias(q, f) + ".rowid)"
		}
	}
	if len(named) == 0 {
		u.clauses, u.replayClauses, u.probe = " ON CONFLICT"+head+tail, " ON CONFLICT"+head+keep+tail, " ON CONFLICT"+probe
		return u, nil
	}
	for _, ix := range named {
		if e.r.ConflictTargets == nil {
			return nil, pgerr.New(pgerr.InternalError, "the rewriter has no ConflictTargets")
		}
		targets, pred, err := e.r.ConflictTargets(e.ctx, ix, tree)
		if err != nil {
			return nil, err
		}
		for _, terms := range targets {
			target := " ON CONFLICT (" + strings.Join(terms, ", ") + ")" + pred
			u.clauses += target + head + tail
			u.replayClauses += target + head + keep + tail
			u.probe += target + probe
		}
	}
	return u, nil
}

// targetAlias is the name of the target of the INSERT q of frame f in the text of its statement.
func (e *emitter) targetAlias(q *analyze.Query, f *frame) string {
	return "r" + strconv.Itoa(f.id) + "_" + strconv.Itoa(q.ResultRelation)
}

// doUpdate is " DO UPDATE SET ... WHERE ..." for the clause of q, as head and tail with the arguments of -45 after the
// rowid left open between them (see upsert.replayClauses), and updated, the row that the clause makes as the statement
// that Replay.Updated is. The target is its alias, and EXCLUDED, the pseudo relation
// that the analyzer put after it in the range table, is the row that SQLite proposes for insertion. The WHERE starts
// with the check of D5, which PostgreSQL makes before it evaluates the WHERE (ExecOnConflictUpdate, nodeModifyTable.c:2740, 2787-2817):
// a row that the statement has changed is 21000, and the first update of a row is recorded.
// setArgs is the number of arguments that emitting the SET list added, which are the first of those of the clause.
// The SET list also assigns the columns of a NOT VALID CHECK that it leaves alone, as an UPDATE does (R10).
// A sub-select over the target would see the rows that the statement has changed, where PostgreSQL's sees them as the
// statement found them (R20), and is 0A000.
func (e *emitter) doUpdate(q *analyze.Query, f *frame, rel *catalog.Class) (head, tail, updated, conflict string, setArgs int, err error) {
	oc := q.OnConflict
	cols, exprs, err := e.setTargets(oc.Set, rel, q.ResultRelation)
	if err != nil {
		return "", "", "", "", 0, err
	}
	all := append(slices.Clone(exprs), oc.Where)
	if slices.ContainsFunc(all, func(x analyze.Expr) bool { return x != nil && exprReads(x, rel.OID, e.scope()) }) {
		return "", "", "", "", 0, unsupported("a sub-select over the target table in ON CONFLICT DO UPDATE")
	}
	attrs, err := e.r.Cat.Attributes(e.ctx, rel.OID)
	if err != nil {
		return "", "", "", "", 0, err
	}
	e.subst = make(map[varKey]string, len(attrs))
	defer func() { e.subst = nil }()
	for _, a := range attrs {
		if !a.IsDropped {
			e.subst[varKey{f, oc.ExclRelIndex, a.Num}] = "excluded." + catalog.PhysColumn(rel, a)
		}
	}
	xs, err := e.exprs(exprs)
	if err != nil {
		return "", "", "", "", 0, err
	}
	setArgs = len(e.args)
	alias := e.targetAlias(q, f)
	sets := make([]string, len(cols))
	assigned := map[int16]bool{}
	for i, a := range cols {
		sets[i] = catalog.PhysColumn(rel, a) + " = " + xs[i]
		assigned[a.Num] = true
	}
	unchecked, err := e.uncheckedSets(rel, assigned, alias)
	if err != nil {
		return "", "", "", "", 0, err
	}
	sets = append(sets, unchecked...)
	where := "1"
	if oc.Where != nil {
		if where, err = e.expr(oc.Where); err != nil {
			return "", "", "", "", 0, err
		}
	}
	var names, vals []string
	for _, a := range attrs {
		if a.IsDropped || a.Generated != 0 {
			continue
		}
		c := catalog.PhysColumn(rel, a)
		v := alias + "." + c
		if i := slices.IndexFunc(cols, func(x *catalog.Attribute) bool { return x.Num == a.Num }); i >= 0 {
			v = xs[i]
		}
		names, vals = append(names, c), append(vals, v)
	}
	tx := "temp." + e.tempName("x")
	updated = "INSERT OR REPLACE INTO " + tx + " (rowid, " + strings.Join(names, ", ") + ") SELECT 1, " + strings.Join(vals, ", ") +
		" FROM " + tx + " AS excluded CROSS JOIN " + catalog.PhysTable(rel) + " AS " + alias + " ON " + alias + ".rowid = ?1"
	conflict = updated
	if oc.Where != nil {
		conflict += " WHERE (" + where + ")"
	}
	row := alias + ".rowid"
	moved, err := e.upsertMove(q, f, rel, cols, xs)
	if err != nil {
		return "", "", "", "", 0, err
	}
	head = " DO UPDATE SET " + strings.Join(sets, ", ") + " WHERE CASE WHEN pgv(" + strconv.Itoa(pgfunc.HelperUpsertCheck) + ", " + row +
		") THEN 0 WHEN (" + where + ") THEN " + moved.before + "pgv(" + strconv.Itoa(pgfunc.HelperUpsertMark) + ", " + row
	return head, ")" + moved.after + " ELSE 0 END", updated, conflict, setArgs, nil
}

// upsertGuard is the text around the check of the Mark of a DO UPDATE: before it and after it.
type upsertGuard struct{ before, after string }

// upsertMove is the check of a DO UPDATE of a partitioned table whose SET list assigns a column of the partition key
// of any level: the row stays where it is if the partition that holds it with the new values is the one that holds
// it now, and otherwise PostgreSQL refuses the statement (ExecCrossPartitionUpdate, nodeModifyTable.c:1971). The
// partition is tableoid as the CASE over the bounds works it out, so the check is exact. A key assigned a volatile
// expression is 0A000, as that expression would run twice.
func (e *emitter) upsertMove(q *analyze.Query, f *frame, rel *catalog.Class, cols []*catalog.Attribute, xs []string) (upsertGuard, error) {
	if rel.Kind != 'p' {
		return upsertGuard{}, nil
	}
	keys, err := e.r.Cat.KeyAttrsBelow(e.ctx, rel.OID)
	if err != nil {
		return upsertGuard{}, err
	}
	rt := q.ResultRelation
	var assigned []int
	for i, a := range cols {
		if slices.Contains(keys, a.Num) {
			assigned = append(assigned, i)
		}
	}
	if len(assigned) == 0 {
		return upsertGuard{}, nil
	}
	oc := q.OnConflict
	for _, i := range assigned {
		for _, t := range oc.Set {
			if t.ResNo == cols[i].Num && isVolatile(t.Expr) {
				return upsertGuard{}, unsupported("a volatile expression for a partition key column in ON CONFLICT DO UPDATE")
			}
		}
	}
	v := &analyze.Var{RT: rt}
	was, err := e.partitionOID(f, v, rel)
	if err != nil {
		return upsertGuard{}, err
	}
	for _, i := range assigned {
		e.subst[varKey{f, rt, cols[i].Num}] = "(" + xs[i] + ")"
	}
	now, err := e.partitionOID(f, v, rel)
	for _, i := range assigned {
		delete(e.subst, varKey{f, rt, cols[i].Num})
	}
	if err != nil {
		return upsertGuard{}, err
	}
	return upsertGuard{
		before: "CASE WHEN (" + was + ") IS (" + now + ") THEN ",
		after:  " ELSE pgv(" + strconv.Itoa(pgfunc.HelperUpsertMoved) + ") END",
	}, nil
}

// arbiterIndexes is infer_arbiter_indexes (plancat.c:713) for the clause of q on rel: the unique indexes that its
// inference clause or constraint names, named, which can be none, and tested, the unique indexes that PostgreSQL's
// executor tests for a conflict and so leaves out of the diagnosis of a failing row: the named ones, or all of them
// for DO NOTHING without a target (ExecInsert, nodeModifyTable.c:1136, ExecCheckIndexConstraints, execIndexing.c:544). The
// executor refuses a deferrable one among them (execIndexing.c:607). A partial index is named if the
// predicate of the clause has each conjunct of the index's predicate; PostgreSQL's predicate_implied_by proves more.
// An operator class cannot be named (the analyzer refuses it).
func (e *emitter) arbiterIndexes(q *analyze.Query, rel *catalog.Class) (named []*catalog.Index, tested []uint32, err error) {
	oc := q.OnConflict
	all, err := e.r.Cat.IndexesOf(e.ctx, rel.OID)
	if err != nil {
		return nil, nil, err
	}
	all = slices.Clone(all)
	slices.SortFunc(all, func(a, b *catalog.Index) int { return cmp.Compare(a.IndexRelID, b.IndexRelID) })
	deferrable := pgerr.New(pgerr.FeatureNotSupported, "ON CONFLICT does not support deferrable unique constraints/exclusion constraints as arbiters")
	if len(oc.ArbiterElems) == 0 && oc.Constraint == 0 {
		for _, ix := range all {
			if ix.Unique && ix.Ready {
				if !ix.Immediate {
					return nil, nil, deferrable
				}
				tested = append(tested, ix.IndexRelID)
			}
		}
		return nil, tested, nil
	}

	// Plain Vars are the attributes to match, the other elements the expressions.
	attrs := map[int16]bool{}
	var elemExprs []analyze.Expr
	for _, ie := range oc.ArbiterElems {
		v, ok := ie.Expr.(*analyze.Var)
		switch {
		case !ok:
			elemExprs = append(elemExprs, ie.Expr)
		case v.Att == 0:
			return nil, nil, unsupported("whole row unique index inference specifications")
		default:
			attrs[v.Att] = true
		}
	}
	var viaConstraint uint32
	if oc.Constraint != 0 {
		cons, err := e.r.Cat.ConstraintsOf(e.ctx, rel.OID)
		if err != nil {
			return nil, nil, err
		}
		// Only a primary key, unique or exclusion constraint has an index (get_constraint_index, lsyscache.c).
		if i := slices.IndexFunc(cons, func(c *catalog.Constraint) bool { return c.OID == oc.Constraint }); i >= 0 && strings.ContainsRune("pux", rune(cons[i].Type)) {
			viaConstraint = cons[i].IndID
		}
		if viaConstraint == 0 {
			return nil, nil, pgerr.New(pgerr.WrongObjectType, "constraint in ON CONFLICT clause has no associated index")
		}
	}
	for _, ix := range all {
		if !ix.Valid {
			continue
		}
		if viaConstraint != 0 {
			if ix.IndexRelID != viaConstraint {
				continue
			}
			if ix.Exclusion && oc.Action == analyze.OnConflictUpdate {
				return nil, nil, pgerr.New(pgerr.WrongObjectType, "ON CONFLICT DO UPDATE not supported with exclusion constraints")
			}
			named = []*catalog.Index{ix}
			break
		}
		if !ix.Unique || ix.Exclusion {
			continue
		}
		match, err := e.inferred(oc, ix, attrs, elemExprs)
		if err != nil {
			return nil, nil, err
		}
		if match {
			named = append(named, ix)
		}
	}
	if len(named) == 0 {
		return nil, nil, pgerr.New(pgerr.InvalidColumnReference, "there is no unique or exclusion constraint matching the ON CONFLICT specification")
	}
	for _, ix := range named {
		if !ix.Immediate {
			return nil, nil, deferrable
		}
		tested = append(tested, ix.IndexRelID)
	}
	return named, tested, nil
}

// inferred says that the inference clause of oc, which has the plain attributes attrs and the expressions elemExprs,
// matches the unique index ix: the same attributes, each element in the index with the clause's collation if it names
// one (infer_collation_opclass_match, plancat.c:993), every expression of the index in the clause, and the index
// predicate implied by the clause's.
func (e *emitter) inferred(oc *analyze.OnConflictExpr, ix *catalog.Index, attrs map[int16]bool, elemExprs []analyze.Expr) (bool, error) {
	indexed := map[int16]bool{}
	for _, n := range ix.Key[:ix.NKeyAtts] {
		if n != 0 {
			indexed[n] = true
		}
	}
	if !maps.Equal(indexed, attrs) {
		return false, nil
	}
	idxExprs, err := e.storedExprs(ix)
	if err != nil {
		return false, err
	}
	for _, ie := range oc.ArbiterElems {
		if !collationMatches(ie, ix, idxExprs) {
			return false, nil
		}
		if _, plain := ie.Expr.(*analyze.Var); plain || ie.Collation != 0 || slices.ContainsFunc(idxExprs, func(x analyze.Expr) bool { return analyze.ExprEqual(ie.Expr, x) }) {
			continue
		}
		return false, nil
	}
	for _, x := range idxExprs {
		if !slices.ContainsFunc(elemExprs, func(y analyze.Expr) bool { return analyze.ExprEqual(x, y) }) {
			return false, nil
		}
	}
	if ix.Pred == "" {
		return true, nil
	}
	pred, err := e.storedPred(ix)
	if err != nil {
		return false, err
	}
	have := conjuncts(oc.ArbiterWhere)
	for _, p := range conjuncts(pred) {
		if !slices.ContainsFunc(have, func(x analyze.Expr) bool { return analyze.ExprEqual(p, x) }) {
			return false, nil
		}
	}
	return true, nil
}

// collationMatches is infer_collation_opclass_match for an element that names a collation, and true for one that does not.
func collationMatches(ie *analyze.InferenceElem, ix *catalog.Index, idxExprs []analyze.Expr) bool {
	if ie.Collation == 0 {
		return true
	}
	plain := 0
	for n, att := range ix.Key {
		if att != 0 {
			plain++
		}
		if n >= len(ix.Collation) || ix.Collation[n] != ie.Collation {
			continue
		}
		if v, ok := ie.Expr.(*analyze.Var); ok {
			if v.Att == att {
				return true
			}
		} else if att == 0 && n-plain < len(idxExprs) && analyze.ExprEqual(ie.Expr, idxExprs[n-plain]) {
			return true
		}
	}
	return false
}

// storedExprs are the expressions of the index ix, folded as the clause's are.
func (e *emitter) storedExprs(ix *catalog.Index) ([]analyze.Expr, error) {
	if ix.Exprs == "" {
		return nil, nil
	}
	xs, err := analyze.UnmarshalExprs(ix.Exprs)
	if err != nil {
		return nil, err
	}
	for i, x := range xs {
		if xs[i], err = e.foldStored(x); err != nil {
			return nil, err
		}
	}
	return xs, nil
}

// storedPred is the predicate of the index ix, folded as the clause's is.
func (e *emitter) storedPred(ix *catalog.Index) (analyze.Expr, error) {
	n, err := analyze.UnmarshalNode(ix.Pred)
	if err != nil {
		return nil, err
	}
	x, ok := n.(analyze.Expr)
	if !ok {
		return nil, pgerr.New(pgerr.InternalError, "indpred of index %d is a %T", ix.IndexRelID, n)
	}
	return e.foldStored(x)
}

// foldStored is eval_const_expressions for an expression of the catalog, which is stored as the analyzer left it.
func (e *emitter) foldStored(x analyze.Expr) (analyze.Expr, error) {
	if e.r.Fold == nil {
		return x, nil
	}
	return e.r.Fold(e.ctx, x)
}

// conjuncts are the operands of the AND that x is, or x.
func conjuncts(x analyze.Expr) []analyze.Expr {
	if b, ok := x.(*analyze.BoolExpr); ok && b.Op == analyze.AndExpr {
		var xs []analyze.Expr
		for _, a := range b.Args {
			xs = append(xs, conjuncts(a)...)
		}
		return xs
	}
	if x == nil {
		return nil
	}
	return []analyze.Expr{x}
}

// StartUpsert begins the check of D5 for a statement that runs on conn and has fn as its function context: the mark is
// the greatest rowid of the table, so that a row that the statement inserts has a rowid above it. The step of an INSERT
// ... ON CONFLICT DO UPDATE that does it is startUpsert, and dml.Replay calls it for the replay.
func StartUpsert(ctx context.Context, conn *sqlitex.Conn, fn *pgfunc.Ctx, table string) error {
	rows, err := conn.Query(ctx, "SELECT coalesce(max(rowid), 0) FROM "+table)
	if err != nil {
		return err
	}
	defer rows.Close()
	row := make([]driver.Value, 1)
	if err := rows.Next(row); err != nil && err != io.EOF {
		return err
	}
	mark, _ := row[0].(int64)
	fn.StartUpsert(mark)
	return nil
}

// startUpsert is the step of an INSERT into the table of rel that runs StartUpsert.
func startUpsert(rel *catalog.Class) GoStep {
	table := catalog.PhysTable(rel)
	return GoStep{Run: func(x *ExecCtx) error { return StartUpsert(x.Ctx, x.Conn, x.Fn, table) }}
}
