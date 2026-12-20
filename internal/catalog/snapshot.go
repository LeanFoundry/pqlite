package catalog

import (
	"context"
	"database/sql/driver"
	"fmt"
	"io"
	"slices"
	"unsafe"
)

// load runs one loader query and calls each with the columns of every row found (not the version).
// The query reads catalog_version in the same statement, so that current reports whether the rows
// are of the snapshot's version: only then may they be cached. The LEFT JOIN gives one row of NULLs
// when nothing matches, which is how an absent row is told from an error.
func (s *Snapshot) load(ctx context.Context, table, cols, on, order string, args []driver.Value, each func(row []driver.Value) error) (current bool, err error) {
	s.c.queries.Add(1)
	r, err := s.conn.Query(ctx, `SELECT m.value, `+cols+` FROM pqlite_meta m LEFT JOIN "`+table+`" p ON `+on+
		` WHERE m.key = 'catalog_version'`+order, args...)
	if err != nil {
		return false, fmt.Errorf("catalog: reading %s: %w", table, err)
	}
	defer r.Close()
	first := true
	for {
		row := make([]driver.Value, len(r.Columns()))
		if err := r.Next(row); err == io.EOF {
			break
		} else if err != nil {
			return false, fmt.Errorf("catalog: reading %s: %w", table, err)
		}
		if first {
			current, first = row[0] == driver.Value(s.version), false
		}
		if row[1] == nil {
			continue
		}
		if err := each(row[1:]); err != nil {
			return false, err
		}
	}
	if first {
		return false, fmt.Errorf("catalog: pqlite_meta has no catalog_version")
	}
	return current, nil
}

// spec says how to load and size one kind of row.
type spec[T any] struct {
	table, cols string
	scan        func([]driver.Value) (*T, error)
	size        func(*T) int
}

var (
	typeSpec  = spec[Type]{"pg_type", typeCols, scanType, sizeType}
	procSpec  = spec[Proc]{"pg_proc", procCols, scanProc, sizeProc}
	operSpec  = spec[Operator]{"pg_operator", operCols, scanOperator, sizeOperator}
	castSpec  = spec[Cast]{"pg_cast", castCols, scanCast, sizeCast}
	nspSpec   = spec[Namespace]{"pg_namespace", nspCols, scanNamespace, sizeNamespace}
	classSpec = spec[Class]{"pg_class", classReadCols, scanClass, sizeClass}
)

var (
	attrDefSpec    = spec[AttrDef]{"pg_attrdef", attrDefCols, scanAttrDef, sizeAttrDef}
	constraintSpec = spec[Constraint]{"pg_constraint", constraintCols, scanConstraint, sizeConstraint}
	indexSpec      = spec[Index]{"pg_index", indexCols, scanIndex, sizeIndex}
	sequenceSpec   = spec[Sequence]{"pg_sequence", sequenceCols, scanSequence, sizeSequence}
	rewriteSpec    = spec[Rewrite]{"pg_rewrite", rewriteCols, scanRewrite, sizeRewrite}
	tablespaceSpec = spec[Tablespace]{"pg_tablespace", tablespaceCols, scanTablespace, sizeTablespace}
	dependSpec     = spec[Depend]{"pg_depend", dependCols, scanDepend, sizeDepend}
)

// fetch loads the rows that match on, in order; current is as for load.
func fetch[T any](ctx context.Context, s *Snapshot, sp spec[T], on, order string, args []driver.Value) (out []*T, current bool, err error) {
	current, err = s.load(ctx, sp.table, sp.cols, on, order, args, func(row []driver.Value) error {
		x, err := sp.scan(row)
		if err == nil {
			out = append(out, x)
		}
		return err
	})
	return out, current, err
}

// loadOne returns the row of k: cached, or loaded by the condition on. A nil result is cached too.
func loadOne[T any](ctx context.Context, s *Snapshot, k key, sp spec[T], on string, args ...driver.Value) (*T, error) {
	if v, ok := s.get(k); ok {
		return v.(*T), nil
	}
	rows, current, err := fetch(ctx, s, sp, on, "", args)
	if err != nil {
		return nil, err
	}
	var res *T
	if len(rows) > 0 {
		res = rows[0]
	}
	if !current {
		return res, nil
	}
	return s.put(k, res, sp.size(res)).(*T), nil
}

