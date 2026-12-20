package catalog

import (
	"context"
	"database/sql/driver"
	"strconv"
	"strings"

	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

// The writers store the columns of a row struct. A column the struct lacks takes the default that
// generate in init.go takes (the column's BKI_DEFAULT), or NULL when the column is nullable and has
// none; an insert gives the defaults as literals after the columns of the struct. The columns of a
// struct are those of its loader (the *Cols constants of rows.go), in the same order, so a writer and
// its scan function cannot disagree. Every writer is one Exec.

// fill is the part of an INSERT that the row struct does not give: more columns, and their literals.
type fill struct{ cols, vals string }

var (
	attrFill = fill{", attcompression", ", ''"}
)

// classFillOf is the fill of a pg_class row of the relkind. relpages and reltuples are what PostgreSQL writes for a new
// relation: 0 and -1 (never analyzed) for a table, view or the like; 1 and 1 for a sequence, whose one page holds one
// tuple; 1 and 0 for an index, whose metapage holds no heap tuple of the empty table. reltuples is a REAL: float4 columns
// have no declared type.
func classFillOf(kind byte) fill {
	pages, tuples := "0", "-1.0"
	switch kind {
	case 'S':
		pages, tuples = "1", "1.0"
	case 'i':
		pages, tuples = "1", "0.0"
	}
	return fill{", relpages, reltuples, relallvisible, relallfrozen, reltoastrelid, relrowsecurity, relforcerowsecurity, relispopulated, relrewrite, relfrozenxid, relminmxid",
		", " + pages + ", " + tuples + ", 0, 0, 0, 0, 0, 1, 0, 3, 1"}
}

// colNames lists the columns of a loader's column list.
func colNames(cols string) []string {
	return strings.Split(strings.ReplaceAll(cols, "p.", ""), ", ")
}

func (t *Tx) insertRow(ctx context.Context, table, cols string, f fill, args []driver.Value) error {
	names := colNames(cols)
	_, err := t.Exec(ctx, `INSERT INTO "`+table+`" (`+strings.Join(names, ", ")+f.cols+`) VALUES (?`+strings.Repeat(", ?", len(names)-1)+f.vals+`)`, args...)
	return err
}

// updateRow sets every column of the loader's list in the row that matches where, which has its own
// arguments after those of the columns.
func (t *Tx) updateRow(ctx context.Context, table, cols, where string, args []driver.Value, whereArgs ...driver.Value) error {
	_, err := t.Exec(ctx, `UPDATE "`+table+`" SET `+strings.Join(colNames(cols), " = ?, ")+` = ? WHERE `+where, append(args, whereArgs...)...)
	return err
}

func (t *Tx) deleteRows(ctx context.Context, table, where string, args ...driver.Value) (int64, error) {
	return t.Exec(ctx, `DELETE FROM "`+table+`" WHERE `+where, args...)
}

func bit(b bool) int64 {
	if b {
		return 1
	}
	return 0
}

// chr is a "char" column: the byte as a string, "" for the empty value.
func chr(b byte) string {
	if b == 0 {
		return ""
	}
	return string([]byte{b})
}

func id(oid uint32) int64 { return int64(oid) }

// nonEmpty is a text column that is NULL when empty.
func nonEmpty(s string) driver.Value {
	if s == "" {
		return nil
	}
	return s
}

// array is the stored form of a one-dimensional array of elem; an empty one is NULL, as
// CreateConstraintEntry makes it (pg_constraint.c:120).
func array[T int16 | uint32](elem uint32, v []T) (driver.Value, error) {
	if len(v) == 0 {
		return nil, nil
	}
	a := &pgtypes.Array{ElemOID: elem, Class: pgtypes.ClassInteger, Dims: []int32{int32(len(v))}, Lbounds: []int32{1}}
	for _, x := range v {
		a.Elems = append(a.Elems, int64(x))
	}
	return pgtypes.EncodeArray(a)
}

// vector is the stored form of an int2vector or oidvector.
func vector[T int16 | uint32](vectorOID uint32, v []T) (driver.Value, error) {
	parts := make([]string, len(v))
	for i, x := range v {
		parts[i] = strconv.FormatInt(int64(x), 10)
	}
	typ, _ := pgtypes.Lookup(vectorOID)
	return typ.In(strings.Join(parts, " "), -1, nil)
}

// arrays makes the stored forms of int2 and oid arrays; the first error is the result.
type arrays struct{ err error }

func (a *arrays) int2(v []int16) driver.Value { return a.put(array(pgoid.INT2OID, v)) }
func (a *arrays) oid(v []uint32) driver.Value { return a.put(array(pgoid.OIDOID, v)) }

func (a *arrays) int2vector(v []int16) driver.Value { return a.put(vector(pgoid.INT2VECTOROID, v)) }
func (a *arrays) oidvector(v []uint32) driver.Value { return a.put(vector(pgoid.OIDVECTOROID, v)) }

func (a *arrays) put(d driver.Value, err error) driver.Value {
	if a.err == nil {
		a.err = err
	}
	return d
}

// textArray is the stored form of a one-dimensional text array; an empty one is NULL.
func textArray(v []string) (driver.Value, error) {
	if len(v) == 0 {
		return nil, nil
	}
	a := &pgtypes.Array{ElemOID: pgoid.TEXTOID, Class: pgtypes.ClassText, Dims: []int32{int32(len(v))}, Lbounds: []int32{1}}
	for _, o := range v {
		a.Elems = append(a.Elems, o)
	}
	return pgtypes.EncodeArray(a)
}

func classArgs(c *Class) ([]driver.Value, error) {
	opts, err := textArray(c.Options)
	if err != nil {
		return nil, err
	}
	repl := c.ReplIdent
	if repl == 0 {
		repl = 'n'
	}
	return []driver.Value{id(c.OID), c.Name, id(c.Namespace), id(c.Type), id(c.OfType), id(c.Owner), id(c.AM), chr(c.Kind),
		chr(c.Persistence), int64(c.NAtts), bit(c.IsShared), bit(c.HasIndex), int64(c.Checks), bit(c.HasRules), id(c.Tablespace),
		id(c.FileNode), chr(repl), opts, bit(c.HasTriggers), bit(c.HasSubclass), bit(c.IsPartition), nonEmpty(c.PartBound)}, nil
}

func attributeArgs(a *Attribute) []driver.Value {
	return []driver.Value{id(a.RelID), a.Name, id(a.TypeID), int64(a.Len), int64(a.Num), int64(a.TypMod), int64(a.NDims), bit(a.ByVal),
		chr(a.Align), chr(a.Storage), bit(a.NotNull), bit(a.HasDef), bit(a.HasMissing), chr(a.Identity), chr(a.Generated),
		bit(a.IsDropped), bit(a.IsLocal), int64(a.InhCount), id(a.Collation)}
}

func typeArgs(t *Type) []driver.Value {
	return []driver.Value{id(t.OID), t.Name, id(t.Namespace), id(t.Owner), int64(t.Len), bit(t.ByVal), chr(t.Typtype), chr(t.Category),
		bit(t.IsPreferred), bit(t.IsDefined), chr(t.Delim), id(t.Relid), id(t.Subscript), id(t.Elem), id(t.Array), id(t.Input),
		id(t.Output), id(t.Receive), id(t.Send), id(t.ModIn), id(t.ModOut), chr(t.Align), chr(t.Storage), bit(t.NotNull),
		id(t.BaseType), int64(t.TypMod), int64(t.NDims), id(t.Collation), id(t.Analyze), nonEmpty(t.Default), nonEmpty(t.DefaultBin)}
}

// procArgs leaves proallargtypes and proargmodes NULL when the Proc has no AllArgTypes and ArgModes, which is right for
// a function with only IN arguments.
func procArgs(p *Proc) ([]driver.Value, error) {
	var a arrays
	names, err := textArray(p.ArgNames)
	if err != nil {
		return nil, err
	}
	cfg, err := textArray(p.Config)
	if err != nil {
		return nil, err
	}
	modes, err := charArray(p.ArgModes)
	if err != nil {
		return nil, err
	}
	args := []driver.Value{id(p.OID), p.Name, id(p.Namespace), id(p.Owner), id(p.Lang), id(p.Variadic), id(p.Support), chr(p.Kind),
		bit(p.SecDef), bit(p.LeakProof), bit(p.Strict), bit(p.RetSet), chr(p.Volatile), chr(p.Parallel), int64(p.NArgs),
		int64(p.NArgDefaults), id(p.RetType), a.oidvector(p.ArgTypes), a.oid(p.AllArgTypes), modes, names, p.Src, nonEmpty(p.Probin), nonEmpty(p.ArgDefaults), cfg}
	return args, a.err
}

// charArray is the stored form of a one-dimensional "char" array; an empty one is NULL.
func charArray(v []byte) (driver.Value, error) {
	if len(v) == 0 {
		return nil, nil
	}
	a := &pgtypes.Array{ElemOID: pgoid.CHAROID, Class: pgtypes.ClassText, Dims: []int32{int32(len(v))}, Lbounds: []int32{1}}
	for _, c := range v {
		a.Elems = append(a.Elems, string([]byte{c}))
	}
	return pgtypes.EncodeArray(a)
}

func attrDefArgs(d *AttrDef) []driver.Value {
	return []driver.Value{id(d.OID), id(d.RelID), int64(d.Num), d.Bin}
}

func constraintArgs(c *Constraint) ([]driver.Value, error) {
	var a arrays
	args := []driver.Value{id(c.OID), c.Name, id(c.Namespace), chr(c.Type), bit(c.Deferrable), bit(c.Deferred), bit(c.Enforced),
		bit(c.Validated), id(c.RelID), id(c.TypID), id(c.IndID), id(c.ParentID), id(c.FRelID), chr(c.UpdType), chr(c.DelType),
		chr(c.MatchType), bit(c.IsLocal), int64(c.InhCount), bit(c.NoInherit), bit(c.Period),
		a.int2(c.Key), a.int2(c.FKey), a.int2(c.DelSetCols), a.oid(c.PFEqOp), a.oid(c.PPEqOp), a.oid(c.FFEqOp), a.oid(c.ExclOp),
		nonEmpty(c.Bin)}
	return args, a.err
}

func indexArgs(x *Index) ([]driver.Value, error) {
	var a arrays
	args := []driver.Value{id(x.IndexRelID), id(x.RelID), int64(x.NAtts), int64(x.NKeyAtts), bit(x.Unique), bit(x.NullsNotDistinct),
		bit(x.Primary), bit(x.Exclusion), bit(x.Immediate), bit(x.Clustered), bit(x.Valid), bit(x.CheckXmin), bit(x.Ready),
		bit(x.Live), bit(x.ReplIdent), a.int2vector(x.Key), a.int2vector(x.Option), a.oidvector(x.Collation), a.oidvector(x.Class),
		nonEmpty(x.Exprs), nonEmpty(x.Pred)}
	return args, a.err
}

func sequenceArgs(q *Sequence) []driver.Value {
	return []driver.Value{id(q.RelID), id(q.TypID), q.Start, q.Increment, q.Max, q.Min, q.Cache, bit(q.Cycle)}
}

func rewriteArgs(r *Rewrite) []driver.Value {
	return []driver.Value{id(r.OID), r.Name, id(r.Class), chr(r.Type), chr(r.Enabled), bit(r.IsInstead), r.Qual, r.Action}
}

func tablespaceArgs(s *Tablespace) ([]driver.Value, error) {
	opts, err := textArray(s.Options)
	if err != nil {
		return nil, err
	}
	return []driver.Value{id(s.OID), s.Name, id(s.Owner), opts}, nil
}

// InsertClass adds a pg_class row, as heap_create_with_catalog does through InsertPgClassTuple
// (heap.c:1214). A temporary relation counts as one (IsTemp) from now, and until End finds its row gone.
func (t *Tx) InsertClass(ctx context.Context, c *Class) error {
	args, err := classArgs(c)
	if err != nil {
		return err
	}
	if err := t.insertRow(ctx, "pg_class", classCols, classFillOf(c.Kind), args); err != nil {
		return err
	}
	if c.Persistence == 't' {
		table := PhysTable(c)
		t.c.temp.Store(table, struct{}{})
		t.temps = append(t.temps, tempRel{c.OID, table})
	}
	return nil
}

// UpdateClass rewrites the pg_class row of c.OID. Every Update writer takes a copy of a row (Clone,
// when the row has one) and never a row that a snapshot returned: the cache shares those.
func (t *Tx) UpdateClass(ctx context.Context, c *Class) error {
	args, err := classArgs(c)
	if err != nil {
		return err
	}
	return t.updateRow(ctx, "pg_class", classCols, "oid = ?", args, id(c.OID))
}

// DeleteClass deletes the pg_class row of oid. A temporary relation stops counting as one (IsTemp) at End, if the
// row is gone then: a rollback that brings it back leaves the rows on this node only, where the others never had them.
func (t *Tx) DeleteClass(ctx context.Context, oid uint32) error {
	_, err := t.deleteRows(ctx, "pg_class", "oid = ?", id(oid))
	t.temps = append(t.temps, tempRel{oid, "t" + strconv.FormatUint(uint64(oid), 10)})
	return err
}

// InsertAttribute adds a pg_attribute row, as InsertPgAttributeTuples does (heap.c:757).
func (t *Tx) InsertAttribute(ctx context.Context, a *Attribute) error {
	return t.insertRow(ctx, "pg_attribute", attCols, attrFill, attributeArgs(a))
}

// UpdateAttribute rewrites the pg_attribute row of the column a.RelID, a.Num. Pass a copy, never the
// row that a snapshot returned.
func (t *Tx) UpdateAttribute(ctx context.Context, a *Attribute) error {
	return t.updateRow(ctx, "pg_attribute", attCols, "attrelid = ? AND attnum = ?", attributeArgs(a), id(a.RelID), int64(a.Num))
}

// DeleteAttributes removes every pg_attribute row of a relation, the system columns too, as
// DeleteAttributeTuples does (heap.c:1930).
func (t *Tx) DeleteAttributes(ctx context.Context, relid uint32) error {
	_, err := t.deleteRows(ctx, "pg_attribute", "attrelid = ?", id(relid))
	return err
}

// InsertType adds a pg_type row, as TypeCreate does (pg_type.c:198).
func (t *Tx) InsertType(ctx context.Context, ty *Type) error {
	return t.insertRow(ctx, "pg_type", typeCols, fill{}, typeArgs(ty))
}

// UpdateType rewrites the pg_type row of ty.OID. Pass a copy, never the row that a
// snapshot returned.
func (t *Tx) UpdateType(ctx context.Context, ty *Type) error {
	return t.updateRow(ctx, "pg_type", typeCols, "oid = ?", typeArgs(ty), id(ty.OID))
}

func (t *Tx) DeleteType(ctx context.Context, oid uint32) error {
	_, err := t.deleteRows(ctx, "pg_type", "oid = ?", id(oid))
	return err
}

// procCostCols are the columns of pg_proc that Proc.Cost and Proc.Rows write; they are REAL, as float4 columns have
// no declared type. The scans of a snapshot do not read them.
const procCostCols = ", p.procost, p.prorows"

// InsertProc adds a pg_proc row, as ProcedureCreate does (pg_proc.c:314).
func (t *Tx) InsertProc(ctx context.Context, p *Proc) error {
	args, err := procArgs(p)
	if err != nil {
		return err
	}
	return t.insertRow(ctx, "pg_proc", procCols+procCostCols, fill{}, append(args, p.Cost, p.Rows))
}

// UpdateProc rewrites the pg_proc row of p.OID, as ProcedureCreate does for CREATE OR REPLACE.
func (t *Tx) UpdateProc(ctx context.Context, p *Proc) error {
	args, err := procArgs(p)
	if err != nil {
		return err
	}
	return t.updateRow(ctx, "pg_proc", procCols+procCostCols, "oid = ?", append(args, p.Cost, p.Rows), id(p.OID))
}

// DeleteProc removes the pg_proc row of oid, as RemoveFunctionById does (pg_proc.c:1039).
func (t *Tx) DeleteProc(ctx context.Context, oid uint32) error {
	_, err := t.deleteRows(ctx, "pg_proc", "oid = ?", id(oid))
	return err
}

// InsertAttrDef adds a pg_attrdef row, as StoreAttrDefault does (pg_attrdef.c:38).
func (t *Tx) InsertAttrDef(ctx context.Context, d *AttrDef) error {
	return t.insertRow(ctx, "pg_attrdef", attrDefCols, fill{}, attrDefArgs(d))
}

// DeleteAttrDef removes the pg_attrdef row with the OID, as RemoveAttrDefaultById does (pg_attrdef.c:210).
func (t *Tx) DeleteAttrDef(ctx context.Context, oid uint32) error {
	_, err := t.deleteRows(ctx, "pg_attrdef", "oid = ?", id(oid))
	return err
}

// InsertConstraint adds a pg_constraint row, as CreateConstraintEntry does (pg_constraint.c:54).
func (t *Tx) InsertConstraint(ctx context.Context, c *Constraint) error {
	args, err := constraintArgs(c)
	if err != nil {
		return err
	}
	return t.insertRow(ctx, "pg_constraint", constraintCols, fill{}, args)
}

// UpdateConstraint rewrites the pg_constraint row of c.OID. Pass a Clone, never the row that a
// snapshot returned.
func (t *Tx) UpdateConstraint(ctx context.Context, c *Constraint) error {
	args, err := constraintArgs(c)
	if err != nil {
		return err
	}
	return t.updateRow(ctx, "pg_constraint", constraintCols, "oid = ?", args, id(c.OID))
}

func (t *Tx) DeleteConstraint(ctx context.Context, oid uint32) error {
	_, err := t.deleteRows(ctx, "pg_constraint", "oid = ?", id(oid))
	return err
}

// InsertIndex adds a pg_index row, as UpdateIndexRelation does (index.c:563).
func (t *Tx) InsertIndex(ctx context.Context, x *Index) error {
	args, err := indexArgs(x)
	if err != nil {
		return err
	}
	return t.insertRow(ctx, "pg_index", indexCols, fill{}, args)
}

func (t *Tx) DeleteIndex(ctx context.Context, indexrelid uint32) error {
	_, err := t.deleteRows(ctx, "pg_index", "indexrelid = ?", id(indexrelid))
	return err
}

// InsertSequence adds a pg_sequence row, as DefineSequence does (sequence.c:121).
func (t *Tx) InsertSequence(ctx context.Context, q *Sequence) error {
	return t.insertRow(ctx, "pg_sequence", sequenceCols, fill{}, sequenceArgs(q))
}

// UpdateSequence rewrites the pg_sequence row of q.RelID. Pass a copy, never the row that a
// snapshot returned.
func (t *Tx) UpdateSequence(ctx context.Context, q *Sequence) error {
	return t.updateRow(ctx, "pg_sequence", sequenceCols, "seqrelid = ?", sequenceArgs(q), id(q.RelID))
}

func (t *Tx) DeleteSequence(ctx context.Context, seqrelid uint32) error {
	_, err := t.deleteRows(ctx, "pg_sequence", "seqrelid = ?", id(seqrelid))
	return err
}

// InsertRewrite adds a pg_rewrite row, as InsertRule does (rewriteDefine.c:52).
func (t *Tx) InsertRewrite(ctx context.Context, r *Rewrite) error {
	return t.insertRow(ctx, "pg_rewrite", rewriteCols, fill{}, rewriteArgs(r))
}

func (t *Tx) DeleteRewrite(ctx context.Context, oid uint32) error {
	_, err := t.deleteRows(ctx, "pg_rewrite", "oid = ?", id(oid))
	return err
}

// InsertTablespace adds a pg_tablespace row, as CreateTableSpace does (tablespace.c:211).
func (t *Tx) InsertTablespace(ctx context.Context, s *Tablespace) error {
	args, err := tablespaceArgs(s)
	if err != nil {
		return err
	}
	return t.insertRow(ctx, "pg_tablespace", tablespaceCols, fill{}, args)
}

// UpdateTablespace rewrites the pg_tablespace row of s.OID, as RenameTableSpace (tablespace.c:937) and
// AlterTableSpaceOptions (tablespace.c:1025) do. Pass a copy, never the row that a snapshot returned.
func (t *Tx) UpdateTablespace(ctx context.Context, s *Tablespace) error {
	args, err := tablespaceArgs(s)
	if err != nil {
		return err
	}
	return t.updateRow(ctx, "pg_tablespace", tablespaceCols, "oid = ?", args, id(s.OID))
}

func (t *Tx) DeleteTablespace(ctx context.Context, oid uint32) error {
	_, err := t.deleteRows(ctx, "pg_tablespace", "oid = ?", id(oid))
	return err
}

func roleArgs(r *Role) []driver.Value {
	return []driver.Value{id(r.OID), r.Name, bit(r.Super), bit(r.Inherit), bit(r.CreateRole), bit(r.CreateDB), bit(r.CanLogin),
		bit(r.Replication), bit(r.BypassRLS), int64(r.ConnLimit), password(r.Password), r.ValidUntil}
}

func password(p *string) driver.Value {
	if p == nil {
		return nil
	}
	return *p
}

// InsertRole adds a pg_authid row, as CreateRole does (user.c:486).
func (t *Tx) InsertRole(ctx context.Context, r *Role) error {
	return t.insertRow(ctx, "pg_authid", roleCols, fill{}, roleArgs(r))
}

// UpdateRole rewrites the pg_authid row of r.OID, as AlterRole (user.c:958) and RenameRole (user.c:1458) do.
// Pass a copy, never a row that a snapshot returned.
func (t *Tx) UpdateRole(ctx context.Context, r *Role) error {
	return t.updateRow(ctx, "pg_authid", roleCols, "oid = ?", roleArgs(r), id(r.OID))
}

func (t *Tx) DeleteRole(ctx context.Context, oid uint32) error {
	_, err := t.deleteRows(ctx, "pg_authid", "oid = ?", id(oid))
	return err
}

func authMemberArgs(m *AuthMember) []driver.Value {
	return []driver.Value{id(m.OID), id(m.RoleID), id(m.Member), id(m.Grantor), bit(m.Admin), bit(m.Inherit), bit(m.SetOption)}
}

// InsertAuthMember adds a pg_auth_members row, as AddRoleMems does (user.c:1941).
func (t *Tx) InsertAuthMember(ctx context.Context, m *AuthMember) error {
	return t.insertRow(ctx, "pg_auth_members", authMemberCols, fill{}, authMemberArgs(m))
}

// UpdateAuthMember rewrites the options of the pg_auth_members row of m.OID, as AddRoleMems (user.c:1894) and DelRoleMems
// (user.c:2088) do. Pass a copy, never a row that a snapshot returned.
func (t *Tx) UpdateAuthMember(ctx context.Context, m *AuthMember) error {
	return t.updateRow(ctx, "pg_auth_members", authMemberCols, "oid = ?", authMemberArgs(m), id(m.OID))
}

func (t *Tx) DeleteAuthMember(ctx context.Context, oid uint32) error {
	_, err := t.deleteRows(ctx, "pg_auth_members", "oid = ?", id(oid))
	return err
}

// DeleteAuthMembersOf removes the pg_auth_members rows that have the role as roleid or as member, as DropRole does
// (user.c:1225). A row that has it as grantor stays.
func (t *Tx) DeleteAuthMembersOf(ctx context.Context, role uint32) error {
	_, err := t.deleteRows(ctx, "pg_auth_members", "roleid = ? OR member = ?", id(role), id(role))
	return err
}

func (t *Tx) DeleteNamespace(ctx context.Context, oid uint32) error {
	_, err := t.deleteRows(ctx, "pg_namespace", "oid = ?", id(oid))
	return err
}

// UpdateNamespace rewrites the pg_namespace row of n.OID. Pass a copy, never the row that a
// snapshot returned.
func (t *Tx) UpdateNamespace(ctx context.Context, n *Namespace) error {
	return t.updateRow(ctx, "pg_namespace", nspCols, "oid = ?", []driver.Value{id(n.OID), n.Name, id(n.Owner)}, id(n.OID))
}

// DeleteDependencies removes every pg_depend row whose depender is obj, whatever the sub-object:
// deleteDependencyRecordsFor (pg_depend.c:314) with skipExtensionDeps false, as pqlite has no
// extensions. It returns the number of rows removed.
func (t *Tx) DeleteDependencies(ctx context.Context, obj ObjectAddress) (int64, error) {
	return t.deleteRows(ctx, "pg_depend", "classid = ? AND objid = ?", id(obj.ClassID), id(obj.ObjectID))
}

// ChangeDependency makes the rows of obj that reference oldRef (of class refClassID, with any
// sub-object) reference newRef: changeDependencyFor (pg_depend.c:470). A pinned object has no rows,
// so a pinned newRef removes them and a pinned oldRef adds a NORMAL row; both pinned is a no-op. It
// returns the number of rows changed, 1 for the no-op, and 0 means that obj had no such row. The
// lock that PostgreSQL takes on newRef is not needed, as there is one writer.
func (t *Tx) ChangeDependency(ctx context.Context, obj ObjectAddress, refClassID, oldRef, newRef uint32) (int64, error) {
	oldPinned, newPinned := IsPinned(refClassID, oldRef), IsPinned(refClassID, newRef)
	if oldPinned {
		if newPinned {
			return 1, nil
		}
		return 1, t.RecordDependencies(ctx, ObjectAddress{obj.ClassID, obj.ObjectID, 0}, DepNormal, ObjectAddress{refClassID, newRef, 0})
	}
	if newPinned {
		return t.deleteRows(ctx, "pg_depend", "classid = ? AND objid = ? AND refclassid = ? AND refobjid = ?",
			id(obj.ClassID), id(obj.ObjectID), id(refClassID), id(oldRef))
	}
	return t.Exec(ctx, `UPDATE pg_depend SET refobjid = ? WHERE classid = ? AND objid = ? AND refclassid = ? AND refobjid = ?`,
		id(newRef), id(obj.ClassID), id(obj.ObjectID), id(refClassID), id(oldRef))
}

// DeleteComments removes the pg_description rows of obj; with a SubID only the row of that
// sub-object, with none every row of the object: DeleteComments (comment.c:326).
func (t *Tx) DeleteComments(ctx context.Context, obj ObjectAddress) error {
	where, args := "objoid = ? AND classoid = ?", []driver.Value{id(obj.ObjectID), id(obj.ClassID)}
	if obj.SubID != 0 {
		where, args = where+" AND objsubid = ?", append(args, int64(obj.SubID))
	}
	_, err := t.deleteRows(ctx, "pg_description", where, args...)
	return err
}
