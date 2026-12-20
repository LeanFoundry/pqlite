package ddl

import (
	"context"
	"fmt"
	"slices"

	"github.com/LeanFoundry/pqlite/internal/analyze"
	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/rewrite"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// tempNamespace is AccessTempTableNamespace (namespace.c:4363): the OID of the session's temp
// schema, which InitTemp creates the first time. The statement's search path is resolved again, so
// that its names, its analyzers and pg_temp see the new schema.
func tempNamespace(ctx context.Context, x *Ctx) (uint32, error) {
	if x.Path.Temp != 0 {
		return x.Path.Temp, nil
	}
	if x.InitTemp == nil {
		return 0, notYetPlural("temporary tables")
	}
	nsp, err := x.InitTemp(ctx)
	if err != nil {
		return 0, err
	}
	p, err := x.Tx.ResolveSearchPath(ctx, x.Names, x.User, nsp)
	if err != nil {
		return 0, err
	}
	x.Path = p
	analyzer := x.Analyzer
	x.Analyzer = func() *analyze.Analyzer { a := analyzer(); a.Path = x.Path; return a }
	return nsp, nil
}

// adjustPersistence is RangeVarAdjustRelationPersistence (namespace.c:846): a permanent relation in
// the session's temp schema becomes temporary, and the other combinations of persistence and schema
// fail.
func adjustPersistence(ctx context.Context, x *Ctx, rv *nodes.RangeVar, nsp uint32) error {
	own := nsp == x.Path.Temp
	other := false
	if !own {
		var err error
		if other, err = isTempSchema(ctx, x, nsp); err != nil {
			return err
		}
	}
	const inOther = "cannot create relations in temporary schemas of other sessions"
	switch rv.Relpersistence {
	case 't':
		if other {
			return pgerr.New(pgerr.InvalidTableDefinition, inOther)
		}
		if !own {
			return pgerr.New(pgerr.InvalidTableDefinition, "cannot create temporary relation in non-temporary schema")
		}
	case 'u':
		if own || other {
			return pgerr.New(pgerr.InvalidTableDefinition, "only temporary relations may be created in temporary schemas")
		}
	default:
		rv.Relpersistence = 'p'
		if own {
			rv.Relpersistence = 't'
		} else if other {
			return pgerr.New(pgerr.InvalidTableDefinition, inOther)
		}
	}
	return nil
}

// isTempSchema is isAnyTempNamespace (namespace.c:3680): whether nsp is the temp schema of any session.
func isTempSchema(ctx context.Context, x *Ctx, nsp uint32) (bool, error) {
	n, err := x.Tx.Namespace(ctx, nsp)
	if err != nil || n == nil {
		return false, err
	}
	return catalog.IsTempSchemaName(n.Name), nil
}

// queryUsesTemp is isQueryUsingTempRelation (parse_relation.c:3962): whether a range table of q or of
// a query inside it, in a subquery or an expression, holds a temporary relation. A view of the query
// counts as the relation it is.
func queryUsesTemp(ctx context.Context, x *Ctx, q *analyze.Query) (bool, error) {
	w := &refWalker{ctx: ctx, cat: x.Tx.Snapshot, tempScan: true}
	if err := w.query(q); err != nil {
		return false, err
	}
	for _, rel := range w.rels {
		cl, err := x.Tx.Class(ctx, rel)
		if err != nil {
			return false, err
		}
		if cl != nil && cl.Persistence == 't' {
			return true, nil
		}
	}
	return false, nil
}

// CreateTempNamespace creates the temp schema name for the session, which InitTemp calls when the
// statement's path has no temp schema. The session finds its own schema by name (tempNamespace), so one
// that exists here belongs to a session that did not clean up: it goes with everything in it, and a
// new one takes its place (D5; PostgreSQL empties the old one and keeps it, InitTempTableNamespace,
// namespace.c:4440). The server's cleanup at the end of a session and at start removes such schemas first, so
// this is a safety net for a handler that never ran CleanTemp. The schema belongs to the
// bootstrap superuser, whoever the session's user is (namespace.c:4463), and has no owner
// dependency and no ACL, as namespaceCreate says.
func CreateTempNamespace(ctx context.Context, x *Ctx, name string) (uint32, error) {
	old, err := x.Tx.NamespaceByName(ctx, name)
	if err != nil {
		return 0, err
	}
	if old != nil {
		if err := DropTempNamespaces(ctx, x, []uint32{old.OID}); err != nil {
			return 0, err
		}
	}
	return x.Tx.InsertNamespace(ctx, name, pgoid.BOOTSTRAP_SUPERUSERID)
}

// DropTempNamespaces drops the temp schemas oids with every relation, type, constraint and default
// in them, without the notices that DROP SCHEMA CASCADE sends: nobody asked for it (RemoveTempRelations,
// namespace.c:4614). It does not look at the names, so the caller passes temp schemas only.
func DropTempNamespaces(ctx context.Context, x *Ctx, oids []uint32) error {
	objs := make([]catalog.ObjectAddress, len(oids))
	for i, oid := range oids {
		objs[i] = catalog.ObjectAddress{ClassID: namespaceRelationID, ObjectID: oid}
	}
	return dropQuietly(ctx, x, objs)
}

// discardTemp is the temp part of DISCARD TEMP and DISCARD ALL: ResetTempTableNamespace (namespace.c:4668)
// removes what the session's temp schema holds, which here is the schema itself, as the next temp table creates
// it again. The session does the rest of DISCARD (discard.c:33).
func discardTemp(ctx context.Context, x *Ctx, n *nodes.DiscardStmt) error {
	if (n.Target != nodes.DISCARD_ALL && n.Target != nodes.DISCARD_TEMP) || x.Path.Temp == 0 {
		return nil
	}
	return DropTempNamespaces(ctx, x, []uint32{x.Path.Temp})
}

// DropOnCommit drops the temp tables relids with what depends on them, without a notice: the ON COMMIT
// DROP of PreCommit_on_commit_actions (tablecmds.c:20143, DROP_CASCADE with PERFORM_DELETION_QUIETLY).
func DropOnCommit(ctx context.Context, x *Ctx, relids []uint32) error {
	objs := make([]catalog.ObjectAddress, len(relids))
	for i, relid := range relids {
		objs[i] = catalog.ObjectAddress{ClassID: relationRelationID, ObjectID: relid}
	}
	return dropQuietly(ctx, x, objs)
}

// dropQuietly deletes objs and everything that depends on them, and tells nobody.
func dropQuietly(ctx context.Context, x *Ctx, objs []catalog.ObjectAddress) error {
	if x.Fn != nil {
		saved := x.Conn.Data
		x.Conn.Data = x.Fn
		x.Fn.Cancel = x.Conn.CancelErr
		defer func() { x.Conn.Data = saved }()
	}
	targets, err := findDependents(ctx, x, objs)
	if err != nil {
		return err
	}
	for _, t := range targets {
		if err := deleteOne(ctx, x, t.obj, targets); err != nil {
			return err
		}
	}
	return nil
}

// TruncateOnCommit empties the temp tables relids, the ON COMMIT DELETE ROWS of PreCommit_on_commit_actions
// (heap_truncate, heap.c:3963): a foreign key from a table outside the list fails it, as
// heap_truncate_check_FKs says (heap.c:4069). The rows go with a DELETE per table; the keys among the
// tables are deferred to the end of the transaction, as truncate looks at no row.
func TruncateOnCommit(ctx context.Context, x *Ctx, relids []uint32) error {
	if err := truncateCheckFKs(ctx, x, relids, true); err != nil {
		return err
	}
	return deleteRows(ctx, x, relids)
}

// referencingTables is heap_truncate_find_FKs (heap.c:4164) for one table: the tables that have a foreign
// key to relid, enforced or not, and are not in skip, in OID order, without duplicates.
func referencingTables(ctx context.Context, x *Ctx, relid uint32, skip []uint32) ([]uint32, error) {
	relid, err := keyedRelation(ctx, x, relid)
	if err != nil {
		return nil, err
	}
	fks, err := x.Tx.AllReferencingFKs(ctx, relid)
	if err != nil {
		return nil, err
	}
	var out []uint32
	for _, c := range fks {
		if !slices.Contains(skip, c.RelID) && !slices.Contains(out, c.RelID) {
			out = append(out, c.RelID)
		}
	}
	slices.Sort(out)
	return out, nil
}

// hasEnforcedFK reports whether an enforced foreign key has relid on either side.
func hasEnforcedFK(ctx context.Context, x *Ctx, relid uint32) (bool, error) {
	relid, err := keyedRelation(ctx, x, relid)
	if err != nil {
		return false, err
	}
	refs, err := x.Tx.ReferencingFKs(ctx, relid)
	if err != nil || len(refs) > 0 {
		return len(refs) > 0, err
	}
	cons, err := x.Tx.ConstraintsOf(ctx, relid)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(cons, func(c *catalog.Constraint) bool { return c.Type == 'f' && c.Enforced }), nil
}

// truncateCheckFKs is heap_truncate_check_FKs (heap.c:4069): of the tables in relids that have an
// enforced foreign key, a foreign key from a table that is not among them to one that is fails, for
// the first such pair, with the message of ON COMMIT if tempTables says so.
func truncateCheckFKs(ctx context.Context, x *Ctx, relids []uint32, tempTables bool) error {
	var oids []uint32
	for _, relid := range relids {
		has, err := hasEnforcedFK(ctx, x, relid)
		if err != nil {
			return err
		}
		if has {
			oids = append(oids, relid)
		}
	}
	for _, relid := range oids {
		refs, err := referencingTables(ctx, x, relid, []uint32{relid})
		if err != nil {
			return err
		}
		for _, ref := range refs {
			if slices.Contains(oids, ref) {
				continue
			}
			a, err := x.Tx.Class(ctx, ref)
			if err != nil {
				return err
			}
			b, err := x.Tx.Class(ctx, relid)
			if err != nil {
				return err
			}
			if tempTables {
				e := pgerr.New(pgerr.FeatureNotSupported, "unsupported ON COMMIT and foreign key combination")
				e.Detail = fmt.Sprintf("Table \"%s\" references \"%s\", but they do not have the same ON COMMIT setting.", a.Name, b.Name)
				return e
			}
			e := pgerr.New(pgerr.FeatureNotSupported, "cannot truncate a table referenced in a foreign key constraint")
			e.Detail = fmt.Sprintf("Table \"%s\" references \"%s\".", a.Name, b.Name)
			e.Hint = fmt.Sprintf("Truncate table \"%s\" at the same time, or use TRUNCATE ... CASCADE.", a.Name)
			return e
		}
	}
	return nil
}

// childrenFirst orders relids so that a table comes before the tables it references: SQLite's foreign key
// actions (SET NULL, CASCADE) then find no row of the child when the parent's rows go. Tables in a cycle, a
// table that references itself included, keep the order of the list.
func childrenFirst(ctx context.Context, x *Ctx, relids []uint32) ([]uint32, error) {
	// children[t] are the tables of the list that have an enforced key to t, other than t itself.
	children := make(map[uint32][]uint32, len(relids))
	for _, relid := range relids {
		keyed, err := keyedRelation(ctx, x, relid)
		if err != nil {
			return nil, err
		}
		fks, err := x.Tx.ReferencingFKs(ctx, keyed)
		if err != nil {
			return nil, err
		}
		for _, c := range fks {
			if c.RelID != relid && slices.Contains(relids, c.RelID) {
				children[relid] = append(children[relid], c.RelID)
			}
		}
	}
	rest := slices.Clone(relids)
	out := make([]uint32, 0, len(relids))
	for len(rest) > 0 {
		i := slices.IndexFunc(rest, func(relid uint32) bool {
			return !slices.ContainsFunc(children[relid], func(c uint32) bool { return slices.Contains(rest, c) })
		})
		if i < 0 {
			i = 0
		}
		out = append(out, rest[i])
		rest = slices.Delete(rest, i, i+1)
	}
	return out, nil
}

// deleteRows empties the tables relids with a DELETE per table, the referencing ones first (childrenFirst).
// The foreign keys among them are deferred: PRAGMA defer_foreign_keys stays on until the end of the
// transaction or until the caller turns it off.
func deleteRows(ctx context.Context, x *Ctx, relids []uint32) error {
	relids, err := childrenFirst(ctx, x, relids)
	if err != nil {
		return err
	}
	if x.Fn != nil {
		saved := x.Conn.Data
		x.Conn.Data = x.Fn
		x.Fn.Cancel = x.Conn.CancelErr
		defer func() { x.Conn.Data = saved }()
	}
	if _, err := x.Conn.Exec(ctx, "PRAGMA defer_foreign_keys = ON"); err != nil {
		return err
	}
	for _, relid := range relids {
		cl, err := x.Tx.Class(ctx, relid)
		if err != nil {
			return err
		}
		if cl.IsPartition && (slices.Contains(relids, cl.Parent) || slices.Contains(relids, cl.TreeRoot())) {
			continue // the root's DELETE takes its rows
		}
		if err := deleteTableRows(ctx, x, cl); err != nil {
			return err
		}
	}
	return nil
}

// deleteTableRows deletes the rows of the table cl; of a partition, those of its tree that its bound takes.
func deleteTableRows(ctx context.Context, x *Ctx, cl *catalog.Class) error {
	sql := "DELETE FROM " + catalog.PhysTable(cl)
	if cl.IsPartition {
		qual, err := analyze.PartitionQual(ctx, x.Tx.Snapshot, cl)
		if err != nil {
			return err
		}
		if qual != nil {
			cond, err := rewrite.RelExprSQL(ctx, x.Tx.Snapshot, cl, qual)
			if err != nil {
				return err
			}
			sql += " WHERE " + cond
		}
	}
	_, err := x.Conn.Exec(ctx, sql)
	return err
}