// loadByName returns the row with the name entry nk: the entry holds the OID, and the row is cached
// under its by-OID key. oidKind is that key's kind. match tells whether a row has the name looked up:
// a snapshot in autocommit may load a newer row by the OID than the one the name entry was made from,
// and then the name is looked up in the table.
func loadByName[T any](ctx context.Context, s *Snapshot, nk key, oidKind uint8, sp spec[T], oidOf func(*T) uint32,
	match func(*T) bool, byOID func(context.Context, uint32) (*T, error), on string, args ...driver.Value) (*T, error) {
	if v, ok := s.get(nk); ok {
		oid := v.(uint32)
		if oid == 0 {
			return nil, nil
		}
		if x, err := byOID(ctx, oid); err != nil || x != nil && match(x) {
			return x, err
		}
	}
	rows, current, err := fetch(ctx, s, sp, on, "", args)
	if err != nil {
		return nil, err
	}
	var res *T
	var oid uint32
	if len(rows) > 0 {
		res, oid = rows[0], oidOf(rows[0])
	}
	if !current {
		return res, nil
	}
	if res != nil {
		res = s.put(key{kind: oidKind, a: oid}, res, sp.size(res)).(*T)
	}
	s.put(nk, oid, 0)
	return res, nil
}

// loadList returns every row that matches on, ordered by OID, as one query; the list entry nk holds
// the OIDs and each row is cached under its by-OID key when it is absent. match is as for loadByName:
// when a row is gone or does not match, the list is queried again.
func loadList[T any](ctx context.Context, s *Snapshot, nk key, oidKind uint8, sp spec[T], oidOf func(*T) uint32,
	match func(*T) bool, byOID func(context.Context, uint32) (*T, error), on string, args ...driver.Value) ([]*T, error) {
	if v, ok := s.get(nk); ok {
		oids := v.([]uint32)
		out := make([]*T, 0, len(oids))
		for _, oid := range oids {
			x, err := byOID(ctx, oid)
			if err != nil {
				return nil, err
			}
			if x == nil || !match(x) {
				out = nil
				break
			}
			out = append(out, x)
		}
		if out != nil {
			return out, nil
		}
	}
	rows, current, err := fetch(ctx, s, sp, on, " ORDER BY p.oid", args)
	if err != nil || !current {
		return rows, err
	}
	oids := make([]uint32, len(rows))
	for i, x := range rows {
		oids[i] = oidOf(x)
		rows[i] = s.put(key{kind: oidKind, a: oids[i]}, x, sp.size(x)).(*T)
	}
	s.put(nk, oids, 24+4*len(oids))
	return rows, nil
}

// rowList is a cached list of rows.
type rowList[T any] []*T

// loadRows returns every row that matches on, in order, as one cached list. Unlike loadList it
// caches no row apart from the list, for the catalogs with no OID of their own. The caller gets a
// copy of the list, which it may reorder; the list in the cache has no spare capacity, so the size
// counted for it is the memory it holds.
func loadRows[T any](ctx context.Context, s *Snapshot, k key, sp spec[T], on, order string, args ...driver.Value) ([]*T, error) {
	if v, ok := s.get(k); ok {
		return slices.Clone(*v.(*rowList[T])), nil
	}
	rows, current, err := fetch(ctx, s, sp, on, order, args)
	if err != nil || !current {
		return rows, err
	}
	l := rowList[T](slices.Clip(rows))
	size := int(unsafe.Sizeof(l))
	for _, x := range rows {
		size += 8 + sp.size(x)
	}
	return slices.Clone(*s.put(k, &l, size).(*rowList[T])), nil
}

// Type returns the pg_type row of oid, or nil when there is none. The same holds for the other
// accessors. The result is shared: callers must not change it.
func (s *Snapshot) Type(ctx context.Context, oid uint32) (*Type, error) {
	return loadOne(ctx, s, key{kind: kType, a: oid}, typeSpec, "p.oid = ?", int64(oid))
}

func (s *Snapshot) TypeByName(ctx context.Context, name string, nsp uint32) (*Type, error) {
	return loadByName(ctx, s, key{kind: kTypeName, a: nsp, name: name}, kType, typeSpec, func(t *Type) uint32 { return t.OID },
		func(t *Type) bool { return t.Name == name && t.Namespace == nsp }, s.Type, "p.typname = ? AND p.typnamespace = ?", name, int64(nsp))
}

func (s *Snapshot) Proc(ctx context.Context, oid uint32) (*Proc, error) {
	return loadOne(ctx, s, key{kind: kProc, a: oid}, procSpec, "p.oid = ?", int64(oid))
}

