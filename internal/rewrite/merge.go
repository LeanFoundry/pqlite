package rewrite

import (
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/LeanFoundry/pqlite/internal/analyze"
	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgfunc"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
)

// merge is the Merge of a MERGE q, which dml.Merge runs: the join of the target and the source as the worklist, read
// before any row is written, with the WHEN clause that takes each row (transform_MERGE_to_join, prepjointree.c: the
// target on the left and the source on the right, a FULL join if there are clauses for NOT MATCHED BY SOURCE and for NOT
// MATCHED BY TARGET, a LEFT join for the first only, a RIGHT join for the second only, else an inner join), and for each
// clause the texts that compute and write a row. The clauses see the row as the worklist has it: the columns of the source
// that they read are w.v<k>, those of the target are read from its row, which the UPDATE has not changed yet, because a
// target row is changed once.
//
// RETURNING is a text for each clause that runs after the row is written (mergeReturn).
//
// What MERGE does not do yet is 0A000: WITH, and a key of the table to itself that a DELETE or UPDATE
// of one row carries to others, which SQLite does at once and PostgreSQL at the end of the statement.
func (e *emitter) merge(q *analyze.Query) (m *Merge, err error) {
	before := e.callsPL
	e.callsPL = false
	defer func() {
		if err == nil && e.callsPL {
			m, err = nil, unsupported("calling a PL/pgSQL function in MERGE")
		}
		e.callsPL = e.callsPL || before
	}()
	if q.HasModifyingCTE || len(q.CTEList) > 0 {
		return nil, unsupported("WITH in MERGE")
	}
	rel, err := e.resultRelation(q)
	if err != nil {
		return nil, err
	}
	m = &Merge{Rel: rel.OID}
	outer := e.snap // the copies of a WITH statement, which the worklist and the actions read
	var bySource, byTarget bool
	var ops int16
	for _, a := range q.MergeActionList {
		// A DO NOTHING clause does not make the join an outer one (transform_MERGE_to_join, prepjointree.c:222).
		if a.CommandType != analyze.CmdNothing {
			switch a.MatchKind {
			case analyze.MergeNotMatchedSrc:
				bySource = true
			case analyze.MergeNotMatchedTgt:
				byTarget = true
			}
		}
		switch a.CommandType {
		case analyze.CmdInsert:
			ops |= catalog.TriggerTypeInsert
			m.Insert = true
		case analyze.CmdUpdate:
			ops |= catalog.TriggerTypeUpdate
			m.Update = true
			for _, te := range a.TargetList {
				if !slices.Contains(m.Set, te.ResNo) {
					m.Set = append(m.Set, te.ResNo)
				}
			}
		case analyze.CmdDelete:
			ops |= catalog.TriggerTypeDelete
			m.Drop = true
		}
	}
	if rel.IsPartition {
		// A row put into a partition, or given a key that another partition takes, has to meet its partition constraint.
		m.Part = rel.OID
	}
	reach, err := e.mergeKeys(rel, ops, m)
	if err != nil {
		return nil, err
	}

	// The frame is the statement with its join, which the emitter reads to place the sub-selects of the source.
	jt := analyze.JoinInner
	switch {
	case bySource && byTarget:
		jt = analyze.JoinFull
	case bySource:
		jt = analyze.JoinLeft
	case byTarget:
		jt = analyze.JoinRight
	}
	target := &analyze.RangeTblRef{RTIndex: q.MergeTargetRelation}
	join := &analyze.JoinExpr{JoinType: jt, Larg: target, Rarg: q.JoinTree.FromList[0], Quals: q.MergeJoinCondition}
	fq := *q
	fq.JoinTree = &analyze.FromExpr{FromList: []analyze.JoinNode{join}}
	f := &frame{q: &fq, id: len(e.frames) + 1}
	e.frames = append(e.frames, f)
	defer func() { e.frames = e.frames[:len(e.frames)-1] }()

	w := &worklist{name: e.tempName("r"), frame: f, target: q.MergeTargetRelation}
	tx, tr := "temp."+e.tempName("x"), "temp."+e.tempName("r")
	table := catalog.PhysTable(rel)
	alias := "r" + strconv.Itoa(f.id) + "_" + strconv.Itoa(q.MergeTargetRelation)
	to := "temp." + e.tempName("o")
	m.Cols = len(q.ReturningList)
	m.Old = m.Cols > 0 && (m.Update || m.Drop)
	if m.beforeRow {
		// The code of a BEFORE ROW trigger may write what a sub-select of the SET list, the INSERT values or the RETURNING list
		// reads for a later row, which PostgreSQL's snapshot does not show: the sub-selects that read no row are evaluated before
		// the first row (InitPlan), and the tables that the others read are copied (returningInit and returningSnaps, as for the
		// RETURNING of an INSERT, UPDATE or DELETE). The join (Fill) reads the tables as they are.
		var exprs []analyze.Expr
		for _, a := range q.MergeActionList {
			for _, te := range a.TargetList {
				exprs = append(exprs, te.Expr)
			}
		}
		for _, te := range q.ReturningList {
			exprs = append(exprs, te.Expr)
		}
		if m.Init, err = e.returningInit(exprs, rel); err != nil {
			return nil, err
		}
		snaps, err := e.returningSnaps(exprs, rel)
		if err != nil {
			return nil, err
		}
		m.Init = append(m.Init, snaps...)
	}
	for _, a := range q.MergeActionList {
		act := MergeAct{Cmd: a.CommandType}
		switch a.CommandType {
		case analyze.CmdInsert:
			if err := e.mergeInsert(q, f, w, rel, reach, a, &act, tx, tr); err != nil {
				return nil, err
			}
		case analyze.CmdUpdate:
			if err := e.mergeUpdate(q, f, w, rel, reach, a, &act, table, alias, tx, tr); err != nil {
				return nil, err
			}
		case analyze.CmdDelete:
			act.Apply = "DELETE FROM " + table + " WHERE rowid = ?1"
		}
		if m.Cols > 0 && a.CommandType != analyze.CmdNothing {
			if err := e.mergeReturn(q, f, w, rel, reach, a, &act, table, tr, to); err != nil {
				return nil, err
			}
		}
		m.Acts = append(m.Acts, act)
	}
	e.snap = outer

	// The worklist: the target row, the clause, and the columns that the clauses took. The source side carries a column
	// of its own, NULL for a target row that no source row joined, which a source of NULLs does not tell. fill is the
	// INSERT of rows from the join that from gives (the text of the join and what follows it).
	cols := "tid, act"
	fill := func(from func(tgt, source, on string) string, tail string) (string, []ArgRef, error) {
		var text string
		args, err := e.scoped(func() error {
			tgt, err := e.rangeTblRef(f, target)
			if err != nil {
				return err
			}
			src, _, err := e.fromItem(f, join.Rarg, false, new([]string))
			if err != nil {
				return err
			}
			if src == "" {
				return unsupported("a LATERAL sub-select as the data source of MERGE")
			}
			on, err := e.expr(q.MergeJoinCondition)
			if err != nil {
				return err
			}
			tid := alias + ".rowid"
			var cases strings.Builder
			for i, a := range q.MergeActionList {
				var when string
				switch a.MatchKind {
				case analyze.MergeMatched:
					when = tid + " IS NOT NULL AND pqp.p IS NOT NULL"
				case analyze.MergeNotMatchedSrc:
					when = tid + " IS NOT NULL AND pqp.p IS NULL"
				default:
					when = tid + " IS NULL"
				}
				if a.Qual != nil {
					qual, err := e.expr(a.Qual)
					if err != nil {
						return err
					}
					when += " AND (" + qual + ")"
				}
				cases.WriteString(" WHEN " + when + " THEN " + strconv.Itoa(i+1))
			}
			sel := tid + ", CASE" + cases.String() + " ELSE 0 END"
			cols = "tid, act"
			for i, v := range w.vars {
				x, err := e.expr(v)
				if err != nil {
					return err
				}
				n := strconv.Itoa(i + 1)
				sel += ", " + x
				cols += ", v" + n
			}
			text = "INSERT INTO " + tr + " (" + cols + ") SELECT " + sel + " FROM " + from(tgt, "("+src+" CROSS JOIN (SELECT 1 AS p) AS pqp)", on) + tail
			return nil
		})
		return text, args, err
	}
	// SQLite runs a RIGHT or FULL JOIN of a target and a source with a condition on a key as a scan of the target for
	// each row of the source (hours at 200,000 rows), where a LEFT JOIN from the source looks the target up by its key. So
	// the rows of a RIGHT join are read as a LEFT join of the source to the target, and those of a FULL join in two
	// parts: that, and the target rows that no row of the first part has (the second, with the source side empty).
	tid := alias + ".rowid"
	inner := func(tgt, source, on string) string {
		return tgt + map[byte]string{analyze.JoinInner: " JOIN ", analyze.JoinLeft: " LEFT JOIN "}[jt] + source + " ON " + on
	}
	switch jt {
	case analyze.JoinRight, analyze.JoinFull:
		inner = func(tgt, source, on string) string { return source + " LEFT JOIN " + tgt + " ON " + on }
	}
	m.Fill, m.FillArgs, err = fill(inner, "")
	if err == nil && jt == analyze.JoinFull {
		m.Unmatched, m.UnmatchedArgs, err = fill(func(tgt, source, on string) string { return tgt + " LEFT JOIN " + source + " ON 0" },
			" WHERE "+tid+" NOT IN (SELECT tid FROM "+tr+" WHERE tid IS NOT NULL)")
	}
	m.Create = cols
	return m, err
}

