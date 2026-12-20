package rewrite

import (
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/LeanFoundry/pqlite/internal/analyze"
	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// withClause is the WITH of the SQLite text of the SELECT, VALUES or set operation q, whose frame is f: each of its
// WITH items that is referenced is a SQLite common table expression pqlite_c<n>, numbered in the statement, and the
// frame remembers the name. The text is "" when q has none. An unreferenced item is not evaluated, as in
// PostgreSQL (SS_process_ctes, subselect.c:909).
//
// SQLite inlines a common table expression into its one user, as PostgreSQL inlines an item that is referenced
// once, is not recursive and has no side effect (subselect.c:949), and computes it once for the references of
// several. PostgreSQL inlines an item that is NOT MATERIALIZED at each reference, and so does SQLite when the
// keyword is given. An item with a volatile function is never inlined there; SQLite is told MATERIALIZED, which is
// also its barrier against flattening, so that a function such as random() runs once per row of the item.
func (e *emitter) withClause(f *frame, q *analyze.Query) (string, error) {
	var defs []string
	keyword := "WITH "
	for _, cte := range q.CTEList {
		if cte.RefCount == 0 || cte.Query.CommandType != analyze.CmdSelect {
			continue // a data-modifying item has run before (modifyingCTEs), and its rows are in a table
		}
		e.ctes++
		name := e.tempName("c" + strconv.Itoa(e.ctes))
		if f.ctes == nil {
			f.ctes = map[string]string{}
		}
		f.ctes[cte.Name] = name
		if cte.Recursive {
			keyword = "WITH RECURSIVE "
			def, err := e.recursiveCTE(name, cte)
			if err != nil {
				return "", err
			}
			defs = append(defs, def)
			continue
		}
		text, err := e.query(cte.Query)
		if err != nil {
			return "", err
		}
		hint := ""
		switch {
		case queryVolatile(cte.Query), cte.Materialize == 1:
			hint = "MATERIALIZED "
		case cte.Materialize == 2:
			hint = "NOT MATERIALIZED "
		case cte.RefCount > 1:
			hint = "MATERIALIZED "
		}
		defs = append(defs, name+" AS "+hint+"("+text+")")
	}
	if len(defs) == 0 {
		return "", nil
	}
	return keyword + strings.Join(defs, ", ") + " ", nil
}

// cteRef is the FROM item for rte, a reference to a WITH item from the query of frame f, with its alias. The item
// is found in the frame that is rte.CTELevelsUp query levels above f (GetCTEForRTE, parse_relation.c:1650). A
// SELECT level has made its items into common table expressions (withClause). The items of an INSERT, UPDATE or
// DELETE are written out as a sub-select at each reference: the statement is run in several texts, of which only the
// rewrite of a reference could name a common table expression, so each text has the item itself. The text is that of
// a query in the frame of the item's level, as exprAt has it, because the item cannot see the levels in between.
func (e *emitter) cteRef(f *frame, rte *analyze.RangeTblEntry, alias string) (string, error) {
	at := slices.Index(e.frames, f) - rte.CTELevelsUp
	if at < 0 {
		return "", pgerr.New(pgerr.InternalError, "WITH item %q is %d levels up from level %d", rte.CTEName, rte.CTELevelsUp, slices.Index(e.frames, f))
	}
	def := e.frames[at]
	var cte *analyze.CommonTableExpr
	for _, c := range def.q.CTEList {
		if c.Name == rte.CTEName {
			cte = c
		}
	}
	if cte == nil {
		return "", pgerr.New(pgerr.InternalError, "no WITH item %q in the query that %q refers to", rte.CTEName, rte.CTEName)
	}
	if cte.Query.CommandType != analyze.CmdSelect {
		return "temp." + e.spools[cte] + alias, nil
	}
	if rte.SelfReference || def.q.CommandType == analyze.CmdSelect && !def.inline {
		name, ok := def.ctes[cte.Name]
		if !ok {
			return "", pgerr.New(pgerr.InternalError, "WITH item %q has no common table expression", cte.Name)
		}
		return name + alias, nil
	}
	if cte.RefCount > 1 && queryVolatile(cte.Query) {
		// Each text would run the function again, where PostgreSQL computes the item once.
		return "", unsupported("a volatile WITH query that an INSERT, UPDATE or DELETE refers to more than once")
	}
	saved := e.frames
	e.frames = slices.Clip(e.frames[:at+1])
	defer func() { e.frames = saved }()
	if cte.Recursive {
		e.ctes++
		name := e.tempName("c" + strconv.Itoa(e.ctes))
		if def.ctes == nil {
			def.ctes = map[string]string{}
		}
		def.ctes[cte.Name] = name
		d, err := e.recursiveCTE(name, cte)
		if err != nil {
			return "", err
		}
		return "(WITH RECURSIVE " + d + " SELECT * FROM " + name + ")" + alias, nil
	}
	text, err := e.query(cte.Query)
	if err != nil {
		return "", err
	}
	if queryVolatile(cte.Query) {
		return e.barrier(text) + alias, nil
	}
	return "(" + text + ")" + alias, nil
}

// recursiveCTE is the definition of the WITH RECURSIVE item cte as a SQLite common table expression called name:
// name(c1, ..., ck) AS (SELECT * FROM (<non-recursive term>) UNION [ALL] <recursive term>). The tree is the one
// that transformWithClause (parse_cte.c:239) leaves, a UNION whose left input is the non-recursive term and whose
// right input is the recursive term, a SELECT over the item itself (checkWellFormedRecursion, parse_cte.c:896).
//
// SQLite takes a self-reference only as a FROM item of the last arm of the compound, not inside a sub-select, so the
// arm is the flat SELECT of the term (recursiveTerm), not the SELECT FROM (...) that setOpCompound makes of an arm.
// SQLite runs the term for each row that is queued and PostgreSQL for the working table of the last round: the rows
// are the same when the term is a join, filter and projection over its one self-reference (nodeRecursiveunion.c:50),
// and recursiveTerm refuses the other forms. UNION compares the rows as SQLite compares the stored columns, which is
// not what PostgreSQL does for a Key type (numeric, interval) or a column with a collation.
func (e *emitter) recursiveCTE(name string, cte *analyze.CommonTableExpr) (string, error) {
	q := cte.Query
	root, ok := q.SetOperations.(*analyze.SetOperationStmt)
	if !ok || root.Op != byte(nodes.SETOP_UNION) {
		return "", pgerr.New(pgerr.InternalError, "recursive WITH query %q is not a UNION", cte.Name)
	}
	right, ok := root.Rarg.(*analyze.RangeTblRef)
	if !ok {
		return "", unsupported("a set operation in the recursive term of WITH RECURSIVE")
	}
	op := "UNION ALL"
	if !root.All {
		op = "UNION"
		// PostgreSQL removes the duplicates of a recursive UNION only by hashing (generate_recursion_path, prepunion.c).
		for _, g := range root.GroupClauses {
			if !g.Hashable {
				pe := pgerr.New(pgerr.FeatureNotSupported, "could not implement recursive UNION")
				pe.Detail = "All column datatypes must be hashable."
				return "", pe
			}
		}
		for _, typ := range root.ColTypes {
			if _, keyed, err := e.keySQL(typ, ""); err != nil {
				return "", err
			} else if keyed {
				return "", unsupported("UNION in WITH RECURSIVE over a numeric or interval column")
			}
			coll, err := e.collation(typ)
			if err != nil {
				return "", err
			}
			if coll != "" {
				return "", unsupported("UNION in WITH RECURSIVE over a column with a collation")
			}
		}
	}
	// The frame of the set operation, between the item's and the terms': the self-reference is two levels up.
	e.frames = append(e.frames, &frame{q: q, id: len(e.frames) + 1})
	defer func() { e.frames = e.frames[:len(e.frames)-1] }()
	first, err := e.setOpArm(q, root, root.Larg, root.LCoerce)
	if err != nil {
		return "", err
	}
	term, err := e.recursiveTerm(q, right, root)
	if err != nil {
		return "", err
	}
	cols := make([]string, len(root.ColTypes))
	for i := range cols {
		cols[i] = colName(int16(i + 1))
	}
	return name + "(" + strings.Join(cols, ", ") + ") AS (SELECT * FROM (" + first + ") " + op + " " + term + ")", nil
}

// recursiveTerm is the recursive term, the leaf ref of the set operation parent of q, as one SELECT with the
// coercions of parent.RCoerce written into its columns (the CaseTestExpr of a coercion is the column's expression,
// as generate_setop_tlist, prepunion.c:1357, has it). DISTINCT, GROUP BY, HAVING, LIMIT, OFFSET, ORDER BY, window
// functions, set-returning functions in the select list and WITH in it are 0A000 because they work on the working table as a whole, and so is a self-reference
// that sits in parentheses (selfRefNested).
func (e *emitter) recursiveTerm(q *analyze.Query, ref *analyze.RangeTblRef, parent *analyze.SetOperationStmt) (string, error) {
	if ref.RTIndex < 1 || ref.RTIndex > len(q.RTable) || q.RTable[ref.RTIndex-1].Subquery == nil {
		return "", pgerr.New(pgerr.InternalError, "set operation input %d is not a sub-select", ref.RTIndex)
	}
	sub := q.RTable[ref.RTIndex-1].Subquery
	var what string
	switch {
	case sub.SetOperations != nil:
		what = "a set operation"
	case len(sub.DistinctClause) > 0:
		what = "DISTINCT"
	case len(sub.GroupClause) > 0 || len(sub.GroupingSets) > 0 || sub.HavingQual != nil || sub.HasAggs:
		what = "GROUP BY, HAVING or an aggregate"
	case sub.HasWindowFuncs:
		what = "a window function"
	case sub.HasTargetSRFs:
		what = "a set-returning function in the select list"
	case sub.LimitCount != nil || sub.LimitOffset != nil:
		what = "LIMIT or OFFSET"
	case len(sub.SortClause) > 0:
		what = "ORDER BY"
	case len(sub.CTEList) > 0:
		what = "WITH"
	case len(sub.RowMarks) > 0:
		what = "FOR UPDATE/SHARE"
	}
	if what != "" {
		return "", unsupported(what + " in the recursive term of WITH RECURSIVE")
	}
	if selfRefNested(sub) {
		return "", unsupported("a join in parentheses around the self-reference of WITH RECURSIVE")
	}
	if nestedSelfRef(sub) {
		return "", unsupported("a self-reference inside a sub-select of the recursive term of WITH RECURSIVE")
	}
	types, mods := leafColumns(sub)
	if err := sameColumns(parent, types, mods, parent.RCoerce); err != nil {
		return "", err
	}
	f := &frame{q: sub, id: len(e.frames) + 1}
	e.frames = append(e.frames, f)
	defer func() { e.frames = e.frames[:len(e.frames)-1] }()
	var list []string
	for _, te := range sub.TargetList {
		if te.ResJunk {
			continue
		}
		s, err := e.expr(te.Expr)
		if err != nil {
			return "", err
		}
		if i := len(list); i < len(parent.RCoerce) && parent.RCoerce[i] != nil {
			e.cases = append(e.cases, &caseArg{text: "(" + s + ")", volatile: isVolatile(te.Expr)})
			s, err = e.expr(parent.RCoerce[i])
			e.cases = e.cases[:len(e.cases)-1]
			if err != nil {
				return "", err
			}
		}
		list = append(list, s+" AS "+colName(int16(len(list)+1)))
	}
	if len(list) == 0 {
		return "", unsupported("a recursive WITH query without columns")
	}
	from, where, err := e.fromWhere(sub, f)
	if err != nil {
		return "", err
	}
	s := "SELECT " + strings.Join(list, ", ") + " FROM " + from
	if where != "" {
		s += " WHERE " + where
	}
	return s, nil
}

// selfRefNested says that the self-reference of the recursive term q would be written inside parentheses by
// fromWhere and fromItem: a join that is one of several FROM items, or the right input of a join. SQLite reads such
// a join as a sub-select, where the item is no longer a FROM item of the arm.
// nestedSelfRef says that the recursive term q refers to its WITH item inside a sub-select of its range table or of
// one of its expressions: the reference of q itself is the flat one that recursiveTerm writes.
func nestedSelfRef(q *analyze.Query) bool {
	for _, rte := range q.RTable {
		if rte.Kind == analyze.RTESubquery && anySelfRef(rte.Subquery) {
			return true
		}
	}
	return sublinkSelfRef(q)
}

// sublinkSelfRef says that an expression of q has a sub-select with a reference of a recursive item to itself.
func sublinkSelfRef(q *analyze.Query) bool {
	return slices.ContainsFunc(queryExprs(q), func(x analyze.Expr) bool {
		found := false
		analyze.Walk(x, func(n analyze.Expr) bool {
			if s, ok := n.(*analyze.SubLink); ok {
				found = found || anySelfRef(s.Subselect)
			}
			return !found
		})
		return found
	})
}

// anySelfRef says that q, or a sub-select in it, has a reference of a recursive item to itself.
func anySelfRef(q *analyze.Query) bool {
	for _, rte := range q.RTable {
		if rte.Kind == analyze.RTECTE && rte.SelfReference || rte.Kind == analyze.RTESubquery && anySelfRef(rte.Subquery) {
			return true
		}
	}
	return sublinkSelfRef(q)
}

func selfRefNested(q *analyze.Query) bool {
	var walk func(n analyze.JoinNode, nested bool) bool
	walk = func(n analyze.JoinNode, nested bool) bool {
		switch n := n.(type) {
		case *analyze.RangeTblRef:
			rte := q.RTable[n.RTIndex-1]
			return nested && rte.Kind == analyze.RTECTE && rte.SelfReference
		case *analyze.JoinExpr:
			_, rightJoin := n.Rarg.(*analyze.JoinExpr)
			return walk(n.Larg, nested) || walk(n.Rarg, nested || rightJoin)
		}
		return false
	}
	for _, item := range q.JoinTree.FromList {
		_, join := item.(*analyze.JoinExpr)
		if walk(item, join && len(q.JoinTree.FromList) > 1) {
			return true
		}
	}
	return false
}

// modifyingCTEs is the steps that come before and after the main statement q of a statement that has WITH items that are
// an INSERT, UPDATE or DELETE. Each item runs as the steps of a statement of its own, and the rows of its RETURNING go to
// a table (a Spool, temp.pqlite_d<n>) that the parts that refer to the item read in its place.
//
// The order is PostgreSQL's as far as a statement can see it. An item that the main statement refers to, directly or
// through other items, runs before it, in the order written. An item that nothing the main statement reads refers to is
// run by ExecPostprocessPlan (execMain.c:1485) when the main statement is done, from the list es_auxmodifytables, which
// is built with lcons (nodeModifyTable.c:5286): the last item written first. Such an item that refers to another has it
// run first, as the reading of its rows does.
//
// Every part reads the tables as the statement found them (the one snapshot of ExecutorStart, execMain.c:200), however
// much an earlier part has changed. A table that a part changes, with the tables that its foreign keys cascade to, and
// that a later part reads, is therefore copied first to temp.pqlite_s<oid>, and the later part reads the copy
// (emitter.snap). The copy is exact for the snapshot rule, and costs the copying of the table.
//
// SQLite gives an UPDATE or DELETE the table as the earlier steps left it, where PostgreSQL's scans the snapshot and
// skips a row that an earlier part of the statement changed (heap_update, heapam.c:3180, TM_SelfModified). A statement
// that has an UPDATE, DELETE or ON CONFLICT DO UPDATE of a table that a part that runs earlier changed is 0A000, as an
// INSERT that follows one is not: it reads no row of the table.
func (e *emitter) modifyingCTEs(q *analyze.Query) (before, after []Step, err error) {
	var items []*analyze.CommonTableExpr
	for _, cte := range q.CTEList {
		if cte.Query.CommandType != analyze.CmdSelect {
			items = append(items, cte)
		}
	}
	// The parts in the order they run: the items that the main statement reads, the main statement, the others.
	reached := map[*analyze.CommonTableExpr]bool{}
	refItems(q, nil, reached)
	var seq []*analyze.CommonTableExpr // nil is the main statement
	var post []*analyze.CommonTableExpr
	done := map[*analyze.CommonTableExpr]bool{}
	for _, cte := range items {
		if reached[cte] {
			seq, done[cte] = append(seq, cte), true
		}
	}
	nbefore := len(seq)
	seq = append(seq, nil)
	var visit func(cte *analyze.CommonTableExpr)
	visit = func(cte *analyze.CommonTableExpr) {
		if done[cte] {
			return
		}
		done[cte] = true
		uses := map[*analyze.CommonTableExpr]bool{}
		refItems(cte.Query, []*analyze.Query{q}, uses)
		for _, dep := range items {
			if uses[dep] {
				visit(dep)
			}
		}
		post = append(post, cte)
	}
	for i := len(items) - 1; i >= 0; i-- {
		visit(items[i])
	}
	seq = append(seq, post...)
	scope := func(cte *analyze.CommonTableExpr) []*analyze.Query {
		if cte == nil {
			return []*analyze.Query{q}
		}
		return []*analyze.Query{q, cte.Query}
	}
	query := func(cte *analyze.CommonTableExpr) *analyze.Query {
		if cte == nil {
			return q
		}
		return cte.Query
	}
	// What each part changes, and the parts that would not find the rows that an earlier one changed. An UPDATE or DELETE
	// that follows an INSERT of its table finds only the rows of the snapshot, which are those of the table before (the
	// rowids that were there); one that follows a change of the rows themselves, or an ON CONFLICT DO UPDATE that
	// follows any change, is 0A000.
	sets := make([]map[uint32]bool, len(seq))
	changed, modified := map[uint32]bool{}, map[uint32]bool{}
	enters, leaves := map[uint32][]int{}, map[uint32][]int{} // the parts that add rows to a table, and those that take rows from it
	e.rowids = map[uint32]string{}
	for i, cte := range seq {
		sets[i] = map[uint32]bool{}
		sub := query(cte)
		if sub.CommandType == analyze.CmdSelect {
			continue
		}
		// The tables of a partition tree are one table of SQLite, which a change of any of them changes: the parts are
		// compared by the table of the tree, whose keys the others reference as well.
		relid, err := e.treeRoot(sub.RTable[sub.ResultRelation-1].RelID)
		if err != nil {
			return nil, nil, err
		}
		upsert := sub.OnConflict != nil && sub.OnConflict.Action == analyze.OnConflictUpdate
		insert := sub.CommandType == analyze.CmdInsert && !upsert
		del := sub.CommandType == analyze.CmdDelete // the part brings no rows into the tables
		if sub.CommandType == analyze.CmdMerge {
			// A MERGE reads its target as well, where it is changed: the rows that an earlier part wrote would be found there, and
			// PostgreSQL's snapshot does not show them. One whose actions only insert adds rows, as an INSERT does.
			ins, upd, drop := mergeKinds(sub)
			insert, del = !upd && !drop, !ins && !upd
			if changed[relid] {
				return nil, nil, unsupported("a MERGE of a table that an earlier part of a WITH statement changed")
			}
			sets[i][relid] = true
			if upd {
				err = e.cascades(relid, false, sets[i])
			}
			if err == nil && drop {
				err = e.cascades(relid, true, sets[i])
			}
		}
		if upsert && changed[relid] || !insert && modified[relid] {
			return nil, nil, unsupported("an UPDATE, DELETE or ON CONFLICT DO UPDATE of a table that an earlier part of a WITH statement changed")
		}
		if !insert && changed[relid] && e.rowids[relid] == "" {
			e.rowids[relid] = "temp." + e.tempName("k"+strconv.FormatUint(uint64(relid), 10))
		}
		if sub.CommandType != analyze.CmdMerge {
			err = e.changesOf(sub, relid, sub.CommandType == analyze.CmdDelete, sets[i])
		}
		if err != nil {
			return nil, nil, err
		}
		for relid := range sets[i] {
			changed[relid] = true
			modified[relid] = modified[relid] || !insert
			if !del {
				enters[relid] = append(enters[relid], i)
			}
			if !insert {
				leaves[relid] = append(leaves[relid], i)
			}
		}
	}
	// The keys are tested at the end of the statement by PostgreSQL and after each part by SQLite, so the statement runs
	// with the keys deferred when a part could break a key that a later one mends: when parts change a table and one
	// that references it, and when one part takes rows from a table that a NO ACTION key references and another adds rows
	// to it (a DELETE and an INSERT of the same key).
	refs := map[uint32][]*catalog.Constraint{}
	for _, relid := range slices.Sorted(maps.Keys(changed)) {
		fks, err := e.r.Cat.ReferencingFKs(e.ctx, relid)
		if err != nil {
			return nil, nil, err
		}
		refs[relid] = fks
		if slices.ContainsFunc(fks, func(fk *catalog.Constraint) bool { return changed[fk.RelID] }) {
			e.deferKeys = true
		}
		mends := slices.ContainsFunc(leaves[relid], func(i int) bool { return slices.ContainsFunc(enters[relid], func(j int) bool { return j != i }) })
		if mends && slices.ContainsFunc(fks, func(fk *catalog.Constraint) bool { return fk.DelType == 'a' || fk.UpdType == 'a' }) {
			e.deferKeys = true
		}
	}
	if e.deferKeys {
		// SQLite defers a key with RESTRICT as well, but PostgreSQL tests it at the end of the statement with another
		// error (23001 against SQLite's 23503), which the deferral cannot give.
		for relid := range leaves {
			if slices.ContainsFunc(refs[relid], func(fk *catalog.Constraint) bool { return fk.DelType == 'r' || fk.UpdType == 'r' }) {
				return nil, nil, unsupported("a foreign key with ON DELETE or ON UPDATE RESTRICT in a WITH statement whose parts change related tables")
			}
		}
		for _, relid := range slices.Sorted(maps.Keys(changed)) {
			e.keyChanges = append(e.keyChanges, Change{Rel: relid, Enters: first(enters[relid]), Leaves: first(leaves[relid])})
		}
	}
	for _, relid := range slices.Sorted(maps.Keys(e.rowids)) {
		cl, err := e.r.Cat.Class(e.ctx, relid)
		if err != nil {
			return nil, nil, err
		}
		if cl == nil {
			return nil, nil, pgerr.New(pgerr.InternalError, "cache lookup failed for relation %d", relid)
		}
		if cl.IsPartition {
			return nil, nil, unsupported("a WITH statement that changes a partition")
		}
		before = append(before, Materialize{SQL: "SELECT rowid AS rid FROM " + catalog.PhysTable(cl), Into: strings.TrimPrefix(e.rowids[relid], "temp.")})
	}
	e.snap = map[uint32]string{}
	for _, relid := range slices.Sorted(maps.Keys(changed)) {
		// A partition is rows of its table, which a part that reads it reads as well.
		parts, err := e.r.Cat.DescendantsOf(e.ctx, relid)
		if err != nil {
			return nil, nil, err
		}
		need := false
		for i, cte := range seq {
			reads := partReads(scope(cte), relid) || slices.ContainsFunc(parts, func(p *catalog.Class) bool { return partReads(scope(cte), p.OID) })
			need = need || reads && slices.ContainsFunc(sets[:i], func(s map[uint32]bool) bool { return s[relid] })
		}
		if !need {
			continue
		}
		s, err := e.preImage(relid)
		if err != nil {
			return nil, nil, err
		}
		before = append(before, s)
	}
	// The code of a trigger may write any table, which the parts that run with or after the part that fires it must not find
	// changed: they read a copy of each table they read, taken before the first part.
	for i, cte := range seq {
		if cte == nil {
			continue
		}
		fires, err := e.firesTriggers(query(cte))
		if err != nil {
			return nil, nil, err
		}
		if !fires {
			continue
		}
		rels := map[uint32]bool{}
		for _, later := range seq[i:] {
			readRels(query(later), rels)
		}
		for _, relid := range slices.Sorted(maps.Keys(rels)) {
			cl, err := e.r.Cat.Class(e.ctx, relid)
			if err != nil {
				return nil, nil, err
			}
			if _, ok := e.snap[relid]; ok || cl == nil || relid < firstUserOID || cl.Kind != 'r' || cl.IsPartition || e.r.Scratch == nil ||
				!slices.ContainsFunc(seq[i:], func(later *analyze.CommonTableExpr) bool { return partReads(scope(later), relid) }) {
				continue
			}
			s, err := e.preImage(relid)
			if err != nil {
				return nil, nil, err
			}
			before = append(before, s)
		}
		break // a second part that fires triggers is 0A000 (part)
	}
	e.spools = map[*analyze.CommonTableExpr]string{}
	for i, cte := range seq {
		if cte == nil {
			continue
		}
		steps, err := e.item(q, cte, e.tempName("d"+strconv.Itoa(slices.Index(items, cte)+1)))
		if err != nil {
			return nil, nil, err
		}
		if i < nbefore {
			before = append(before, steps...)
		} else {
			after = append(after, steps...)
		}
	}
	return before, after, nil
}

// firesTriggers says that a trigger may fire for the INSERT, UPDATE, DELETE or MERGE q. A partitioned target counts the
// triggers of its leaves, whatever they fire for.
func (e *emitter) firesTriggers(q *analyze.Query) (bool, error) {
	var ops int16
	switch q.CommandType {
	case analyze.CmdInsert:
		ops = catalog.TriggerTypeInsert
		if q.OnConflict != nil && q.OnConflict.Action == analyze.OnConflictUpdate {
			ops |= catalog.TriggerTypeUpdate
		}
	case analyze.CmdUpdate:
		ops = catalog.TriggerTypeUpdate
	case analyze.CmdDelete:
		ops = catalog.TriggerTypeDelete
	case analyze.CmdMerge:
		ins, upd, del := mergeKinds(q)
		for _, k := range []struct {
			on bool
			op int16
		}{{ins, catalog.TriggerTypeInsert}, {upd, catalog.TriggerTypeUpdate}, {del, catalog.TriggerTypeDelete}} {
			if k.on {
				ops |= k.op
			}
		}
	default:
		return false, nil
	}
	rel, err := e.resultRelation(q)
	if err != nil {
		return false, err
	}
	rels := []uint32{rel.OID}
	if rel.Kind == 'p' {
		ops = catalog.TriggerTypeInsert | catalog.TriggerTypeUpdate | catalog.TriggerTypeDelete
		leaves, err := e.r.Cat.LeavesOf(e.ctx, rel.OID)
		if err != nil {
			return false, err
		}
		for _, l := range leaves {
			rels = append(rels, l.OID)
		}
	}
	for _, relid := range rels {
		trs, err := e.r.Cat.TriggersOf(e.ctx, relid)
		if err != nil {
			return false, err
		}
		if slices.ContainsFunc(trs, func(tr *catalog.Trigger) bool { return tr.Fires(ops) }) {
			return true, nil
		}
	}
	return false, nil
}

// mergeKinds says which kinds of action the MERGE q has (DO NOTHING is none).
func mergeKinds(q *analyze.Query) (ins, upd, del bool) {
	for _, a := range q.MergeActionList {
		switch a.CommandType {
		case analyze.CmdInsert:
			ins = true
		case analyze.CmdUpdate:
			upd = true
		case analyze.CmdDelete:
			del = true
		}
	}
	return ins, upd, del
}

// item is the steps of the data-modifying WITH item cte of the statement q: its own, without a count of the rows, and
// for a RETURNING list a Spool of the last into the table name, which the references to the item read.
func (e *emitter) item(q *analyze.Query, cte *analyze.CommonTableExpr, name string) ([]Step, error) {
	if cte.Query.CommandType == analyze.CmdMerge {
		return e.mergeItem(q, cte, name)
	}
	emit, tag := e.dmlEmitter(cte.Query)
	if emit == nil {
		return nil, pgerr.New(pgerr.InternalError, "WITH item %q is not an INSERT, UPDATE, DELETE or MERGE", cte.Name)
	}
	var sub []Step
	// The item sees the WITH items of the statement, which are written out at each reference (cteRef).
	e.frames = []*frame{{q: q, id: 1, inline: true}}
	_, err := e.scoped(func() (err error) {
		sub, err = emit(cte.Query)
		return err
	})
	var part *DrivenPart
	if err == nil {
		part, err = e.part(cte, tag)
	}
	e.frames, e.replay = nil, nil
	if err != nil {
		return nil, err
	}
	returns := len(cte.Query.ReturningList) > 0
	if part != nil {
		// The item runs as the rows of its Replay, and what its steps would do is not run.
		if returns {
			part.Into = name
			e.spools[cte] = name
		}
		return []Step{PartRun{part}}, nil
	}
	for i, s := range sub {
		x, ok := s.(ExecSQL)
		if !ok {
			continue
		}
		x.Counts = false
		if returns && i == len(sub)-1 {
			if !x.Returns {
				return nil, pgerr.New(pgerr.InternalError, "the last step of WITH item %q does not return its rows", cte.Name)
			}
			s = Spool{Source: x, Into: name, NCols: len(cte.Query.ReturningList)}
			e.spools[cte] = name
		} else {
			s = x
		}
		sub[i] = s
	}
	// The next part makes the tables of the same names again (pqlite_w1, pqlite_i<n>).
	return append(sub, dropMaterialized(sub)...), nil
}

// mergeItem is the step of the WITH item cte of the statement q that is a MERGE: a DrivenPart, which the session runs as the
// MERGE of a statement of its own (dml.Merge), without or with triggers (Merge.Triggers), and whose RETURNING rows go to the
// table name for the references to the item. The triggers' AFTER part runs at the end of the statement (PartEnd), as for any
// item. What the parts need of the rest of the statement is that of an item whose rows run in Go (part): at most one item that
// keeps tables until then, and no foreign key that the parts of the statement change together.
func (e *emitter) mergeItem(q *analyze.Query, cte *analyze.CommonTableExpr, name string) ([]Step, error) {
	if e.deferKeys {
		return nil, unsupported("a MERGE in a WITH item in a statement whose parts change related tables")
	}
	// The item sees the WITH items of the statement, which are written out at each reference (cteRef).
	e.frames = []*frame{{q: q, id: 1, inline: true}}
	var m *Merge
	_, err := e.scoped(func() (err error) {
		m, err = e.merge(cte.Query)
		return err
	})
	e.frames, e.replay = nil, nil
	if err != nil {
		return nil, err
	}
	switch {
	case m.Triggers && e.held:
		return nil, unsupportedPlural("triggers on the tables of more than one WITH item")
	case e.held:
		return nil, unsupported("a MERGE in a WITH item after an item whose triggers fire")
	}
	e.held = m.Triggers
	p := &Plan{Merge: m, ParamTypes: e.paramTypes, Tag: "MERGE", Writes: true, Changes: m.changes()}
	part := &DrivenPart{Plan: p}
	if len(cte.Query.ReturningList) > 0 {
		if p.Result, err = e.columns(cte.Query.ReturningList, nil); err != nil {
			return nil, err
		}
		part.Into = name
		e.spools[cte] = name
	}
	e.parts = append(e.parts, part)
	return []Step{PartRun{part}}, nil
}

// part is the DrivenPart of the WITH item cte, whose statement was just emitted (its Replay is e.replay), if a trigger
// fires for the table that it changes; nil if none does. What it cannot do is 0A000: an item with no row by row form, a
// second item of the kind, and a statement whose parts change related tables.
func (e *emitter) part(cte *analyze.CommonTableExpr, tag string) (*DrivenPart, error) {
	p := &Plan{Replay: e.replay, Tag: tag}
	if err := e.driven(cte.Query, p, true); err != nil || p.Driven == nil {
		return nil, err
	}
	switch r := p.Replay; {
	case r == nil || r.Spool != "" || len(e.pre) > 0:
		return nil, unsupported("a trigger on a table that a WITH item changes, for a statement that has no row by row form")
	case e.held:
		return nil, unsupportedPlural("triggers on the tables of more than one WITH item")
	case e.deferKeys:
		return nil, unsupported("a trigger on a table that a WITH item changes, in a statement whose parts change related tables")
	}
	if len(cte.Query.ReturningList) > 0 {
		var err error
		if p.Result, err = e.columns(cte.Query.ReturningList, nil); err != nil {
			return nil, err
		}
	}
	part := &DrivenPart{Plan: p}
	e.parts, e.held = append(e.parts, part), true
	return part, nil
}

// dropMaterialized is the steps that drop the tables that the Materialize steps of steps make.
func dropMaterialized(steps []Step) []Step {
	var drops []Step
	for _, s := range steps {
		if m, ok := s.(Materialize); ok {
			drops = append(drops, ExecSQL{SQL: "DROP TABLE IF EXISTS temp." + m.Into})
		}
	}
	return drops
}

// refItems adds to into the WITH items that q, in the chain of queries outer, refers to, at any depth: in its range
// table, its sub-selects and the items it refers to. The items that q defines are not references.
func refItems(q *analyze.Query, outer []*analyze.Query, into map[*analyze.CommonTableExpr]bool) {
	chain := append(outer[:len(outer):len(outer)], q)
	for _, rte := range q.RTable {
		switch rte.Kind {
		case analyze.RTESubquery:
			refItems(rte.Subquery, chain, into)
		case analyze.RTECTE:
			i := len(chain) - 1 - rte.CTELevelsUp
			if rte.SelfReference || i < 0 {
				continue
			}
			for _, cte := range chain[i].CTEList {
				if cte.Name == rte.CTEName && !into[cte] {
					into[cte] = true
					refItems(cte.Query, chain[:i+1], into)
				}
			}
		}
	}
	for _, x := range queryExprs(q) {
		analyze.Walk(x, func(n analyze.Expr) bool {
			if s, ok := n.(*analyze.SubLink); ok {
				refItems(s.Subselect, chain, into)
			}
			return true
		})
	}
}

// first is the number of the first of the parts, or -1 for none.
func first(parts []int) int {
	if len(parts) == 0 {
		return -1
	}
	return slices.Min(parts)
}

// dmlEmitter is the emitter of an INSERT, UPDATE or DELETE q and its command tag; nil for any other statement.
func (e *emitter) dmlEmitter(q *analyze.Query) (func(*analyze.Query) ([]Step, error), string) {
	switch q.CommandType {
	case analyze.CmdInsert:
		return e.insert, "INSERT"
	case analyze.CmdUpdate:
		return e.noPL(e.update), "UPDATE"
	case analyze.CmdDelete:
		return e.noPL(e.delete), "DELETE"
	}
	return nil, ""
}

// changes adds to into the tables that the INSERT, UPDATE or DELETE sub changes: its target, and for an UPDATE or a
// DELETE the tables that its foreign keys reach with an action that changes rows (RI_FKey_cascade_del and the others,
// ri_triggers.c): CASCADE deletes the referencing rows of a delete, and updates them for an update; SET NULL and SET
// DEFAULT update them. The rows that an update gives the referencing tables are updates, whose own keys may cascade on.
func (e *emitter) changes(sub *analyze.Query, del bool, into map[uint32]bool) error {
	return e.changesOf(sub, sub.RTable[sub.ResultRelation-1].RelID, del, into)
}

// changesOf is changes for the table relid of sub, which is that of its target or the table of the tree of the target.
func (e *emitter) changesOf(sub *analyze.Query, relid uint32, del bool, into map[uint32]bool) error {
	if sub.CommandType == analyze.CmdInsert && (sub.OnConflict == nil || sub.OnConflict.Action != analyze.OnConflictUpdate) {
		into[relid] = true
		return nil
	}
	return e.cascades(relid, del, into)
}

// treeRoot is the table of the partition tree that the table relid belongs to (relid itself if it is no partition), the one that
// holds the rows and the foreign keys.
func (e *emitter) treeRoot(relid uint32) (uint32, error) {
	cl, err := e.r.Cat.Class(e.ctx, relid)
	if err != nil || cl == nil {
		return relid, err
	}
	return cl.TreeRoot(), nil
}

// cascades adds to into the table relid, and the tables that an UPDATE of it, or a DELETE if del is set, reaches through
// the foreign keys that change rows (see changes).
func (e *emitter) cascades(relid uint32, del bool, into map[uint32]bool) error {
	type change struct {
		rel uint32
		del bool
	}
	seen := map[change]bool{}
	var walk func(rel uint32, del bool) error
	walk = func(rel uint32, del bool) error {
		if seen[change{rel, del}] {
			return nil
		}
		seen[change{rel, del}] = true
		into[rel] = true
		fks, err := e.r.Cat.ReferencingFKs(e.ctx, rel)
		if err != nil {
			return err
		}
		for _, fk := range fks {
			action := fk.UpdType
			if del {
				action = fk.DelType
			}
			switch action {
			case 'c':
				err = walk(fk.RelID, del)
			case 'n', 'd':
				err = walk(fk.RelID, false)
			}
			if err != nil {
				return err
			}
		}
		return nil
	}
	return walk(relid, del)
}

// preImage is the step that copies the table relid to temp.pqlite_s<relid>, which the parts of the statement read in
// its place from then on. The copy has the columns of the table, a dropped one as NULL and a stored generated one computed again.
func (e *emitter) preImage(relid uint32) (Step, error) {
	if e.r.Scratch == nil {
		return nil, unsupported("a WITH statement that reads a table that it changes")
	}
	cl, err := e.r.Cat.Class(e.ctx, relid)
	if err != nil {
		return nil, err
	}
	if cl == nil {
		return nil, pgerr.New(pgerr.InternalError, "cache lookup failed for relation %d", relid)
	}
	if cl.IsPartition {
		return nil, unsupported("a WITH statement that reads a partition that it changes")
	}
	attrs, err := e.r.Cat.Attributes(e.ctx, relid)
	if err != nil {
		return nil, err
	}
	name := e.tempName("s" + strconv.FormatUint(uint64(relid), 10))
	create, err := e.r.Scratch(e.ctx, relid, name)
	if err != nil {
		return nil, err
	}
	// SQLite fills a stored generated column of the copy itself, and an INSERT gives it no value.
	var cols []string
	for _, a := range attrs {
		switch {
		case a.IsDropped:
			cols = append(cols, "NULL")
		case a.Generated != 's':
			cols = append(cols, catalog.PhysColumn(cl, a))
		}
	}
	var indexes []string
	if e.r.ScratchIndexes != nil {
		if indexes, err = e.r.ScratchIndexes(e.ctx, relid, name); err != nil {
			return nil, err
		}
	}
	e.snap[relid] = "temp." + name
	return Materialize{SQL: "SELECT " + strings.Join(cols, ", ") + " FROM " + catalog.PhysTable(cl), Into: name, Create: create, Indexes: indexes}, nil
}

// partReads says that the last query of chain, the main statement or a WITH item of it, reads the table relid other than
// as its own target: the target of an INSERT, UPDATE or DELETE is read where it is changed, and the EXCLUDED row of ON
// CONFLICT is not the table. The WITH items that it refers to are read where it refers to them.
func partReads(chain []*analyze.Query, relid uint32) bool {
	q := chain[len(chain)-1]
	for i, rte := range q.RTable {
		if q.CommandType != analyze.CmdSelect && (i+1 == q.ResultRelation || q.OnConflict != nil && i+1 == q.OnConflict.ExclRelIndex) {
			continue
		}
		if rteReads(rte, relid, chain) {
			return true
		}
	}
	return slices.ContainsFunc(queryExprs(q), func(x analyze.Expr) bool { return exprReads(x, relid, chain) })
}