// ProcsByName returns the functions named name in every namespace, ordered by OID.
func (s *Snapshot) ProcsByName(ctx context.Context, name string) ([]*Proc, error) {
	return loadList(ctx, s, key{kind: kProcName, name: name}, kProc, procSpec, func(p *Proc) uint32 { return p.OID },
		func(p *Proc) bool { return p.Name == name }, s.Proc, "p.proname = ?", name)
}

func (s *Snapshot) Operator(ctx context.Context, oid uint32) (*Operator, error) {
	return loadOne(ctx, s, key{kind: kOper, a: oid}, operSpec, "p.oid = ?", int64(oid))
}

// OperatorsByName returns the operators named name in every namespace, ordered by OID.
func (s *Snapshot) OperatorsByName(ctx context.Context, name string) ([]*Operator, error) {
	return loadList(ctx, s, key{kind: kOperName, name: name}, kOper, operSpec, func(o *Operator) uint32 { return o.OID },
		func(o *Operator) bool { return o.Name == name }, s.Operator, "p.oprname = ?", name)
}

func (s *Snapshot) Cast(ctx context.Context, source, target uint32) (*Cast, error) {
	return loadOne(ctx, s, key{kind: kCast, a: source, b: target}, castSpec, "p.castsource = ? AND p.casttarget = ?",
		int64(source), int64(target))
}

func (s *Snapshot) Namespace(ctx context.Context, oid uint32) (*Namespace, error) {
	return loadOne(ctx, s, key{kind: kNamespace, a: oid}, nspSpec, "p.oid = ?", int64(oid))
}

func (s *Snapshot) NamespaceByName(ctx context.Context, name string) (*Namespace, error) {
	return loadByName(ctx, s, key{kind: kNamespaceName, name: name}, kNamespace, nspSpec, func(n *Namespace) uint32 { return n.OID },
		func(n *Namespace) bool { return n.Name == name }, s.Namespace, "p.nspname = ?", name)
}

func (s *Snapshot) Class(ctx context.Context, oid uint32) (*Class, error) {
	return loadOne(ctx, s, key{kind: kClass, a: oid}, classSpec, "p.oid = ?", int64(oid))
}

func (s *Snapshot) ClassByName(ctx context.Context, name string, nsp uint32) (*Class, error) {
	return loadByName(ctx, s, key{kind: kClassName, a: nsp, name: name}, kClass, classSpec, func(c *Class) uint32 { return c.OID },
		func(c *Class) bool { return c.Name == name && c.Namespace == nsp }, s.Class, "p.relname = ? AND p.relnamespace = ?", name, int64(nsp))
}

// Attributes returns the columns of a relation with attnum above 0, in attnum order, dropped ones
// included.
func (s *Snapshot) Attributes(ctx context.Context, relid uint32) ([]*Attribute, error) {
	k := key{kind: kAttrs, a: relid}
	if v, ok := s.get(k); ok {
		return *v.(*attrList), nil
	}
	rows, current, err := fetch(ctx, s, spec[Attribute]{"pg_attribute", attCols, scanAttribute, nil}, "p.attrelid = ? AND p.attnum > 0", " ORDER BY p.attnum", []driver.Value{int64(relid)})
	if err != nil {
		return nil, err
	}
	l := attrList(rows)
	if !current {
		return rows, nil
	}
	return *s.put(k, &l, sizeAttrs(&l)).(*attrList), nil
}

// AttrDef returns the pg_attrdef row of column attnum of relid.
func (s *Snapshot) AttrDef(ctx context.Context, relid uint32, attnum int16) (*AttrDef, error) {
	return loadOne(ctx, s, key{kind: kAttrDef, a: relid, b: uint32(attnum)}, attrDefSpec, "p.adrelid = ? AND p.adnum = ?",
		int64(relid), int64(attnum))
}

// AttrDefByOID returns the pg_attrdef row with the OID.
func (s *Snapshot) AttrDefByOID(ctx context.Context, oid uint32) (*AttrDef, error) {
	return loadOne(ctx, s, key{kind: kAttrDefOID, a: oid}, attrDefSpec, "p.oid = ?", int64(oid))
}

// AttrDefs returns the pg_attrdef rows of a relation, in attnum order.
func (s *Snapshot) AttrDefs(ctx context.Context, relid uint32) ([]*AttrDef, error) {
	return loadRows(ctx, s, key{kind: kAttrDefs, a: relid}, attrDefSpec, "p.adrelid = ?", " ORDER BY p.adnum", int64(relid))
}

