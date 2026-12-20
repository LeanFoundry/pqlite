package ddl

import (
	"cmp"
	"context"
	"database/sql/driver"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgfunc"
	"github.com/LeanFoundry/pqlite/internal/sqlitex"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// The deletion engine of PostgreSQL's catalog/dependency.c: the objects that a deletion reaches are
// found through pg_depend before anything is deleted, so that a refusal leaves the database as it was.

// The flags of a deletion target (DEPFLAG_*, dependency.c:101).
const (
	depOriginal  = 1 << iota // an original deletion target
	depNormal                // reached via a normal dependency
	depAuto                  // reached via an auto dependency
	depInternal              // reached via an internal dependency
	depPartition             // reached via a partition dependency
	depExtension             // reached via an extension dependency
	depReverse               // reverse internal/extension link
	depIsPart                // has a partition dependency
	depSubobject             // subobject of another deletable object
)

// maxReportedDeps is MAX_REPORTED_DEPS (dependency.c:1036): the dependent objects that the message to
// the client lists.
const maxReportedDeps = 100

// target is an element of the list that findDependents returns: an object to delete, the flags that
// say how it was reached, and what it was reached from, which the report names for a dependency
// that RESTRICT refuses (ObjectAddressExtra, dependency.c:94).
type target struct {
	obj      catalog.ObjectAddress
	flags    int
	dependee catalog.ObjectAddress
}

// stackEntry is an object being visited in the recursion of findDependentObjects, with the flags
// that the objects below it passed back (ObjectAddressStack, dependency.c:124).
type stackEntry struct {
	obj   catalog.ObjectAddress
	flags int
	next  *stackEntry
}

// describe is getObjectDescription (objectaddress.c:2912) for the statement's search path.
func describe(ctx context.Context, x *Ctx, obj catalog.ObjectAddress) (string, error) {
	return Describe(ctx, x.Tx.Snapshot, x.Path, obj)
}

// compareAddresses is object_address_comparator (dependency.c:2651): the OID descending, which
// puts newer objects first, then the catalog, then the sub-object as an unsigned number so that
// the whole object comes first.
func compareAddresses(a, b catalog.ObjectAddress) int {
	return cmp.Or(cmp.Compare(b.ObjectID, a.ObjectID), cmp.Compare(a.ClassID, b.ClassID), cmp.Compare(uint32(a.SubID), uint32(b.SubID)))
}

// sameObject is the test of object_address_present_add_flags (dependency.c:2827) and
// stack_address_present_add_flags (dependency.c:2900) against one element this of the list: whether
// obj is this or is a column of it, with flags going into thisFlags when obj is this. A whole obj
// after one of its columns marks the column as a sub-object, unless flags is 0, which is a probe
// that changes nothing.
func sameObject(obj, this catalog.ObjectAddress, flags int, thisFlags *int) bool {
	if obj.ClassID != this.ClassID || obj.ObjectID != this.ObjectID {
		return false
	}
	switch {
	case obj.SubID == this.SubID:
		*thisFlags |= flags
		return true
	case this.SubID == 0:
		// A column of a table that is already there: neither its flags nor itself are needed.
		return true
	case obj.SubID == 0 && flags != 0:
		// A whole table after one of its columns: the column is not reported on its own.
		*thisFlags |= flags | depSubobject
	}
	return false
}

// presentAddFlags is object_address_present_add_flags (dependency.c:2827) on the targets found so far.
func presentAddFlags(obj catalog.ObjectAddress, flags int, targets []target) bool {
	found := false
	for i := len(targets) - 1; i >= 0; i-- {
		if sameObject(obj, targets[i].obj, flags, &targets[i].flags) {
			found = true
		}
	}
	return found
}

// presentAddFlags is stack_address_present_add_flags (dependency.c:2900).
func (s *stackEntry) presentAddFlags(obj catalog.ObjectAddress, flags int) bool {
	found := false
	for ; s != nil; s = s.next {
		if sameObject(obj, s.obj, flags, &s.flags) {
			found = true
		}
	}
	return found
}

// presentIn is object_address_present (dependency.c:2801): whether obj is in objs or is a
// sub-object of one of them.
func presentIn(obj catalog.ObjectAddress, objs []catalog.ObjectAddress) bool {
	return slices.ContainsFunc(objs, func(o catalog.ObjectAddress) bool {
		return obj.ClassID == o.ClassID && obj.ObjectID == o.ObjectID && (obj.SubID == o.SubID || o.SubID == 0)
	})
}

// requires is the error of an object that cannot be dropped alone because owner has it as a part.
func requires(ctx context.Context, x *Ctx, obj, owner catalog.ObjectAddress) error {
	desc, err := describe(ctx, x, obj)
	if err != nil {
		return err
	}
	ownerDesc, err := describe(ctx, x, owner)
	if err != nil {
		return err
	}
	pe := pgerr.New(pgerr.DependentObjectsStillExist, "cannot drop %s because %s requires it", desc, ownerDesc)
	pe.Hint = "You can drop " + ownerDesc + " instead."
	return pe
}

// findDependents is the loop of performMultipleDeletions (dependency.c:332) that collects the
// objects to delete: objs, and everything that depends on them directly or indirectly. Each
// object comes after everything that depends on it, so the list is a safe order of deletion.
func findDependents(ctx context.Context, x *Ctx, objs []catalog.ObjectAddress) ([]target, error) {
	var targets []target
	for _, obj := range objs {
		// objs is the pending list: an object that is part of another one in objs is left for that
		// one, not refused.
		if err := findDependentObjects(ctx, x, obj, depOriginal, nil, &targets, objs); err != nil {
			return nil, err
		}
	}
	return targets, nil
}

// findDependentObjects is findDependentObjects (dependency.c:432): it adds object and everything that
// depends on it to targets, dependents first. The dependents of an object are visited in the order
// of compareAddresses, so that the order of a cascade does not depend on the order of the pg_depend
// rows. An object that is part of another (an internal dependency) is not dropped alone: the
// request moves to its owner, which gets depReverse, and the object is then reached from the owner.
// Lock acquisition and the recheck of pg_depend rows after it, which PostgreSQL needs against other
// sessions, have no counterpart here: there is one writer.
func findDependentObjects(ctx context.Context, x *Ctx, object catalog.ObjectAddress, objflags int, stack *stackEntry, targets *[]target, pending []catalog.ObjectAddress) error {
	// An object that is being visited further out, or is already a target, only gets the flags.
	if stack.presentAddFlags(object, objflags) || presentAddFlags(object, objflags, *targets) {
		return nil
	}
	if catalog.IsPinned(object.ClassID, object.ObjectID) {
		desc, err := describe(ctx, x, object)
		if err != nil {
			return err
		}
		return pgerr.New(pgerr.DependentObjectsStillExist, "cannot drop %s because it is required by the database system", desc)
	}

	// What the object depends on: whether it is part of another object.
	refs, err := x.Tx.References(ctx, object)
	if err != nil {
		return err
	}
	var owner, partition catalog.ObjectAddress
	for _, d := range refs {
		other := d.Ref
		// A row from a sub-object to the object itself.
		if other.ClassID == object.ClassID && other.ObjectID == object.ObjectID && object.SubID == 0 {
			continue
		}
		switch d.Type {
		case catalog.DepNormal, catalog.DepAuto, catalog.DepAutoExtension:
		case catalog.DepExtension, catalog.DepInternal:
			// pqlite has no extensions; a member of one is treated as PostgreSQL does, like a part.
			if stack == nil {
				// At the outermost level: refused, unless the owner is dropped by this statement too.
				if presentIn(other, pending) {
					return nil
				}
				if owner.ClassID == 0 || d.Type == catalog.DepExtension {
					owner = other
				}
				break
			}
			// Recursing from the owner, or from something that includes it, is fine.
			if stack.presentAddFlags(other, 0) {
				break
			}
			// Otherwise the request becomes one for the owner, which reaches this object again.
			if err := findDependentObjects(ctx, x, other, depReverse, stack, targets, pending); err != nil {
				return err
			}
			if !presentAddFlags(object, objflags, *targets) {
				ownerDesc, err := describe(ctx, x, other)
				if err != nil {
					return err
				}
				desc, err := describe(ctx, x, object)
				if err != nil {
					return err
				}
				return pgerr.New(pgerr.InternalError, "deletion of owning object %s failed to delete %s", ownerDesc, desc)
			}
			return nil
		case catalog.DepPartitionPri:
			objflags |= depIsPart
			partition = other
		case catalog.DepPartitionSec:
			if objflags&depIsPart == 0 {
				partition = other
			}
			objflags |= depIsPart
		default:
			desc, err := describe(ctx, x, object)
			if err != nil {
				return err
			}
			return pgerr.New(pgerr.InternalError, "unrecognized dependency type '%c' for %s", byte(d.Type), desc)
		}
	}
	if owner.ClassID != 0 {
		if partition.ClassID != 0 {
			owner = partition
		}
		return requires(ctx, x, object, owner)
	}

	// What depends on the object.
	deps, err := x.Tx.Dependents(ctx, object)
	if err != nil {
		return err
	}
	type dependent struct {
		obj      catalog.ObjectAddress
		subflags int
	}
	var found []dependent
	for _, d := range deps {
		other := d.Obj
		// A sub-object of the object: such rows are explicit only for partitioning.
		if other.ClassID == object.ClassID && other.ObjectID == object.ObjectID && object.SubID == 0 {
			continue
		}
		var subflags int
		switch d.Type {
		case catalog.DepNormal:
			subflags = depNormal
		case catalog.DepAuto, catalog.DepAutoExtension:
			subflags = depAuto
		case catalog.DepInternal:
			subflags = depInternal
		case catalog.DepPartitionPri, catalog.DepPartitionSec:
			subflags = depPartition
		case catalog.DepExtension:
			subflags = depExtension
		default:
			desc, err := describe(ctx, x, object)
			if err != nil {
				return err
			}
			return pgerr.New(pgerr.InternalError, "unrecognized dependency type '%c' for %s", byte(d.Type), desc)
		}
		found = append(found, dependent{other, subflags})
	}
	slices.SortFunc(found, func(a, b dependent) int { return compareAddresses(a.obj, b.obj) })

	// Dependents first: they are deleted before the object.
	mystack := &stackEntry{obj: object, flags: objflags, next: stack}
	for _, d := range found {
		if err := findDependentObjects(ctx, x, d.obj, d.subflags, mystack, targets, pending); err != nil {
			return err
		}
	}

	// The flags that the dependents passed back are the object's too. Its dependee is the partition
	// owner if it has one, else the object it was reached from.
	t := target{obj: object, flags: mystack.flags}
	switch {
	case t.flags&depIsPart != 0:
		t.dependee = partition
	case stack != nil:
		t.dependee = stack.obj
	}
	*targets = append(*targets, t)
	return nil
}

// reportDependents is reportDependentObjects (dependency.c:980): it fails with 2BP01 if RESTRICT
// meets an object that is not part of another, and under CASCADE sends the NOTICE that lists the
// dependents. orig is the one object that the statement drops, nil for several. The list is read
// back to front, in the order of dependency, which is the order of creation for a schema's tables.
// An object that the deletion reaches through an auto, internal, partition or extension dependency
// is only a DEBUG2 message in PostgreSQL, which no client sees, and is not described here. The
// complete list that PostgreSQL writes to the server log (errdetail_log) is not written.
func reportDependents(ctx context.Context, x *Ctx, targets []target, behavior nodes.DropBehavior, orig *catalog.ObjectAddress) error {
	// A part of a partitioned object is not dropped alone.
	for _, t := range targets {
		if t.flags&depIsPart != 0 && t.flags&depPartition == 0 {
			return requires(ctx, x, t.obj, t.dependee)
		}
	}

	var detail strings.Builder
	reported, notReported := 0, 0
	ok := true
	add := func(line string) {
		if reported < maxReportedDeps {
			if detail.Len() != 0 {
				detail.WriteByte('\n')
			}
			detail.WriteString(line)
			reported++
		} else {
			notReported++
		}
	}
	for i := len(targets) - 1; i >= 0; i-- {
		t := targets[i]
		// The objects that the statement names, a column of an object that goes whole, and what goes
		// with an object whatever the behavior (the DEBUG2 message).
		if t.flags&(depOriginal|depSubobject|depAuto|depInternal|depPartition|depExtension) != 0 {
			continue
		}
		desc, err := describe(ctx, x, t.obj)
		if err != nil {
			return err
		}
		if behavior == nodes.DROP_RESTRICT {
			otherDesc, err := describe(ctx, x, t.dependee)
			if err != nil {
				return err
			}
			add(desc + " depends on " + otherDesc)
			ok = false
		} else {
			add("drop cascades to " + desc)
		}
	}
	if notReported > 0 {
		detail.WriteString("\nand " + strconv.Itoa(notReported) + " other object")
		if notReported != 1 {
			detail.WriteByte('s')
		}
		detail.WriteString(" (see server log for list)")
	}

	if !ok {
		var pe *pgerr.Error
		if orig != nil {
			desc, err := describe(ctx, x, *orig)
			if err != nil {
				return err
			}
			pe = pgerr.New(pgerr.DependentObjectsStillExist, "cannot drop %s because other objects depend on it", desc)
		} else {
			pe = pgerr.New(pgerr.DependentObjectsStillExist, "cannot drop desired object(s) because other objects depend on them")
		}
		pe.Detail = detail.String()
		pe.Hint = "Use DROP ... CASCADE to drop the dependent objects too."
		return pe
	}
	switch {
	case reported > 1:
		if x.Notice != nil {
			x.Notice(&pgerr.Error{Severity: "NOTICE", Code: pgerr.SuccessfulCompletion,
				Message: "drop cascades to " + strconv.Itoa(reported+notReported) + " other objects", Detail: detail.String()})
		}
	case reported == 1:
		x.notice(pgerr.SuccessfulCompletion, "%s", detail.String())
	}
	return nil
}

// performMultipleDeletions is performMultipleDeletions (dependency.c:332): it finds everything that
// the deletion of objs reaches, refuses or reports what RESTRICT or CASCADE say about it, and
// deletes it, so that a name that does not resolve or an object that cannot go leaves everything.
func performMultipleDeletions(ctx context.Context, x *Ctx, objs []catalog.ObjectAddress, behavior nodes.DropBehavior) error {
	if len(objs) == 0 {
		return nil
	}
	targets, err := findDependents(ctx, x, objs)
	if err != nil {
		return err
	}
	var orig *catalog.ObjectAddress
	if len(objs) == 1 {
		orig = &objs[0]
	}
	if err := reportDependents(ctx, x, targets, behavior, orig); err != nil {
		return err
	}
	// deleteObjectsInList (dependency.c:185).
	for _, t := range targets {
		if err := deleteOne(ctx, x, t.obj, targets); err != nil {
			return err
		}
	}
	return nil
}

// deleteOne is deleteOneObject (dependency.c:1246): the object itself, then its own pg_depend rows,
// those of its sub-objects too if it is a whole object, and its comments. Rows that point to it are
// gone already, as everything that depends on it came first. targets is the whole list, so that a
// constraint can tell whether its table stays.
func deleteOne(ctx context.Context, x *Ctx, obj catalog.ObjectAddress, targets []target) error {
	if err := doDeletion(ctx, x, obj, targets); err != nil {
		return err
	}
	if obj.SubID == 0 {
		if _, err := x.Tx.DeleteDependencies(ctx, obj); err != nil {
			return err
		}
	} else if _, err := x.Tx.Exec(ctx, `DELETE FROM pg_depend WHERE classid = ? AND objid = ? AND objsubid = ?`,
		int64(obj.ClassID), int64(obj.ObjectID), int64(obj.SubID)); err != nil {
		return err
	}
	return x.Tx.DeleteComments(ctx, obj)
}

// doDeletion is doDeletion (dependency.c:1352): the catalog rows of one object, and its SQLite table
// if it has one. A class that WP2.7 does not create is an error.
func doDeletion(ctx context.Context, x *Ctx, obj catalog.ObjectAddress, targets []target) error {
	switch obj.ClassID {
	case relationRelationID:
		cl, err := x.Tx.Class(ctx, obj.ObjectID)
		if err != nil {
			return err
		}
		if cl == nil {
			return pgerr.New(pgerr.InternalError, "cache lookup failed for relation %d", obj.ObjectID)
		}
		switch {
		case cl.Kind != 'r' && cl.Kind != 'p' && cl.Kind != 'i' && cl.Kind != 'I' && cl.Kind != 'S' && cl.Kind != 'v' && cl.Kind != 'c':
			return pgerr.New(pgerr.InternalError, "cannot delete a relation of kind %c yet", cl.Kind)
		case obj.SubID != 0:
			return removeAttributeByID(ctx, x, cl, int16(obj.SubID), targets)
		case cl.Kind == 'i' || cl.Kind == 'I':
			return indexDrop(ctx, x, cl)
		}
		if err := heapDropWithCatalog(ctx, x, cl, targets); err != nil {
			return err
		}
		// For a sequence, in addition to dropping the heap, the pg_sequence row goes (dependency.c:1382).
		if cl.Kind == 'S' {
			return x.Tx.DeleteSequence(ctx, cl.OID)
		}
		return nil
	case rewriteRelationID:
		// RemoveRewriteRuleById (rewriteRemove.c:34): the rule row. The view's relhasrules goes with its
		// pg_class row, as a rule is only deleted along with its view.
		rw, err := x.Tx.RewriteByOID(ctx, obj.ObjectID)
		if err != nil {
			return err
		}
		if rw == nil {
			return pgerr.New(pgerr.InternalError, "could not find tuple for rule %d", obj.ObjectID)
		}
		return x.Tx.DeleteRewrite(ctx, obj.ObjectID)
	case typeRelationID:
		return removeTypeByID(ctx, x, obj.ObjectID)
	case constraintRelationID:
		return removeConstraintByID(ctx, x, obj.ObjectID, targets)
	case triggerRelationID:
		return removeTriggerByID(ctx, x, obj.ObjectID)
	case attrDefRelationID:
		return removeAttrDefaultByID(ctx, x, obj.ObjectID)
	case namespaceRelationID:
		// DropObjectById (dependency.c:1189).
		n, err := x.Tx.Namespace(ctx, obj.ObjectID)
		if err != nil {
			return err
		}
		if n == nil {
			return pgerr.New(pgerr.InternalError, "cache lookup failed for schema %d", obj.ObjectID)
		}
		return x.Tx.DeleteNamespace(ctx, obj.ObjectID)
	case procedureRelationID:
		p, err := x.Tx.Proc(ctx, obj.ObjectID)
		if err != nil {
			return err
		}
		if p == nil {
			return pgerr.New(pgerr.InternalError, "cache lookup failed for function %d", obj.ObjectID)
		}
		if err := x.Tx.DeleteProc(ctx, obj.ObjectID); err != nil {
			return err
		}
		pgfunc.UnbindC(obj.ObjectID)
		return nil
	}
	return pgerr.New(pgerr.InternalError, "unsupported object class: %d", obj.ClassID)
}

// removeAttributeByID is RemoveAttributeById (heap.c:2008): the column attnum of cl stays as a dropped
// column, with no type, name or constraints of its own and a name that no column can have
// (........pg.dropped.N........). A table that stays has its SQLite table written again, in which the
// column has no name of the user's; one that goes, as a target later in the list, has no use for that. A partition
// has no SQLite table of its own: the table of its root, a partitioned table, holds the rows of the tree.
// A table without a live column is not supported yet.
func removeAttributeByID(ctx context.Context, x *Ctx, cl *catalog.Class, attnum int16, targets []target) error {
	attrs, err := x.Tx.Attributes(ctx, cl.OID)
	if err != nil {
		return err
	}
	var att *catalog.Attribute
	live := 0
	for _, a := range attrs {
		if a.Num == attnum {
			att = a
		} else if !a.IsDropped {
			live++
		}
	}
	if att == nil {
		return pgerr.New(pgerr.InternalError, "cache lookup failed for attribute %d of relation %d", attnum, cl.OID)
	}
	dropped := *att
	dropped.IsDropped, dropped.TypeID, dropped.NotNull, dropped.Generated, dropped.HasMissing, dropped.HasDef = true, 0, false, 0, false, false
	dropped.Name = fmt.Sprintf("........pg.dropped.%d........", attnum)
	if err := x.Tx.UpdateAttribute(ctx, &dropped); err != nil {
		return err
	}
	// The statistics target and the options go with the column (heap.c:1790).
	if err := x.Tx.SetAttStatTarget(ctx, cl.OID, attnum, nil); err != nil {
		return err
	}
	if err := x.Tx.SetAttOptions(ctx, cl.OID, attnum, nil); err != nil {
		return err
	}
	if (cl.Kind != 'r' && cl.Kind != 'p') || cl.IsPartition || slices.ContainsFunc(targets, func(t target) bool {
		return t.obj == catalog.ObjectAddress{ClassID: relationRelationID, ObjectID: cl.OID}
	}) {
		return nil
	}
	if live == 0 {
		return notYetPlural("tables without columns")
	}
	return installDDL(ctx, x, cl.OID)
}

// heapDropWithCatalog is heap_drop_with_catalog (heap.c:2132) for a plain or partitioned table, a sequence, a view or a
// composite type: its SQLite table, which a view and a composite type have none of and a partition shares with its root
// (dropPartition), its pg_attribute rows and its pg_class row. The row type and the array type are objects of their own,
// which depend on the table and have gone already.
func heapDropWithCatalog(ctx context.Context, x *Ctx, cl *catalog.Class, targets []target) error {
	switch {
	case cl.IsPartition:
		if err := dropPartition(ctx, x, cl, targets); err != nil {
			return err
		}
	case cl.Kind != 'v' && cl.Kind != 'c':
		if _, err := x.Conn.Exec(ctx, `DROP TABLE `+catalog.PhysTable(cl)); err != nil {
			return err
		}
	}
	if err := x.Tx.DeleteAttributes(ctx, cl.OID); err != nil {
		return err
	}
	if err := x.Tx.DeleteClass(ctx, cl.OID); err != nil {
		return err
	}
	if cl.Kind == 'p' {
		if err := x.Tx.DeletePartitionedTable(ctx, cl.OID); err != nil {
			return err
		}
	}
	if cl.IsPartition {
		return detachDropped(ctx, x, cl, targets)
	}
	return nil
}

// indexDrop is index_drop (index.c:2113) for the index relation cl: its SQLite indexes, if its access
// method has any, its pg_index row, its pg_attribute rows and its pg_class row. The table's relhasindex
// is left as it is, as PostgreSQL leaves it for VACUUM to clear.
func indexDrop(ctx context.Context, x *Ctx, cl *catalog.Class) error {
	for _, name := range []string{physIndexName(cl.OID), physIndexName(cl.OID) + "n", physIndexName(cl.OID) + "f"} {
		if _, err := x.Conn.Exec(ctx, `DROP INDEX IF EXISTS `+name); err != nil {
			return err
		}
	}
	if err := x.Tx.DeleteIndex(ctx, cl.OID); err != nil {
		return err
	}
	if cl.IsPartition {
		if err := x.Tx.DeleteInherits(ctx, cl.OID); err != nil {
			return err
		}
	}
	if err := x.Tx.DeleteAttributes(ctx, cl.OID); err != nil {
		return err
	}
	return x.Tx.DeleteClass(ctx, cl.OID)
}

// dropDeferredCounts drops the violations that SQLite counts for deferred foreign keys, since it would still count
// those of a key that is gone, and keeps PRAGMA defer_foreign_keys as it is. The commit then tests the deferred keys of
// the catalog instead (countersLost).
func dropDeferredCounts(ctx context.Context, conn *sqlitex.Conn) error {
	r, err := conn.Query(ctx, "PRAGMA defer_foreign_keys")
	if err != nil {
		return err
	}
	v := make([]driver.Value, 1)
	err = r.Next(v)
	r.Close()
	if err != nil {
		return err
	}
	if err := conn.DeferForeignKeys(ctx, false); err != nil {
		return err
	}
	if on, _ := v[0].(int64); on == 1 {
		return conn.DeferForeignKeys(ctx, true)
	}
	return nil
}

// removeTypeByID is RemoveTypeById (typecmds.c:658) for a type that is not a range: an enum type takes its pg_enum
// rows with it.
func removeTypeByID(ctx context.Context, x *Ctx, oid uint32) error {
	t, err := x.Tx.Type(ctx, oid)
	if err != nil {
		return err
	}
	if t == nil {
		return pgerr.New(pgerr.InternalError, "cache lookup failed for type %d", oid)
	}
	if err := x.Tx.DeleteType(ctx, oid); err != nil {
		return err
	}
	if t.Typtype == 'e' {
		return x.Tx.DeleteEnums(ctx, oid)
	}
	return nil
}

// removeConstraintByID is RemoveConstraintById (pg_constraint.c:915): a CHECK of a table counts
// relchecks down, then the row goes. A table that stays gets its SQLite table written again without
// the constraint; one that goes, as a target later in the list, has no use for it, unless the constraint is
// a foreign key: SQLite checks the rows of a table that has one when its parent is dropped, so it
// goes from the child first.
func removeConstraintByID(ctx context.Context, x *Ctx, oid uint32, targets []target) error {
	con, err := x.Tx.Constraint(ctx, oid)
	if err != nil {
		return err
	}
	if con == nil {
		return pgerr.New(pgerr.InternalError, "cache lookup failed for constraint %d", oid)
	}
	var cl *catalog.Class
	switch {
	case con.RelID != 0:
		if cl, err = x.Tx.Class(ctx, con.RelID); err != nil {
			return err
		}
		if cl == nil {
			return pgerr.New(pgerr.InternalError, "cache lookup failed for relation %d", con.RelID)
		}
		if con.Type == 'c' {
			if cl.Checks == 0 {
				return pgerr.New(pgerr.InternalError, `relation "%s" has relchecks = 0`, cl.Name)
			}
			upd := *cl
			upd.Checks--
			if err := x.Tx.UpdateClass(ctx, &upd); err != nil {
				return err
			}
		}
	case con.TypID != 0:
		// A domain constraint needs nothing special.
	default:
		return pgerr.New(pgerr.InternalError, "constraint %d is not of a known type", oid)
	}
	if err := x.Tx.DeleteConstraint(ctx, oid); err != nil {
		return err
	}
	if con.Type == 'f' && x.Conn.DeferredFKs() {
		if err := dropDeferredCounts(ctx, x.Conn); err != nil {
			return err
		}
	}
	if cl != nil && (con.Type == 'f' || !slices.ContainsFunc(targets, func(t target) bool {
		return t.obj == catalog.ObjectAddress{ClassID: relationRelationID, ObjectID: cl.OID}
	})) {
		return installDDL(ctx, x, cl.OID)
	}
	return nil
}

// removeAttrDefaultByID is RemoveAttrDefaultById (pg_attrdef.c:210): the pg_attrdef row goes and the
// column has no default (atthasdef).
func removeAttrDefaultByID(ctx context.Context, x *Ctx, oid uint32) error {
	def, err := x.Tx.AttrDefByOID(ctx, oid)
	if err != nil {
		return err
	}
	if def == nil {
		return pgerr.New(pgerr.InternalError, "could not find tuple for attrdef %d", oid)
	}
	if err := x.Tx.DeleteAttrDef(ctx, oid); err != nil {
		return err
	}
	attrs, err := x.Tx.Attributes(ctx, def.RelID)
	if err != nil {
		return err
	}
	for _, a := range attrs {
		if a.Num == def.Num {
			upd := *a
			upd.HasDef = false
			return x.Tx.UpdateAttribute(ctx, &upd)
		}
	}
	return pgerr.New(pgerr.InternalError, "cache lookup failed for attribute %d of relation %d", def.Num, def.RelID)
}
