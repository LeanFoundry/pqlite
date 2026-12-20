package catalog

import "context"

// ObjectAddress names an object: its catalog's OID, its own OID, and a column number or 0.
type ObjectAddress struct {
	ClassID, ObjectID uint32
	SubID             int32
}

// DepType is the deptype of a pg_depend row.
type DepType byte

const (
	DepNormal        DepType = 'n'
	DepAuto          DepType = 'a'
	DepInternal      DepType = 'i'
	DepPartitionPri  DepType = 'P'
	DepPartitionSec  DepType = 'S'
	DepExtension     DepType = 'e'
	DepAutoExtension DepType = 'x'
)

// The catalogs that IsPinned tells apart.
const (
	databaseRelationID    = 1262
	namespaceRelationID   = 2615
	largeObjectRelationID = 2613
	publicNamespaceID     = 2200
)

// IsPinned is IsPinnedObject of PostgreSQL: initdb creates every object below FirstUnpinnedObjectId
// as pinned, except large objects, the public schema and databases.
func IsPinned(classID, oid uint32) bool {
	switch {
	case oid >= firstUnpinnedObjectID, classID == largeObjectRelationID, classID == databaseRelationID:
		return false
	case classID == namespaceRelationID && oid == publicNamespaceID:
		return false
	}
	return true
}

// RecordDependencies writes one pg_depend row for each referenced object that is not pinned, as
// recordMultipleDependencies does; it records nothing for a pinned one.
func (t *Tx) RecordDependencies(ctx context.Context, depender ObjectAddress, dt DepType, referenced ...ObjectAddress) error {
	for _, ref := range referenced {
		if IsPinned(ref.ClassID, ref.ObjectID) {
			continue
		}
		if _, err := t.Exec(ctx, `INSERT INTO pg_depend (classid, objid, objsubid, refclassid, refobjid, refobjsubid, deptype) VALUES (?, ?, ?, ?, ?, ?, ?)`,
			int64(depender.ClassID), int64(depender.ObjectID), int64(depender.SubID),
			int64(ref.ClassID), int64(ref.ObjectID), int64(ref.SubID), string(rune(dt))); err != nil {
			return err
		}
	}
	return nil
}