func (s *Snapshot) Constraint(ctx context.Context, oid uint32) (*Constraint, error) {
	return loadOne(ctx, s, key{kind: kConstraint, a: oid}, constraintSpec, "p.oid = ?", int64(oid))
}

// ConstraintsOf returns the constraints of a relation, ordered by OID.
func (s *Snapshot) ConstraintsOf(ctx context.Context, relid uint32) ([]*Constraint, error) {
	return loadList(ctx, s, key{kind: kConstraintsOf, a: relid}, kConstraint, constraintSpec, func(c *Constraint) uint32 { return c.OID },
		func(c *Constraint) bool { return c.RelID == relid }, s.Constraint, "p.conrelid = ?", int64(relid))
}

// DomainConstrained says whether the type oid is a domain with a NOT NULL or a CHECK, in it or in a domain that it stands on:
// whether a value that becomes one of it is tested at all.
func (s *Snapshot) DomainConstrained(ctx context.Context, oid uint32) (bool, error) {
	for {
		t, err := s.Type(ctx, oid)
		if err != nil || t == nil || t.Typtype != 'd' {
			return false, err
		}
		if t.NotNull {
			return true, nil
		}
		cons, err := s.DomainConstraints(ctx, oid)
		if err != nil {
			return false, err
		}
		for _, c := range cons {
			if c.Type == 'c' {
				return true, nil
			}
		}
		oid = t.BaseType
	}
}

// DomainConstraints returns the constraints of the domain typid, NOT NULL and CHECK, ordered by name as load_domaintype_info
// (typcache.c:1070) sorts the CHECKs of a domain.
func (s *Snapshot) DomainConstraints(ctx context.Context, typid uint32) ([]*Constraint, error) {
	return loadRows(ctx, s, key{kind: kDomainConstraints, a: typid}, constraintSpec, "p.contypid = ?", " ORDER BY p.conname", int64(typid))
}

// ConstraintByName returns the constraint of a relation with the name.
func (s *Snapshot) ConstraintByName(ctx context.Context, relid uint32, name string) (*Constraint, error) {
	return loadByName(ctx, s, key{kind: kConstraintName, a: relid, name: name}, kConstraint, constraintSpec, func(c *Constraint) uint32 { return c.OID },
		func(c *Constraint) bool { return c.Name == name && c.RelID == relid }, s.Constraint, "p.conrelid = ? AND p.conname = ?",
		int64(relid), name)
}

// The catalogs of the objects that ReferencingFKs matches: a table and a constraint.
const (
	pgClassID      = 1259
	pgConstraintID = 2606
)

// IdentitySequence is getIdentitySequence (pg_depend.c:1149) with missing_ok: the sequence that depends on the column
// attnum of the table relid by an internal dependency, which is the sequence of an identity column, or 0 if the column
// has none.
func (s *Snapshot) IdentitySequence(ctx context.Context, relid uint32, attnum int16) (uint32, error) {
	deps, err := s.Dependents(ctx, ObjectAddress{ClassID: pgClassID, ObjectID: relid, SubID: int32(attnum)})
	if err != nil {
		return 0, err
	}
	for _, d := range deps {
		if d.Type != DepInternal || d.Obj.ClassID != pgClassID || d.Obj.SubID != 0 {
			continue
		}
		cl, err := s.Class(ctx, d.Obj.ObjectID)
		if err != nil {
			return 0, err
		}
		if cl != nil && cl.Kind == 'S' {
			return cl.OID, nil
		}
	}
	return 0, nil
}

// ReferencingFKs returns the enforced foreign keys that reference the table relid, the table itself included,
// ordered by OID. A foreign key depends on the columns of the table it references (CreateConstraintEntry,
// pg_constraint.c:259), so they are the constraints among the dependents of the table.
func (s *Snapshot) ReferencingFKs(ctx context.Context, relid uint32) ([]*Constraint, error) {
	return s.referencingFKs(ctx, relid, true)
}

// AllReferencingFKs is ReferencingFKs with the NOT ENFORCED keys, which heap_truncate_find_FKs (heap.c:4164)
// does not tell from the others.
func (s *Snapshot) AllReferencingFKs(ctx context.Context, relid uint32) ([]*Constraint, error) {
	return s.referencingFKs(ctx, relid, false)
}

