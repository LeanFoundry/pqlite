package rewrite

import (
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/LeanFoundry/pqlite/internal/analyze"
	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// noPL is emit for an UPDATE or a DELETE, which gives 0A000 when it calls a PL/pgSQL function: the function runs
// statements of its own, and SQLite does not run a statement while a write statement of the connection is open.
func (e *emitter) noPL(emit func(*analyze.Query) ([]Step, error)) func(*analyze.Query) ([]Step, error) {
	return func(q *analyze.Query) ([]Step, error) {
		before := e.callsPL
		e.callsPL = false
		steps, err := emit(q)
		if err == nil && e.callsPL {
			return nil, unsupported("calling a PL/pgSQL function in UPDATE or DELETE")
		}
		e.callsPL = e.callsPL || before
		return steps, err
	}
}

// sourceCallsPL says that the source of the INSERT q, its VALUES or its SELECT, calls a PL/pgSQL function or reads a user
// function in FROM.
func (e *emitter) sourceCallsPL(q *analyze.Query, f *frame, exprs []analyze.Expr) (bool, error) {
	before, pre, funcs := e.callsPL, len(e.pre), e.funcs
	e.callsPL = false
	_, err := e.scoped(func() error {
		if _, _, err := e.fromWhere(q, f); err != nil {
			return err
		}
		_, err := e.exprs(exprs)
		return err
	})
	// A user function in the source is read into a Spool like a PL/pgSQL one, which the replay of a failed row can use
	// when the table of the function is gone with the rollback.
	pl := e.callsPL || len(e.pre) > pre
	e.pre, e.funcs = e.pre[:pre], funcs // the steps of the user functions come again when the source is emitted
	maps.DeleteFunc(e.scans, func(_ *analyze.RangeTblEntry, i int) bool { return i >= pre })
	e.callsPL = before || pl
	return pl, err
}

// plSource is the step that reads the source of the INSERT q into the temporary table name, one column per
// expression of exprs, before the INSERT writes: a PL/pgSQL function that the source calls runs its statements
// while the SELECT is open, which SQLite allows, and not while the INSERT is (plan A'6).
func (e *emitter) plSource(q *analyze.Query, f *frame, exprs []analyze.Expr, name string) (Spool, error) {
	var sql string
	args, err := e.scoped(func() error {
		from, where, err := e.fromWhere(q, f)
		if err != nil {
			return err
		}
		xs, err := e.exprs(exprs)
		if err != nil {
			return err
		}
		sql = "SELECT " + strings.Join(xs, ", ")
		if from != "" {
			sql += " FROM " + from
		}
		if where != "" {
			sql += " WHERE " + where
		}
		return nil
	})
	return Spool{Source: ExecSQL{SQL: sql, Args: args}, Into: name, NCols: len(exprs)}, err
}

// insert is the SQLite text of an INSERT (plan WP2.6, Part B): every live column of the target is
// listed, with the value that insertTargets gives it. A single row is a VALUES list, a multi-row VALUES
// list or a SELECT is the SELECT that reads its source (transformInsertStmt, analyze.c:633). RETURNING is the
// RETURNING of SQLite (R4). ON CONFLICT is the upsert clauses of SQLite (onConflict), after the source.
func (e *emitter) insert(q *analyze.Query) ([]Step, error) {
	rel, err := e.resultRelation(q)
	if err != nil {
		return nil, err
	}
	f := &frame{q: q, id: len(e.frames) + 1}
	e.frames = append(e.frames, f)
	defer func() { e.frames = e.frames[:len(e.frames)-1] }()

	cols, exprs, err := e.insertTargets(q, rel)
	if err != nil {
		return nil, err
	}
	var from, where string
	var spool *Spool
	if len(cols) > 0 {
		pl, err := e.sourceCallsPL(q, f, exprs)
		if err != nil {
			return nil, err
		}
		if pl {
			name := e.tempName("p1")
			sp, err := e.plSource(q, f, exprs, name)
			if err != nil {
				return nil, err
			}
			spool, from = &sp, "temp."+name
		}
	}
	if spool == nil {
		if from, where, err = e.fromWhere(q, f); err != nil {
			return nil, err
		}
	}
	var up upsert
	if q.OnConflict != nil {
		if rel.IsPartition && q.OnConflict.Action == analyze.OnConflictUpdate {
			return nil, unsupported("INSERT ... ON CONFLICT DO UPDATE into a partition")
		}
		u, err := e.onConflict(q, f, rel)
		if err != nil {
			return nil, err
		}
		up = *u
	}
	ret, pre, err := e.returningClause(q, f, rel)
	if err != nil {
		return nil, err
	}
	if up.update {
		pre = append([]Step{startUpsert(rel)}, pre...)
	}
	check, err := e.partCheck(rel)
	if err != nil {
		return nil, err
	}
	into := "INSERT INTO " + catalog.PhysTable(rel)
	if len(cols) == 0 {
		if from != "" {
			return nil, unsupported("INSERT of rows into a table without columns")
		}
		return e.write(pre, into+" DEFAULT VALUES"+ret, ret != ""), nil
	}
	names := make([]string, len(cols))
	for i, a := range cols {
		names[i] = catalog.PhysColumn(rel, a)
	}
	into += up.alias + " (" + strings.Join(names, ", ") + ")"
	if spool != nil {
		if err := e.insertReplay(q, f, rel, names, exprs, from, &up, spool); err != nil {
			return nil, err
		}
		s := into + " SELECT * FROM " + from
		if check != "" {
			s = checkedInsert(into, names, "SELECT * FROM "+from, check)
		} else if up.clauses != "" {
			s += " WHERE 1"
		}
		return e.write(append([]Step{*spool}, pre...), s+up.clauses+ret, ret != ""), nil
	}
	xs, err := e.exprs(exprs)
	if err != nil {
		return nil, err
	}
	if err := e.insertReplay(q, f, rel, names, exprs, from, &up, nil); err != nil {
		return nil, err
	}
	if from == "" {
		if check != "" {
			return e.write(pre, checkedInsert(into, names, "SELECT "+strings.Join(xs, ", "), check)+up.clauses+ret, ret != ""), nil
		}
		return e.write(pre, into+" VALUES ("+strings.Join(xs, ", ")+")"+up.clauses+ret, ret != ""), nil
	}
	s := "SELECT " + strings.Join(xs, ", ") + " FROM " + from
	if where != "" {
		s += " WHERE " + where
	}
	if check != "" {
		return e.write(pre, checkedInsert(into, names, s, check)+up.clauses+ret, ret != ""), nil
	}
	s = into + " " + s
	if where == "" && up.clauses != "" {
		// SQLite reads the ON CONFLICT of an INSERT ... SELECT as the ON of a join unless the SELECT has a WHERE.
		s += " WHERE 1"
	}
	return e.write(pre, s+up.clauses+ret, ret != ""), nil
}

// partCheck is the test that a row written through the partition rel meets its partition constraint, as SQLite text over the
// bare columns of the row: pqlite_partcheck of the constraint, which fails the statement with a constraint error that the replay
// finds the row of. It is "" for a table that is no partition and for a partition that takes every row.
func (e *emitter) partCheck(rel *catalog.Class) (string, error) {
	if !rel.IsPartition {
		return "", nil
	}
	sql, err := PartitionQualSQL(e.ctx, e.r.Cat, rel)
	if err != nil || sql == "" {
		return "", err
	}
	return "pqlite_partcheck(" + sql + ")", nil
}

// treeRootClass is the table that holds the rows of rel: the root of its tree for a partition, rel itself otherwise.
func (e *emitter) treeRootClass(rel *catalog.Class) (*catalog.Class, error) {
	if !rel.IsPartition {
		return rel, nil
	}
	root, err := e.r.Cat.Class(e.ctx, rel.TreeRoot())
	if err != nil {
		return nil, err
	}
	if root == nil {
		return nil, pgerr.New(pgerr.InternalError, "cache lookup failed for relation %d", rel.TreeRoot())
	}
	return root, nil
}

// checkedInsert is the INSERT into of the columns names of the rows of the SELECT source that meet check, which names the columns
// as the table does. The rows are computed once, as a volatile default or function would otherwise be drawn for the test and
// again for the row. The text has a WHERE, which the ON CONFLICT clauses after it need.
func checkedInsert(into string, names []string, source, check string) string {
	list := strings.Join(names, ", ")
	return "WITH pqlite_pc(" + list + ") AS MATERIALIZED (" + source + ") " + into + " SELECT " + list + " FROM pqlite_pc WHERE " + check
}

// insertReplay sets e.replay, the Replay of the INSERT of the columns names of rel: the statement's source rows
// in temp.pqlite_r, each with the Vars that the target expressions use as v<k> (the emitter's worklist numbers
// them, as it does for an UPDATE ... FROM), then the target row that Row computes in temp.pqlite_x from one of
// them, then the single-row INSERT that Apply makes of it, with the ON CONFLICT clauses of up. Each text is emitted
// again with the arguments of its own (D9): Row and Updated run with the row id as ?1, so their parameters start at ?2
// when they have one. from is the main statement's FROM, empty for one row of VALUES, which has no source.
func (e *emitter) insertReplay(q *analyze.Query, f *frame, rel *catalog.Class, names []string, exprs []analyze.Expr, from string, up *upsert, spool *Spool) error {
	w := &worklist{name: e.tempName("w1"), frame: f, target: q.ResultRelation}
	rowBase := 0
	if from != "" {
		rowBase = 1
	}
	var xs []string
	var rowArgs []ArgRef
	var err error
	if spool != nil {
		// The spool holds the values of the target columns: the replay's source is that table, and its row is the
		// source row as it stands.
		for i := range exprs {
			xs = append(xs, "w.v"+strconv.Itoa(i+1))
		}
	} else if rowArgs, err = e.scopedFrom(rowBase, func() (err error) {
		e.work = w
		xs, err = e.exprs(exprs)
		e.work = nil
		return err
	}); err != nil {
		return err
	}
	// A DO NOTHING has no parameters: its clauses are those that the main statement has.
	clauses, updated := up.replayClauses, up.updated
	var applyArgs, updatedArgs []ArgRef
	var conflict *Conflict
	if up.update {
		again := func(base int) (u *upsert, args []ArgRef, err error) {
			args, err = e.scopedFrom(base, func() (err error) {
				u, err = e.onConflict(q, f, rel)
				return err
			})
			return u, args, err
		}
		u, args, err := again(0)
		if err != nil {
			return err
		}
		clauses, applyArgs = u.replayClauses, args
		if u, args, err = again(1); err != nil {
			return err
		}
		updated, updatedArgs = u.updated, args[:u.setArgs]
		conflict = &Conflict{Update: u.conflict, UpdateArgs: args}
	}
	list := strings.Join(names, ", ")
	tx, tr := "temp."+e.tempName("x"), "temp."+e.tempName("r")
	// The keys, the indexes and the constraints of a partition are those of its tree.
	target, err := e.treeRootClass(rel)
	if err != nil {
		return err
	}
	check, err := e.partCheck(rel)
	if err != nil {
		return err
	}
	r := &Replay{Rel: target.OID, Cmd: analyze.CmdInsert, Apply: "INSERT INTO " + catalog.PhysTable(rel) + up.alias + " (" + list + ") SELECT " + list + " FROM " + tx,
		Arbiters: up.indexes, Upsert: up.update, Updated: updated, Old: up.old, RowArgs: rowArgs, ApplyArgs: applyArgs, UpdatedArgs: updatedArgs}
	where := ""
	if check != "" {
		r.Part, where = rel.OID, " WHERE "+check
	}
	if up.clauses != "" {
		if where == "" {
			where = " WHERE 1"
		}
		r.Apply += where + clauses + " RETURNING rowid"
		r.OnConflict = true
	} else {
		r.Apply += where
	}
	if conflict != nil {
		conflict.Probe = "INSERT INTO " + catalog.PhysTable(rel) + up.alias + " (" + list + ") SELECT " + list + " FROM " + tx + " WHERE 1" + up.probe + " RETURNING rowid"
		for _, te := range q.OnConflict.Set {
			r.Set = append(r.Set, te.ResNo)
		}
		slices.Sort(r.Set)
		r.Conflict = conflict
	}
	row := "INSERT OR REPLACE INTO " + tx + " (rowid, " + list + ")"
	if from == "" {
		r.Row = row + " VALUES (1, " + strings.Join(xs, ", ") + ")"
		e.replay = r
		return nil
	}
	if spool != nil {
		var source, cols []string
		for i := range exprs {
			n := strconv.Itoa(i + 1)
			source, cols = append(source, "c"+n+" AS v"+n), append(cols, "v"+n)
		}
		r.Source = "SELECT " + strings.Join(append(source, "NULL AS tid"), ", ") + " FROM " + from
		r.Cols = strings.Join(append(cols, "tid"), ", ")
		r.Row = row + " SELECT 1, " + strings.Join(xs, ", ") + " FROM " + tr + " AS w WHERE w.rowid = ?1"
		r.Spool, r.SpoolCols = spool.Into, spool.NCols
		e.replay = r
		return nil
	}
	var cols []string
	r.SourceArgs, err = e.scopedFrom(0, func() error {
		from, where, err := e.fromWhere(q, f)
		if err != nil {
			return err
		}
		var source []string
		for i, v := range w.vars {
			x, err := e.expr(v)
			if err != nil {
				return err
			}
			source = append(source, x+" AS v"+strconv.Itoa(i+1))
			cols = append(cols, "v"+strconv.Itoa(i+1))
		}
		r.Source = "SELECT " + strings.Join(append(source, "NULL AS tid"), ", ") + " FROM " + from
		if where != "" {
			r.Source += " WHERE " + where
		}
		return nil
	})
	if err != nil {
		return err
	}
	r.Cols = strings.Join(append(cols, "tid"), ", ")
	r.Row = row + " SELECT 1, " + strings.Join(xs, ", ") + " FROM " + tr + " AS w WHERE w.rowid = ?1"
	r.Materialize = insertReads(e.scope(), rel.OID)
	if rel.IsPartition && !r.Materialize {
		// A partition is rows of the table of its tree, which a source that reads any table of it reads as well.
		tree, err := e.r.Cat.DescendantsOf(e.ctx, target.OID)
		if err != nil {
			return err
		}
		r.Materialize = insertReads(e.scope(), target.OID) || slices.ContainsFunc(tree, func(c *catalog.Class) bool { return insertReads(e.scope(), c.OID) })
	}
	e.replay = r
	return nil
}

// insertReads says that the source of the INSERT that is the last query of chain, the range table entries other than its
// target and EXCLUDED, and the expressions, and its WITH items, reads the table relid at any depth.
func insertReads(chain []*analyze.Query, relid uint32) bool {
	q := chain[len(chain)-1]
	if slices.ContainsFunc(q.CTEList, func(cte *analyze.CommonTableExpr) bool { return queryReads(cte.Query, relid, chain) }) {
		return true
	}
	for i, rte := range q.RTable {
		if i+1 == q.ResultRelation || q.OnConflict != nil && i+1 == q.OnConflict.ExclRelIndex {
			continue
		}
		if rteReads(rte, relid, chain) {
			return true
		}
	}
	return slices.ContainsFunc(queryExprs(q), func(x analyze.Expr) bool { return exprReads(x, relid, chain) })
}

// resultRelation is the target of an INSERT, UPDATE or DELETE, checked as the executor does after the
// analyzer: a sequence is 42809 (CheckValidResultRel, execMain.c:1086, with no position), and a catalog table
// is 0A000, because a change would not invalidate the catalog caches.
func (e *emitter) resultRelation(q *analyze.Query) (*catalog.Class, error) {
	if q.ResultRelation < 1 || q.ResultRelation > len(q.RTable) {
		return nil, pgerr.New(pgerr.InternalError, "range table index %d of %d", q.ResultRelation, len(q.RTable))
	}
	rel, err := e.r.Cat.Class(e.ctx, q.RTable[q.ResultRelation-1].RelID)
	if err != nil {
		return nil, err
	}
	if rel == nil {
		return nil, pgerr.New(pgerr.InternalError, "cache lookup failed for relation %d", q.RTable[q.ResultRelation-1].RelID)
	}
	switch {
	case rel.Kind == 'S':
		return nil, pgerr.New(pgerr.WrongObjectType, "cannot change sequence \"%s\"", rel.Name)
	case rel.OID < catalog.FirstUnpinnedObjectID:
		return nil, pgerr.Unsupported("a change to the system catalog %s", rel.Name)
	}
	return rel, nil
}

// partitionTarget is the UPDATE or DELETE q of a partition with the condition of its bound added to its WHERE: the
// partition has the rows of the table of its tree that meet it. Other targets are q itself.
func (e *emitter) partitionTarget(q *analyze.Query, rel *catalog.Class) (*analyze.Query, error) {
	if !rel.IsPartition {
		return q, nil
	}
	qual, err := analyze.PartitionQual(e.ctx, e.r.Cat, rel)
	if err != nil || qual == nil {
		return q, err
	}
	analyze.Walk(qual, func(x analyze.Expr) bool {
		if v, ok := x.(*analyze.Var); ok {
			v.RT = q.ResultRelation
		}
		return true
	})
	nq, jt := *q, *q.JoinTree
	if jt.Quals == nil {
		jt.Quals = qual
	} else {
		jt.Quals = &analyze.BoolExpr{Op: analyze.AndExpr, Args: []analyze.Expr{jt.Quals, qual}}
	}
	nq.JoinTree = &jt
	return &nq, nil
}

// setsKeyAbove says that an UPDATE of the columns cols of rel assigns a key of a partition above rel, which may make the row
// leave rel: its row has to meet the partition constraint of rel. A key of rel's own partitions only moves the row below it.
func (e *emitter) setsKeyAbove(rel *catalog.Class, cols []*catalog.Attribute) (bool, error) {
	if !rel.IsPartition {
		return false, nil
	}
	parent, err := e.r.Cat.Class(e.ctx, rel.Parent)
	if err != nil {
		return false, err
	}
	keys, err := e.r.Cat.KeyAttrsAbove(e.ctx, parent)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(cols, func(a *catalog.Attribute) bool { return slices.Contains(keys, a.Num) }), nil
}

// updateCheck is " AND pqlite_partcheck(...)": the partition constraint of the partition rel over the row that the UPDATE of the
// columns cols makes, whose assigned columns are w.v<k> and the others those of the table. rt is the range table index of the
// target in frame f. A partition that takes every row has no check, "".
func (e *emitter) updateCheck(f *frame, rt int, rel *catalog.Class, cols []*catalog.Attribute) (string, error) {
	qual, err := analyze.PartitionQual(e.ctx, e.r.Cat, rel)
	if err != nil || qual == nil {
		return "", err
	}
	analyze.Walk(qual, func(x analyze.Expr) bool {
		if v, ok := x.(*analyze.Var); ok {
			v.RT = rt
		}
		return true
	})
	attrs, err := e.r.Cat.Attributes(e.ctx, rel.OID)
	if err != nil {
		return "", err
	}
	table := catalog.PhysTable(rel)
	saved := e.subst
	e.subst = make(map[varKey]string, len(attrs))
	defer func() { e.subst = saved }()
	for _, a := range attrs {
		if a.IsDropped {
			continue
		}
		v := table + "." + catalog.PhysColumn(rel, a)
		if i := slices.IndexFunc(cols, func(c *catalog.Attribute) bool { return c.Num == a.Num }); i >= 0 {
			v = "w.v" + strconv.Itoa(i+1)
		}
		e.subst[varKey{f, rt, a.Num}] = v
	}
	sql, err := e.expr(qual)
	if err != nil {
		return "", err
	}
	return " AND pqlite_partcheck(" + sql + ")", nil
}

// update is the SQLite text of an UPDATE (plan WP2.6, Part C): the SET list of the target entries over
// the target table, and the other FROM items in SQLite's own UPDATE ... FROM. SQLite evaluates the SET
// list once for every row of the join, so a volatile expression (nextval) cannot have a FROM. With RETURNING
// it is the RETURNING of SQLite (R4), and a worklist when there is a FROM (updateWork).
func (e *emitter) update(q *analyze.Query) ([]Step, error) {
	rel, err := e.resultRelation(q)
	if err != nil {
		return nil, err
	}
	if q, err = e.partitionTarget(q, rel); err != nil {
		return nil, err
	}
	f := &frame{q: q, id: len(e.frames) + 1}
	e.frames = append(e.frames, f)
	defer func() { e.frames = e.frames[:len(e.frames)-1] }()

	cols, exprs, err := e.updateTargets(q, rel)
	if err != nil {
		return nil, err
	}
	keyed, err := e.setsKeyAbove(rel, cols)
	if err != nil {
		return nil, err
	}
	// R20: SQLite evaluates a sub-select of the SET list against the rows that the statement has already
	// changed, where PostgreSQL's sees the table as the statement found it. The values are then computed
	// first, by a SELECT over the whole join tree, and the UPDATE takes them by rowid.
	// The foreign key actions of the update change the referencing tables row by row in SQLite, and at the end of the
	// statement in PostgreSQL, so a sub-select over one of them takes the same path.
	changed := map[uint32]bool{}
	if err := e.changes(q, false, changed); err != nil {
		return nil, err
	}
	// The row that sets a key of a partition above rel has to be tested against the partition constraint, which needs the
	// new values apart from the row: the form of a snapshot has them in w.
	snapshot := keyed || slices.ContainsFunc(exprs, func(x analyze.Expr) bool {
		return slices.ContainsFunc(slices.Collect(maps.Keys(changed)), func(relid uint32) bool { return exprReads(x, relid, e.scope()) })
	})
	if err := e.writeReplay(q, f, rel, cols, exprs); err != nil {
		return nil, err
	}
	check := ""
	if keyed {
		if check, err = e.updateCheck(f, q.ResultRelation, rel, cols); err != nil {
			return nil, err
		}
	}
	if len(q.JoinTree.FromList) > 1 && (len(q.ReturningList) > 0 || slices.ContainsFunc(exprs, isVolatile)) {
		return e.updateWork(q, f, rel, cols, exprs, check)
	}
	xs, err := e.exprs(exprs)
	if err != nil {
		return nil, err
	}
	table := catalog.PhysTable(rel)
	alias := "r" + strconv.Itoa(f.id) + "_" + strconv.Itoa(q.ResultRelation)
	src := q
	if !snapshot {
		// The target is the table of the UPDATE; the other items of the join tree are its FROM.
		others := *q
		jt := *q.JoinTree
		jt.FromList = slices.DeleteFunc(slices.Clone(jt.FromList), func(n analyze.JoinNode) bool {
			ref, ok := n.(*analyze.RangeTblRef)
			return ok && ref.RTIndex == q.ResultRelation
		})
		others.JoinTree = &jt
		src = &others
	}
	from, where, err := e.fromWhere(src, f)
	if err != nil {
		return nil, err
	}
	sets := make([]string, len(cols))
	assigned := map[int16]bool{}
	for i, a := range cols {
		v := xs[i]
		if snapshot {
			v = "w.v" + strconv.Itoa(i+1)
		}
		sets[i] = catalog.PhysColumn(rel, a) + " = " + v
		assigned[a.Num] = true
	}
	self := alias
	if snapshot {
		self = table
	}
	unchecked, err := e.uncheckedSets(rel, assigned, self)
	if err != nil {
		return nil, err
	}
	sets = append(sets, unchecked...)
	ret, pre, err := e.returningClause(q, f, rel)
	if err != nil {
		return nil, err
	}
	if snapshot {
		sel := "SELECT " + alias + ".rowid AS rid"
		for i, x := range xs {
			sel += ", " + x + " AS v" + strconv.Itoa(i+1)
		}
		sel += " FROM " + from
		if where != "" {
			sel += " WHERE " + where
		}
		if check != "" && len(q.JoinTree.FromList) > 1 {
			// A target row that the join finds twice is written once, with the first of its rows as the replay has it, and the
			// check is of that row: the test would otherwise run for each row of the join, those that SQLite drops included.
			cols := "rid"
			for i := range xs {
				cols += ", v" + strconv.Itoa(i+1)
			}
			sel = "SELECT " + cols + ", min(rn) FROM (SELECT " + cols + ", row_number() OVER () AS rn FROM (" + sel + ")) GROUP BY rid"
		}
		return e.write(pre, "UPDATE "+table+" SET "+strings.Join(sets, ", ")+" FROM ("+sel+") AS w WHERE "+table+".rowid = w.rid"+check+ret, ret != ""), nil
	}
	s := "UPDATE " + table + " AS " + alias + " SET " + strings.Join(sets, ", ")
	if from != "" {
		s += " FROM " + from
	}
	if where != "" {
		s += " WHERE " + where
	}
	return e.write(pre, s+ret, ret != ""), nil
}

// writeReplay sets e.replay, the Replay of the UPDATE or DELETE q of frame f on rel: the worklist of the target rows
// as Source, over every item of the join tree, the target included, as the worklist of Part D has it. The SET list
// of an UPDATE, which assigns the expressions set to the columns cols, is computed in Source, on the table as the
// statement found it (R20). Row computes the new row from it and the columns that the statement leaves alone; Apply
// sets the assigned columns and those of a NOT VALID CHECK (R10, R12) from that row. Only Source has parameters.
func (e *emitter) writeReplay(q *analyze.Query, f *frame, rel *catalog.Class, cols []*catalog.Attribute, set []analyze.Expr) error {
	part := rel
	if rel.IsPartition {
		// The keys, the indexes and the constraints of the tree are the root's.
		root, err := e.r.Cat.Class(e.ctx, rel.TreeRoot())
		if err != nil {
			return err
		}
		if root == nil {
			return pgerr.New(pgerr.InternalError, "cache lookup failed for relation %d", rel.TreeRoot())
		}
		rel = root
	}
	refs, err := e.referencedColumns(rel, q.CommandType == analyze.CmdUpdate)
	if err != nil {
		return err
	}
	table := catalog.PhysTable(rel)
	var sel, names []string
	var source string
	args, err := e.scoped(func() error {
		from, where, err := e.fromWhere(q, f)
		if err != nil {
			return err
		}
		xs, err := e.exprs(set)
		if err != nil {
			return err
		}
		for i, x := range xs {
			n := "v" + strconv.Itoa(i+1)
			sel, names = append(sel, x+" AS "+n), append(names, n)
		}
		alias := "r" + strconv.Itoa(f.id) + "_" + strconv.Itoa(q.ResultRelation)
		for _, a := range refs {
			n := "o" + strconv.Itoa(int(a.Num))
			sel, names = append(sel, alias+"."+catalog.PhysColumn(rel, a)+" AS "+n), append(names, n)
		}
		sel, names = append(sel, alias+".rowid AS tid"), append(names, "tid")
		source = "SELECT " + strings.Join(sel, ", ") + " FROM " + from
		if where != "" {
			source += " WHERE " + where
		}
		return nil
	})
	if err != nil {
		return err
	}
	r := &Replay{Rel: rel.OID, Cmd: q.CommandType, Source: source, SourceArgs: args, Cols: strings.Join(names, ", "), Materialize: true,
		Apply: "DELETE FROM " + table + " WHERE rowid = ?1"}
	if q.CommandType == analyze.CmdUpdate {
		if r.Row, r.Apply, err = e.updateRow(rel, cols); err != nil {
			return err
		}
		if keyed, err := e.setsKeyAbove(part, cols); err != nil {
			return err
		} else if keyed {
			qual, err := PartitionQualSQL(e.ctx, e.r.Cat, part)
			if err != nil {
				return err
			}
			if qual != "" {
				r.Part, r.Apply = part.OID, r.Apply+" AND pqlite_partcheck((SELECT "+qual+" FROM temp."+e.tempName("x")+"))"
			}
		}
		for _, a := range cols {
			r.Set = append(r.Set, a.Num)
		}
	}
	e.replay = r
	return nil
}

// updateRow is the Row and the Apply of an UPDATE of the columns cols of rel: the row in temp.pqlite_x takes
// w.v<k> for the k-th assigned column, in the order of cols, and the table's own value for the others. A generated column
// is in neither: SQLite computes it, in temp.pqlite_x as in the table, after any BEFORE ROW trigger; when trigger
// execution lands, NEW.<generated> must be NULL in a BEFORE ROW trigger and assignments to it ignored (pl_exec.c:1005-1020,
// ExecComputeStoredGenerated after ExecBRInsertTriggers).
func (e *emitter) updateRow(rel *catalog.Class, cols []*catalog.Attribute) (row, apply string, err error) {
	attrs, err := e.r.Cat.Attributes(e.ctx, rel.OID)
	if err != nil {
		return "", "", err
	}
	table := catalog.PhysTable(rel)
	var names, vals []string
	for _, a := range attrs {
		if a.IsDropped || a.Generated != 0 {
			continue
		}
		c := catalog.PhysColumn(rel, a)
		v := table + "." + c
		if i := slices.IndexFunc(cols, func(c *catalog.Attribute) bool { return c.Num == a.Num }); i >= 0 {
			v = "w.v" + strconv.Itoa(i+1)
		}
		names, vals = append(names, c), append(vals, v)
	}
	tx, tr := "temp."+e.tempName("x"), "temp."+e.tempName("r")
	assigned := map[int16]bool{}
	var sets []string
	for _, a := range cols {
		assigned[a.Num] = true
		c := catalog.PhysColumn(rel, a)
		sets = append(sets, c+" = (SELECT "+c+" FROM "+tx+")")
	}
	unchecked, err := e.uncheckedColumns(rel)
	if err != nil {
		return "", "", err
	}
	for _, a := range unchecked {
		if !assigned[a.Num] {
			c := catalog.PhysColumn(rel, a)
			sets = append(sets, c+" = (SELECT "+c+" FROM "+tx+")")
		}
	}
	row = "INSERT OR REPLACE INTO " + tx + " (rowid, " + strings.Join(names, ", ") + ") SELECT 1, " + strings.Join(vals, ", ") +
		" FROM " + tr + " AS w CROSS JOIN " + table + " ON " + table + ".rowid = w.tid WHERE w.rowid = ?1"
	return row, "UPDATE " + table + " SET " + strings.Join(sets, ", ") + " WHERE rowid = ?1", nil
}

// referencedColumns are the columns of rel, in attnum order, that a foreign key references: the replay keeps
// their old values for the foreign keys that a changed or deleted row may break (R13). For an UPDATE (own) they are
// also the columns of the foreign keys that rel has, which the replay tests only for a row that changed them
// (RI_FKey_fk_upd_check_required, ri_triggers.c:1505).
func (e *emitter) referencedColumns(rel *catalog.Class, own bool) ([]*catalog.Attribute, error) {
	fks, err := e.r.Cat.ReferencingFKs(e.ctx, rel.OID)
	if err != nil {
		return nil, err
	}
	used := map[int16]bool{}
	for _, fk := range fks {
		for _, n := range fk.FKey {
			used[n] = true
		}
	}
	if own {
		cons, err := e.r.Cat.ConstraintsOf(e.ctx, rel.OID)
		if err != nil {
			return nil, err
		}
		for _, c := range cons {
			if c.Type == 'f' && c.Enforced {
				for _, n := range c.Key {
					used[n] = true
				}
			}
		}
	}
	if len(used) == 0 {
		return nil, nil
	}
	attrs, err := e.r.Cat.Attributes(e.ctx, rel.OID)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(slices.Clone(attrs), func(a *catalog.Attribute) bool { return !used[a.Num] }), nil
}

// uncheckedSets are the assignments "c = self.c" of R10: SQLite checks a CHECK when a column of it is set, and
// PostgreSQL checks every CHECK of a row that is updated, which only matters for a CHECK that a row may break
// (NOT VALID). They are the columns of such a CHECK that the SET list, which has assigned, leaves alone.
func (e *emitter) uncheckedSets(rel *catalog.Class, assigned map[int16]bool, self string) ([]string, error) {
	unchecked, err := e.uncheckedColumns(rel)
	if err != nil {
		return nil, err
	}
	var sets []string
	for _, a := range unchecked {
		if !assigned[a.Num] {
			c := catalog.PhysColumn(rel, a)
			sets = append(sets, c+" = "+self+"."+c)
		}
	}
	return sets, nil
}

// updateWork is an UPDATE ... FROM with RETURNING: SQLite's RETURNING cannot name the columns of the FROM items,
// and a target row that the join finds twice would be reported twice. It is also an UPDATE ... FROM with a volatile
// SET expression, which SQLite would draw once per target row and PostgreSQL per join row. The steps are the
// worklist, the UPDATE of the rows it names and, if there is a RETURNING, the SELECT of its list over them, which
// reads the rows as updated. The worklist
// holds the values of the SET list, computed for every row of the join, as the plan of the join does before ExecUpdate
// ignores the later updates of a target row (nodeModifyTable.c:2567): a volatile expression draws for a join row that the
// worklist then drops. They also come from the table as the statement found it, which R20 needs. The sub-selects of RETURNING over the target are evaluated before the worklist (R21).
func (e *emitter) updateWork(q *analyze.Query, f *frame, rel *catalog.Class, cols []*catalog.Attribute, exprs []analyze.Expr, check string) ([]Step, error) {
	table := catalog.PhysTable(rel)
	w := &worklist{name: e.tempName("w1"), frame: f, target: q.ResultRelation, first: len(exprs)}
	var ret []string
	var pre []Step
	e.work = w
	retArgs, err := e.scoped(func() (err error) {
		ret, pre, err = e.returning(q, f, rel)
		return err
	})
	e.work = nil
	if err != nil {
		return nil, err
	}
	mat, err := e.workStep(q, f, w, exprs)
	if err != nil {
		return nil, err
	}
	sets := make([]string, len(cols))
	assigned := map[int16]bool{}
	for i, a := range cols {
		sets[i] = catalog.PhysColumn(rel, a) + " = w.v" + strconv.Itoa(i+1)
		assigned[a.Num] = true
	}
	unchecked, err := e.uncheckedSets(rel, assigned, table)
	if err != nil {
		return nil, err
	}
	sets = append(sets, unchecked...)
	update := "UPDATE " + table + " SET " + strings.Join(sets, ", ") + " FROM temp." + w.tableName() + " AS w WHERE " + table + ".rowid = w.rid" + check
	steps := append(pre, mat, ExecSQL{SQL: update, Counts: true})
	if len(ret) == 0 {
		return steps, nil
	}
	return append(steps, ExecSQL{SQL: e.workSelect(table, ret), Args: retArgs, Returns: true}), nil
}

// delete is the SQLite text of a DELETE. SQLite has no USING, so with one the rows to delete are the
// rowids that the sub-select over every item of the join tree, the target included, finds. With RETURNING it
// is the RETURNING of SQLite (R4), and a worklist when there is a USING (deleteWork).
func (e *emitter) delete(q *analyze.Query) ([]Step, error) {
	rel, err := e.resultRelation(q)
	if err != nil {
		return nil, err
	}
	if q, err = e.partitionTarget(q, rel); err != nil {
		return nil, err
	}
	f := &frame{q: q, id: len(e.frames) + 1}
	e.frames = append(e.frames, f)
	defer func() { e.frames = e.frames[:len(e.frames)-1] }()

	if err := e.writeReplay(q, f, rel, nil, nil); err != nil {
		return nil, err
	}
	cascade := false
	if rel.Kind == 'r' && !rel.IsPartition {
		fks, err := e.r.Cat.ReferencingFKs(e.ctx, rel.OID)
		if err != nil {
			return nil, err
		}
		cascade = slices.ContainsFunc(fks, func(fk *catalog.Constraint) bool { return fk.RelID == rel.OID && fk.DelType == 'c' })
	}
	if len(q.JoinTree.FromList) > 1 && len(q.ReturningList) > 0 {
		return e.deleteWork(q, f, rel, cascade)
	}
	if cascade {
		return e.deleteCascade(q, f, rel)
	}
	from, where, err := e.fromWhere(q, f)
	if err != nil {
		return nil, err
	}
	ret, pre, err := e.returningClause(q, f, rel)
	if err != nil {
		return nil, err
	}
	if len(q.JoinTree.FromList) == 1 {
		s := "DELETE FROM " + from
		if where != "" {
			s += " WHERE " + where
		}
		return e.write(pre, s+ret, ret != ""), nil
	}
	s := "SELECT r" + strconv.Itoa(f.id) + "_" + strconv.Itoa(q.ResultRelation) + ".rowid FROM " + from
	if where != "" {
		s += " WHERE " + where
	}
	return e.write(pre, "DELETE FROM "+catalog.PhysTable(rel)+" WHERE rowid IN ("+s+")", false), nil
}

// deleteCascade is a DELETE of a table that has a key to itself with ON DELETE CASCADE. SQLite runs the cascade inside the
// statement, so a target row that the cascade of an earlier one has taken is no longer there when the statement reaches
// it, and is neither counted nor returned; PostgreSQL's cascade runs when the statement is done, and finds it deleted. The
// steps are the worklist of the rows to delete, the RETURNING list evaluated for them before the DELETE, which deletes
// them, and the rows and the count of the worklist.
func (e *emitter) deleteCascade(q *analyze.Query, f *frame, rel *catalog.Class) ([]Step, error) {
	table := catalog.PhysTable(rel)
	var sel string
	selArgs, err := e.scoped(func() error {
		from, where, err := e.fromWhere(q, f)
		if err != nil {
			return err
		}
		sel = "SELECT DISTINCT r" + strconv.Itoa(f.id) + "_" + strconv.Itoa(q.ResultRelation) + ".rowid AS rid FROM " + from
		if where != "" {
			sel += " WHERE " + where
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	var ret []string
	var pre []Step
	retArgs, err := e.scoped(func() (err error) {
		if len(q.ReturningList) > 0 {
			ret, pre, err = e.returning(q, f, rel)
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	rows := e.tempName("w1")
	return e.deleteListed(table, rows, ret, retArgs, append(pre, Materialize{SQL: sel, Args: selArgs, Into: rows})), nil
}

// deleteListed is the end of deleteCascade and of deleteWork of such a table: the table rows has the rowids of the target rows
// in rid, and the steps so far make it; ret is the RETURNING list, which reads the target as table.column.
func (e *emitter) deleteListed(table, rows string, ret []string, retArgs []ArgRef, steps []Step) []Step {
	kept := e.tempName("w2")
	del := ExecSQL{SQL: "DELETE FROM " + table + " WHERE rowid IN (SELECT rid FROM temp." + rows + ")"}
	if len(ret) == 0 {
		return append(steps, del, ExecSQL{SQL: "DELETE FROM temp." + rows, Counts: true})
	}
	cols, names := make([]string, len(ret)), make([]string, len(ret))
	for i, x := range ret {
		names[i] = "c" + strconv.Itoa(i+1)
		cols[i] = x + " AS " + names[i]
	}
	steps = append(steps, Materialize{
		SQL:  "SELECT " + table + ".rowid AS rid, " + strings.Join(cols, ", ") + " FROM " + table + " WHERE " + table + ".rowid IN (SELECT rid FROM temp." + rows + ") ORDER BY " + table + ".rowid",
		Args: retArgs, Into: kept,
	})
	return append(steps, del, ExecSQL{SQL: "SELECT " + strings.Join(names, ", ") + " FROM temp." + kept + " ORDER BY rid", Returns: true, Counts: true})
}

// deleteWork is a DELETE ... USING with RETURNING: the worklist of the rows to delete, and the DELETE of the rows
// it names, with the RETURNING of SQLite (R4), which reads the columns of the USING items from the worklist by rowid.
// It is one statement of SQLite, in rowid order, so a DELETE that fails (a foreign key) has sent no row. cascade says that the
// table has a key to itself with ON DELETE CASCADE (deleteCascade).
func (e *emitter) deleteWork(q *analyze.Query, f *frame, rel *catalog.Class, cascade bool) ([]Step, error) {
	table := catalog.PhysTable(rel)
	w := &worklist{name: e.tempName("w1"), frame: f, target: q.ResultRelation, rowid: table + ".rowid"}
	var ret []string
	var pre []Step
	e.work = w
	retArgs, err := e.scoped(func() (err error) {
		ret, pre, err = e.returning(q, f, rel)
		return err
	})
	e.work = nil
	if err != nil {
		return nil, err
	}
	mat, err := e.workStep(q, f, w, nil)
	if err != nil {
		return nil, err
	}
	if cascade {
		// A table with a key to itself with ON DELETE CASCADE: the rows are those of the worklist, as in deleteCascade.
		return e.deleteListed(table, w.tableName(), ret, retArgs, append(pre, mat)), nil
	}
	del := "DELETE FROM " + table + " WHERE rowid IN (SELECT rid FROM temp." + w.tableName() + ") RETURNING " + strings.Join(ret, ", ")
	return append(pre, mat, ExecSQL{SQL: del, Args: retArgs, Returns: true, Counts: true}), nil
}

// uncheckedColumns are the columns, in attnum order, that a CHECK of rel which is not validated reads.
func (e *emitter) uncheckedColumns(rel *catalog.Class) ([]*catalog.Attribute, error) {
	cons, err := e.r.Cat.ConstraintsOf(e.ctx, rel.OID)
	if err != nil {
		return nil, err
	}
	used := map[int16]bool{}
	for _, c := range cons {
		if c.Type != 'c' || !c.Enforced || c.Validated {
			continue
		}
		n, err := analyze.UnmarshalNode(c.Bin)
		if err != nil {
			return nil, err
		}
		x, ok := n.(analyze.Expr)
		if !ok {
			return nil, pgerr.New(pgerr.InternalError, "conbin of constraint %d is a %T", c.OID, n)
		}
		analyze.Walk(x, func(x analyze.Expr) bool {
			if v, ok := x.(*analyze.Var); ok && v.LevelsUp == 0 {
				used[v.Att] = true
			}
			return true
		})
	}
	if len(used) == 0 {
		return nil, nil
	}
	attrs, err := e.r.Cat.Attributes(e.ctx, rel.OID)
	if err != nil {
		return nil, err
	}
	// SQLite computes a generated column, and refuses to have it set.
	return slices.DeleteFunc(slices.Clone(attrs), func(a *catalog.Attribute) bool { return !used[a.Num] || a.Generated != 0 }), nil
}

// exprReads says that x, an expression of the last query of chain (the queries from the outermost to the one that has
// x), holds a sub-SELECT that reads the table relid, at any depth.
func exprReads(x analyze.Expr, relid uint32, chain []*analyze.Query) bool {
	found := false
	analyze.Walk(x, func(n analyze.Expr) bool {
		if s, ok := n.(*analyze.SubLink); ok {
			found = found || queryReads(s.Subselect, relid, chain)
		}
		return !found
	})
	return found
}

// queryReads says that q, or a sub-select or WITH item of it, has the table relid in its range table, or refers to a
// WITH item that does. outer is the chain of the queries that q is in, which a reference to a WITH item finds the item
// in, CTELevelsUp levels up (GetCTEForRTE, parse_relation.c:2127); the item sees the queries up to the one that has it.
func queryReads(q *analyze.Query, relid uint32, outer []*analyze.Query) bool {
	chain := append(outer[:len(outer):len(outer)], q)
	if slices.ContainsFunc(q.CTEList, func(cte *analyze.CommonTableExpr) bool { return queryReads(cte.Query, relid, chain) }) {
		return true
	}
	for _, rte := range q.RTable {
		if rteReads(rte, relid, chain) {
			return true
		}
	}
	return slices.ContainsFunc(queryExprs(q), func(x analyze.Expr) bool { return exprReads(x, relid, chain) })
}

// rteReads says that the range table entry rte of the last query of chain reads the table relid. A recursive item that
// reads itself is not followed: its other reads are in the item.
func rteReads(rte *analyze.RangeTblEntry, relid uint32, chain []*analyze.Query) bool {
	switch rte.Kind {
	case analyze.RTERelation:
		return rte.RelID == relid
	case analyze.RTESubquery:
		return queryReads(rte.Subquery, relid, chain)
	case analyze.RTECTE:
		i := len(chain) - 1 - rte.CTELevelsUp
		if rte.SelfReference || i < 0 {
			return false
		}
		for _, cte := range chain[i].CTEList {
			if cte.Name == rte.CTEName {
				// The rows of a data-modifying item are its RETURNING rows, which are in a table of their own.
				return cte.Query.CommandType == analyze.CmdSelect && queryReads(cte.Query, relid, chain[:i+1])
			}
		}
	}
	return false
}