// mergeKeys sets m.Keys, m.Triggers and m.KeyCols, and refuses a key to itself
// that cascades, and a cascade of its own deletes or updates that comes back to it. It returns the tables that the
// actions change (the target, and those that its foreign keys carry a delete or update to), which an action must not read:
// SQLite carries a cascade out at once and PostgreSQL at the end of the statement.
//
// The keys are put off for the rows when the target is a child, when a cascade of it reaches other tables (their keys
// are tested at the end, where SQLite would refuse a row at once with no detail), or when a NO ACTION key references it and
// an action takes rows from it, so that a row that is gone for a moment is no violation (PostgreSQL tests them at the end of the
// statement). A RESTRICT key is never put off and so cannot be tested that way: with keys put off it is 0A000, and
// without them SQLite refuses the row of the key at once (dml.Merge gives its error).
func (e *emitter) mergeKeys(rel *catalog.Class, ops int16, m *Merge) (map[uint32]bool, error) {
	trs, err := e.r.Cat.TriggersOf(e.ctx, rel.OID)
	if err != nil {
		return nil, err
	}
	m.Triggers = slices.ContainsFunc(trs, func(tr *catalog.Trigger) bool { return tr.Fires(ops) })
	m.beforeRow = slices.ContainsFunc(trs, func(tr *catalog.Trigger) bool {
		return tr.Type&(catalog.TriggerTypeRow|catalog.TriggerTypeBefore) == catalog.TriggerTypeRow|catalog.TriggerTypeBefore && tr.Fires(ops)
	})
	if rel.Kind == 'p' {
		// The row triggers of the partitions fire for the rows of the table (the table has none): for the events of the
		// actions, and for those of INSERT and DELETE too when an UPDATE action may move a row to another partition, by
		// assigning a partition key or by a BEFORE UPDATE trigger of a partition that has more than a change of its row.
		keys, err := e.r.Cat.KeyAttrsBelow(e.ctx, rel.OID)
		if err != nil {
			return nil, err
		}
		parts, err := e.r.Cat.LeavesOf(e.ctx, rel.OID)
		if err != nil {
			return nil, err
		}
		var ptrs []*catalog.Trigger
		for _, part := range parts {
			trs, err := e.r.Cat.TriggersOf(e.ctx, part.OID)
			if err != nil {
				return nil, err
			}
			ptrs = append(ptrs, trs...)
		}
		ev := ops
		if ops&catalog.TriggerTypeUpdate != 0 && (slices.ContainsFunc(m.Set, func(n int16) bool { return slices.Contains(keys, n) }) ||
			slices.ContainsFunc(ptrs, func(tr *catalog.Trigger) bool { return tr.MovesRow() })) {
			ev |= catalog.TriggerTypeInsert | catalog.TriggerTypeUpdate | catalog.TriggerTypeDelete
		}
		m.Triggers = m.Triggers || slices.ContainsFunc(ptrs, func(tr *catalog.Trigger) bool { return tr.Type&catalog.TriggerTypeRow != 0 && tr.Fires(ev) })
		m.beforeRow = m.beforeRow || slices.ContainsFunc(ptrs, func(tr *catalog.Trigger) bool {
			return tr.Type&(catalog.TriggerTypeRow|catalog.TriggerTypeBefore) == catalog.TriggerTypeRow|catalog.TriggerTypeBefore && tr.Fires(ev)
		})
	}
	// The keys of a partition are those of its table.
	keyRel := rel
	if rel.IsPartition {
		if keyRel, err = e.r.Cat.Class(e.ctx, rel.TreeRoot()); err != nil {
			return nil, err
		}
		if keyRel == nil {
			return nil, pgerr.New(pgerr.InternalError, "cache lookup failed for relation %d", rel.TreeRoot())
		}
	}
	m.KeyRel = keyRel.OID
	keyCols, err := e.referencedColumns(keyRel, true)
	if err != nil {
		return nil, err
	}
	for _, a := range keyCols {
		m.KeyCols = append(m.KeyCols, a.Num)
	}
	cons, err := e.r.Cat.ConstraintsOf(e.ctx, keyRel.OID)
	if err != nil {
		return nil, err
	}
	refs, err := e.r.Cat.ReferencingFKs(e.ctx, keyRel.OID)
	if err != nil {
		return nil, err
	}
	reach := map[uint32]bool{keyRel.OID: true}
	var restrict, noAction bool
	for _, fk := range refs {
		if fk.RelID == keyRel.OID && (strings.IndexByte("ar", fk.DelType) < 0 || strings.IndexByte("ar", fk.UpdType) < 0) {
			return nil, unsupported("MERGE on a table with a foreign key to itself that cascades")
		}
		for _, del := range []bool{true, false} {
			if del && !m.Drop || !del && !m.Update {
				continue
			}
			action := fk.UpdType
			if del {
				action = fk.DelType
			}
			restrict, noAction = restrict || action == 'r', noAction || action == 'a'
			into := map[uint32]bool{}
			switch action {
			case 'c':
				err = e.cascades(fk.RelID, del, into)
			case 'n', 'd':
				err = e.cascades(fk.RelID, false, into)
			}
			if err != nil {
				return nil, err
			}
			if into[keyRel.OID] {
				return nil, unsupported("MERGE on a table that the cascades of its own foreign keys reach")
			}
			maps.Copy(reach, into)
		}
	}
	m.Keys = noAction || len(reach) > 1 || slices.ContainsFunc(cons, func(c *catalog.Constraint) bool { return c.Type == 'f' })
	if restrict && m.Keys {
		return nil, unsupported("a foreign key with RESTRICT in a MERGE on a table whose other foreign keys are put off")
	}
	m.Tables = slices.Sorted(maps.Keys(reach))
	return reach, nil
}