func (s *Snapshot) referencingFKs(ctx context.Context, relid uint32, enforcedOnly bool) ([]*Constraint, error) {
	deps, err := s.Dependents(ctx, ObjectAddress{ClassID: pgClassID, ObjectID: relid})
	if err != nil {
		return nil, err
	}
	var out []*Constraint
	for _, d := range deps {
		if d.Obj.ClassID != pgConstraintID {
			continue
		}
		c, err := s.Constraint(ctx, d.Obj.ObjectID)
		if err != nil {
			return nil, err
		}
		if c != nil && c.Type == 'f' && (c.Enforced || !enforcedOnly) && c.FRelID == relid && !slices.ContainsFunc(out, func(o *Constraint) bool { return o.OID == c.OID }) {
			out = append(out, c)
		}
	}
	slices.SortFunc(out, func(a, b *Constraint) int { return int(a.OID) - int(b.OID) })
	return out, nil
}

func (s *Snapshot) Index(ctx context.Context, indexrelid uint32) (*Index, error) {
	return loadOne(ctx, s, key{kind: kIndex, a: indexrelid}, indexSpec, "p.indexrelid = ?", int64(indexrelid))
}

// IndexesOf returns the indexes of a relation, ordered by the OID of the index.
func (s *Snapshot) IndexesOf(ctx context.Context, relid uint32) ([]*Index, error) {
	return loadRows(ctx, s, key{kind: kIndexesOf, a: relid}, indexSpec, "p.indrelid = ?", " ORDER BY p.indexrelid", int64(relid))
}

func (s *Snapshot) Sequence(ctx context.Context, seqrelid uint32) (*Sequence, error) {
	return loadOne(ctx, s, key{kind: kSequence, a: seqrelid}, sequenceSpec, "p.seqrelid = ?", int64(seqrelid))
}

// RewriteOf returns the ON SELECT rule of a relation, the one that makes it a view, or nil.
func (s *Snapshot) RewriteOf(ctx context.Context, relid uint32) (*Rewrite, error) {
	return loadOne(ctx, s, key{kind: kRewrite, a: relid}, rewriteSpec, "p.ev_class = ? AND p.ev_type = '1'", int64(relid))
}

// RewriteByOID returns the pg_rewrite row with the OID.
func (s *Snapshot) RewriteByOID(ctx context.Context, oid uint32) (*Rewrite, error) {
	return loadOne(ctx, s, key{kind: kRewriteOID, a: oid}, rewriteSpec, "p.oid = ?", int64(oid))
}

func (s *Snapshot) Tablespace(ctx context.Context, oid uint32) (*Tablespace, error) {
	return loadOne(ctx, s, key{kind: kTablespace, a: oid}, tablespaceSpec, "p.oid = ?", int64(oid))
}

func (s *Snapshot) TablespaceByName(ctx context.Context, name string) (*Tablespace, error) {
	return loadByName(ctx, s, key{kind: kTablespaceName, name: name}, kTablespace, tablespaceSpec, func(t *Tablespace) uint32 { return t.OID },
		func(t *Tablespace) bool { return t.Name == name }, s.Tablespace, "p.spcname = ?", name)
}

// Dependents returns the pg_depend rows that reference ref: the objects that depend on it. A ref with
// SubID 0 matches every sub-object, as in findDependentObjects (dependency.c:807). The order is that
// of pg_depend_reference_index: the sub-object, then the order of insertion.
func (s *Snapshot) Dependents(ctx context.Context, ref ObjectAddress) ([]*Depend, error) {
	on, args := "p.refclassid = ? AND p.refobjid = ?", []driver.Value{int64(ref.ClassID), int64(ref.ObjectID)}
	if ref.SubID != 0 {
		on, args = on+" AND p.refobjsubid = ?", append(args, int64(ref.SubID))
	}
	return loadRows(ctx, s, key{kind: kDependents, a: ref.ClassID, b: ref.ObjectID, c: uint32(ref.SubID)}, dependSpec, on,
		" ORDER BY p.refobjsubid, p.rowid", args...)
}

// References returns the pg_depend rows of obj: the objects it depends on. The sub-object is matched
// as for Dependents, and the order is that of pg_depend_depender_index.
func (s *Snapshot) References(ctx context.Context, obj ObjectAddress) ([]*Depend, error) {
	on, args := "p.classid = ? AND p.objid = ?", []driver.Value{int64(obj.ClassID), int64(obj.ObjectID)}
	if obj.SubID != 0 {
		on, args = on+" AND p.objsubid = ?", append(args, int64(obj.SubID))
	}
	return loadRows(ctx, s, key{kind: kReferences, a: obj.ClassID, b: obj.ObjectID, c: uint32(obj.SubID)}, dependSpec, on,
		" ORDER BY p.objsubid, p.rowid", args...)
}