// mergeReads refuses an action that reads in a sub-select a table that the statement changes (reach: the target, and the
// tables that the cascades of its foreign keys change), or calls a SQL function that may: the sub-select would see the rows
// that the statement has changed, where PostgreSQL's sees the tables as the statement found them, and a function that is
// not VOLATILE sees them so as well. A volatile function sees what the statement has written so far, as in PostgreSQL,
// except for what a cascade has changed. where says which part of the statement it is (the text of the error).
func (e *emitter) mergeReads(rel *catalog.Class, reach map[uint32]bool, exprs []analyze.Expr, where string) error {
	// The tables of a partition tree are one table of SQLite: what an action writes to a partition, a sub-select of another
	// member of the tree, or of the partitioned table, sees.
	tree := map[uint32]bool{rel.OID: true}
	if rel.Kind == 'p' || rel.IsPartition {
		all, err := e.r.Cat.DescendantsOf(e.ctx, rel.TreeRoot())
		if err != nil {
			return err
		}
		tree[rel.TreeRoot()] = true
		for _, c := range all {
			tree[c.OID] = true
		}
	}
	reads := maps.Clone(reach)
	maps.Copy(reads, tree)
	for _, relid := range slices.Sorted(maps.Keys(reads)) {
		if slices.ContainsFunc(exprs, func(x analyze.Expr) bool { return exprReads(x, relid, e.scope()) }) {
			if tree[relid] {
				return unsupported("a sub-select of the target in " + where)
			}
			return unsupported("a sub-select of a table that a foreign key of the target changes in " + where)
		}
	}
	var err error
	for _, x := range exprs {
		analyze.Walk(x, func(n analyze.Expr) bool {
			f, ok := n.(*analyze.FuncExpr)
			if !ok || err != nil {
				return err == nil
			}
			if _, _, builtin := pgfunc.Lookup(int32(f.FuncID)); builtin {
				return true
			}
			var p *catalog.Proc
			if p, err = e.r.Cat.Proc(e.ctx, f.FuncID); err != nil || p == nil || p.Lang != pgoid.SQLlanguageId {
				return err == nil
			}
			switch {
			case p.Volatile != 'v':
				err = unsupported("calling a STABLE or IMMUTABLE SQL function in " + where)
			case len(reach) > 1:
				err = unsupported("calling a SQL function in a MERGE on a table whose foreign keys change others")
			}
			return err == nil
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// mergeInsert is the Row and the Apply of the INSERT action a: the values go into temp.pqlite_x from the row ?1 of the
// worklist, and the row is inserted from there.
func (e *emitter) mergeInsert(q *analyze.Query, f *frame, w *worklist, rel *catalog.Class, reach map[uint32]bool, a *analyze.MergeAction, act *MergeAct, tx, tr string) error {
	ins := &analyze.Query{CommandType: analyze.CmdInsert, TargetList: a.TargetList, Override: a.Override, RTable: q.RTable, ResultRelation: q.MergeTargetRelation}
	cols, exprs, err := e.insertTargets(ins, rel)
	if err != nil {
		return err
	}
	if len(cols) == 0 {
		return unsupported("INSERT of rows into a table without columns")
	}
	if err := e.mergeReads(rel, reach, exprs, "a MERGE action"); err != nil {
		return err
	}
	names := make([]string, len(cols))
	for i, c := range cols {
		names[i] = catalog.PhysColumn(rel, c)
	}
	list := strings.Join(names, ", ")
	var xs []string
	act.RowArgs, err = e.scopedFrom(1, func() (err error) {
		e.work = w
		defer func() { e.work = nil }()
		xs, err = e.exprs(exprs)
		return err
	})
	if err != nil {
		return err
	}
	act.Row = "INSERT OR REPLACE INTO " + tx + " (rowid, " + list + ") SELECT 1, " + strings.Join(xs, ", ") + " FROM " + tr + " AS w WHERE w.rowid = ?1"
	act.Apply = "INSERT INTO " + catalog.PhysTable(rel) + " (" + list + ") SELECT " + list + " FROM " + tx
	check, err := e.partCheck(rel)
	if check != "" {
		act.Apply += " WHERE " + check
	}
	return err
}

// mergeUpdate is the Row and the Apply of the UPDATE action a: the new row in temp.pqlite_x is the target row with the
// assigned columns replaced by the values of the SET list, which read the row ?1 of the worklist and the target row, and
// the table is updated from there at the rowid ?1 (updateRow does the same for the SET list that the worklist holds).
func (e *emitter) mergeUpdate(q *analyze.Query, f *frame, w *worklist, rel *catalog.Class, reach map[uint32]bool, a *analyze.MergeAction, act *MergeAct, table, alias, tx, tr string) error {
	cols, exprs, err := e.setTargets(a.TargetList, rel, q.MergeTargetRelation)
	if err != nil {
		return err
	}
	if err := e.mergeReads(rel, reach, exprs, "a MERGE action"); err != nil {
		return err
	}
	var xs []string
	act.RowArgs, err = e.scopedFrom(1, func() (err error) {
		e.work = w
		defer func() { e.work = nil }()
		xs, err = e.exprs(exprs)
		return err
	})
	if err != nil {
		return err
	}
	attrs, err := e.r.Cat.Attributes(e.ctx, rel.OID)
	if err != nil {
		return err
	}
	var names, vals []string
	for _, at := range attrs {
		if at.IsDropped || at.Generated != 0 {
			continue
		}
		c := catalog.PhysColumn(rel, at)
		v := alias + "." + c
		if i := slices.IndexFunc(cols, func(c *catalog.Attribute) bool { return c.Num == at.Num }); i >= 0 {
			v = xs[i]
		}
		names, vals = append(names, c), append(vals, v)
	}
	var sets []string
	assigned := map[int16]bool{}
	for _, c := range cols {
		assigned[c.Num] = true
		n := catalog.PhysColumn(rel, c)
		sets = append(sets, n+" = (SELECT "+n+" FROM "+tx+")")
	}
	unchecked, err := e.uncheckedColumns(rel)
	if err != nil {
		return err
	}
	for _, c := range unchecked {
		if !assigned[c.Num] {
			n := catalog.PhysColumn(rel, c)
			sets = append(sets, n+" = (SELECT "+n+" FROM "+tx+")")
		}
	}
	act.Row = "INSERT OR REPLACE INTO " + tx + " (rowid, " + strings.Join(names, ", ") + ") SELECT 1, " + strings.Join(vals, ", ") +
		" FROM " + tr + " AS w CROSS JOIN " + table + " AS " + alias + " ON " + alias + ".rowid = w.tid WHERE w.rowid = ?1"
	act.Apply = "UPDATE " + table + " SET " + strings.Join(sets, ", ") + " WHERE rowid = ?1"
	// The row that sets a key above the target may leave it.
	keyed, err := e.setsKeyAbove(rel, cols)
	if err != nil || !keyed {
		return err
	}
	qual, err := PartitionQualSQL(e.ctx, e.r.Cat, rel)
	if qual != "" {
		act.Apply += " AND pqlite_partcheck((SELECT " + qual + " FROM " + tx + "))"
	}
	return err
}

// mergeRet is what the RETURNING list reads while the Return text of the action action is emitted: the text of each column
// of the target of the MERGE (the range table entry target of frame) as OLD (1), as NEW (2) and by its name (0).
type mergeRet struct {
	frame  *frame
	target int
	action string
	cols   [3]map[int16]string
}

// mergeReturn is the Save and the Return of the clause a that has the action act, and for a clause that updates or deletes the
// Save: the target row goes into temp.pqlite_o before it is written, and the list reads it as OLD, and the target row after it
// as NEW (UPDATE), or the row that Apply has inserted, which SQLite names last_insert_rowid() (INSERT). What the clause does
// not have is NULL: OLD of an INSERT and NEW of a DELETE. A plain column is NEW, and OLD for a DELETE, as ExecProcessReturning
// reads it (nodeModifyTable.c:289). The list is emitted for each clause, where PostgreSQL has it once, because it reads
// the columns of that clause's row; merge_action() is the clause's text.
func (e *emitter) mergeReturn(q *analyze.Query, f *frame, w *worklist, rel *catalog.Class, reach map[uint32]bool, a *analyze.MergeAction, act *MergeAct, table, tr, to string) error {
	exprs := make([]analyze.Expr, len(q.ReturningList))
	for i, te := range q.ReturningList {
		exprs[i] = te.Expr
	}
	if err := e.mergeReads(rel, reach, exprs, "the RETURNING list of a MERGE"); err != nil {
		return err
	}
	attrs, err := e.r.Cat.Attributes(e.ctx, rel.OID)
	if err != nil {
		return err
	}
	r := &mergeRet{frame: f, target: q.MergeTargetRelation, cols: [3]map[int16]string{{}, {}, {}}}
	var names []string
	for _, at := range attrs {
		if at.IsDropped {
			continue
		}
		c := catalog.PhysColumn(rel, at)
		if at.Generated == 0 {
			names = append(names, c)
		}
		old, cur := "pqo."+c, "pqn."+c
		switch a.CommandType {
		case analyze.CmdInsert:
			old = "NULL"
		case analyze.CmdDelete:
			cur = "NULL"
		}
		r.cols[1][at.Num], r.cols[2][at.Num], r.cols[0][at.Num] = old, cur, cur
		if a.CommandType == analyze.CmdDelete {
			r.cols[0][at.Num] = old
		}
	}
	var base int
	var from string
	switch a.CommandType {
	case analyze.CmdInsert:
		r.action = "INSERT"
		from = tr + " AS w CROSS JOIN " + table + " AS pqn ON pqn.rowid = last_insert_rowid()"
	case analyze.CmdUpdate:
		r.action, base = "UPDATE", 1
		from = tr + " AS w CROSS JOIN " + to + " AS pqo CROSS JOIN " + table + " AS pqn ON pqn.rowid = ?2"
	default:
		r.action = "DELETE"
		from = tr + " AS w CROSS JOIN " + to + " AS pqo"
	}
	if a.CommandType != analyze.CmdInsert {
		list := strings.Join(names, ", ")
		act.Save = "INSERT OR REPLACE INTO " + to + " (rowid, " + list + ") SELECT 1, " + list + " FROM " + table + " WHERE rowid = ?1"
	}
	var xs []string
	act.ReturnArgs, err = e.scopedFrom(1+base, func() (err error) {
		e.work, e.ret = w, r
		defer func() { e.work, e.ret = nil, nil }()
		xs, err = e.exprs(exprs)
		return err
	})
	if err != nil {
		return err
	}
	act.Return = "SELECT " + strings.Join(xs, ", ") + " FROM " + from + " WHERE w.rowid = ?1"
	return nil
}

// mergePlan is the Plan of the MERGE q.
func (e *emitter) mergePlan(q *analyze.Query) (*Plan, error) {
	m, err := e.merge(q)
	if err != nil {
		return nil, err
	}
	p := &Plan{Merge: m, ParamTypes: e.paramTypes, Tag: "MERGE", Writes: true}
	if len(q.ReturningList) > 0 {
		if p.Result, err = e.columns(q.ReturningList, nil); err != nil {
			return nil, err
		}
	}
	p.Changes = m.changes()
	return p, nil
}

// changes is Plan.Changes of the MERGE m: what it did to its target, for the error of a foreign key that it breaks.
func (m *Merge) changes() []Change {
	if !m.Keys {
		return nil
	}
	c := Change{Rel: m.KeyRel, Enters: -1, Leaves: -1}
	if m.Insert || m.Update {
		c.Enters = 0
	}
	if m.Update || m.Drop {
		c.Leaves = 0
	}
	return []Change{c}
}
