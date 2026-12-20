package catalog

import (
	"context"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgtypes"
	"github.com/LeanFoundry/pqlite/internal/sqlitex"
)

// wrows is one row of each catalog that the writers cover, with fixed OIDs above the ones NewOID
// returns in these tests. The namespace is the exception: InsertNamespace allocates its OID.
type wrows struct {
	class      *Class
	attr       *Attribute
	typ        *Type
	attrdef    *AttrDef
	constraint *Constraint
	index      *Index
	sequence   *Sequence
	rewrite    *Rewrite
	tablespace *Tablespace
	namespace  *Namespace
}

const (
	wClass = 40001
	wType  = 40002
	wDef   = 40003
	wCon   = 40004
	wIndex = 40005
	wSeq   = 40006
	wRule  = 40007
	wSpace = 40008
)

// newWRows gives adjacent fields of one type different values, so that a writer or a scan function that
// swaps two columns fails the round trip.
func newWRows() *wrows {
	return &wrows{
		class: &Class{OID: wClass, Name: "wt", Namespace: 2200, Type: wType, OfType: 0, Owner: 10, AM: 2, Kind: 'r',
			Persistence: 'p', NAtts: 1, IsShared: false, HasIndex: true, Checks: 2, HasRules: true, Tablespace: 1663, ReplIdent: 'd', FileNode: wClass, Options: []string{"fillfactor=70", "autovacuum_enabled=false"}},
		attr: &Attribute{RelID: wClass, Name: "a", TypeID: 23, Len: 4, Num: 1, TypMod: -1, NDims: 2, ByVal: true, Align: 'i',
			Storage: 'p', NotNull: true, HasDef: false, HasMissing: true, Identity: 'a', Generated: 's', IsDropped: false,
			IsLocal: true, InhCount: 1, Collation: 950},
		typ: &Type{OID: wType, Name: "wt", Namespace: 2200, Owner: 10, Len: -1, ByVal: false, Typtype: 'c', Category: 'C',
			IsPreferred: false, IsDefined: true, Delim: ',', Relid: wClass, Subscript: 3, Elem: 4, Array: 40011, Input: 2290,
			Output: 2291, Receive: 2402, Send: 2403, ModIn: 5, ModOut: 6, Align: 'd', Storage: 'x', NotNull: true, BaseType: 8,
			TypMod: -1, NDims: 1, Collation: 950, Analyze: 7},
		attrdef: &AttrDef{OID: wDef, RelID: wClass, Num: 1, Bin: "{CONST :consttype 23}"},
		constraint: &Constraint{OID: wCon, Name: "wt_pkey", Namespace: 2200, Type: 'p', Deferrable: true, Deferred: false,
			Enforced: true, Validated: false, RelID: wClass, TypID: 11, IndID: wIndex, ParentID: 12, FRelID: 13, UpdType: 'a',
			DelType: 'c', MatchType: 's', IsLocal: true, InhCount: 3, NoInherit: false, Period: true,
			Key: []int16{1}, FKey: []int16{2}, DelSetCols: []int16{1, 2}, PFEqOp: []uint32{96}, PPEqOp: []uint32{97},
			FFEqOp: []uint32{98}, ExclOp: []uint32{99}, Bin: "{BOOL}"},
		index: &Index{IndexRelID: wIndex, RelID: wClass, NAtts: 2, NKeyAtts: 1, Unique: true, NullsNotDistinct: false, Primary: true,
			Exclusion: false, Immediate: true, Clustered: false, Valid: true, CheckXmin: false, Ready: true, Live: false,
			ReplIdent: true, Key: []int16{1, 2}, Option: []int16{3}, Collation: []uint32{950}, Class: []uint32{1978, 1979},
			Exprs: "{FUNCEXPR}", Pred: "{VAR}"},
		sequence: &Sequence{RelID: wSeq, TypID: 20, Start: 10, Increment: 2, Max: 9223372036854775807, Min: 5, Cache: 3},
		rewrite: &Rewrite{OID: wRule, Name: "_RETURN", Class: wClass, Type: '1', Enabled: 'O', IsInstead: true, Qual: "<>",
			Action: "({QUERY})"},
		tablespace: &Tablespace{OID: wSpace, Name: "wspace", Owner: 10, Options: []string{"random_page_cost=2"}},
		namespace:  &Namespace{Name: "wnsp", Owner: 10},
	}
}

func eq[T any](t *testing.T, what string, got, want *T) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%s = %+v, want %+v", what, got, want)
	}
}

func eqList[T any](t *testing.T, what string, got []*T, want ...*T) {
	t.Helper()
	if len(got) != len(want) {
		t.Errorf("%s has %d rows, want %d", what, len(got), len(want))
		return
	}
	for i := range got {
		eq(t, what, got[i], want[i])
	}
}

// must returns v, or panics with err; a test defers guard to report the panic as its failure.
func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

func guard(t *testing.T) {
	if r := recover(); r != nil {
		t.Fatal(r)
	}
}

// check reads every row through s and compares it with w, or expects it to be absent.
func (w *wrows) check(t *testing.T, s *Snapshot, present bool) {
	t.Helper()
	defer guard(t)
	ctx := context.Background()
	c, a, ty, ad, co, ix, sq, rw, ts, ns := w.class, w.attr, w.typ, w.attrdef, w.constraint, w.index, w.sequence, w.rewrite, w.tablespace, w.namespace
	if !present {
		c, a, ty, ad, co, ix, sq, rw, ts, ns = nil, nil, nil, nil, nil, nil, nil, nil, nil, nil
	}
	eq(t, "Class", must(s.Class(ctx, wClass)), c)
	eq(t, "ClassByName", must(s.ClassByName(ctx, w.class.Name, w.class.Namespace)), c)
	eq(t, "Type", must(s.Type(ctx, wType)), ty)
	eq(t, "AttrDef", must(s.AttrDef(ctx, wClass, 1)), ad)
	eq(t, "AttrDefByOID", must(s.AttrDefByOID(ctx, wDef)), ad)
	eq(t, "Constraint", must(s.Constraint(ctx, wCon)), co)
	eq(t, "ConstraintByName", must(s.ConstraintByName(ctx, wClass, w.constraint.Name)), co)
	eq(t, "Index", must(s.Index(ctx, wIndex)), ix)
	eq(t, "Sequence", must(s.Sequence(ctx, wSeq)), sq)
	eq(t, "RewriteOf", must(s.RewriteOf(ctx, wClass)), rw)
	eq(t, "RewriteByOID", must(s.RewriteByOID(ctx, wRule)), rw)
	eq(t, "Tablespace", must(s.Tablespace(ctx, wSpace)), ts)
	eq(t, "TablespaceByName", must(s.TablespaceByName(ctx, w.tablespace.Name)), ts)
	eq(t, "Namespace", must(s.Namespace(ctx, w.namespace.OID)), ns)
	eq(t, "NamespaceByName", must(s.NamespaceByName(ctx, w.namespace.Name)), ns)
	if present {
		eqList(t, "Attributes", must(s.Attributes(ctx, wClass)), a)
		eqList(t, "AttrDefs", must(s.AttrDefs(ctx, wClass)), ad)
		eqList(t, "ConstraintsOf", must(s.ConstraintsOf(ctx, wClass)), co)
		eqList(t, "IndexesOf", must(s.IndexesOf(ctx, wClass)), ix)
	} else {
		eqList[Attribute](t, "Attributes", must(s.Attributes(ctx, wClass)))
		eqList[AttrDef](t, "AttrDefs", must(s.AttrDefs(ctx, wClass)))
		eqList[Constraint](t, "ConstraintsOf", must(s.ConstraintsOf(ctx, wClass)))
		eqList[Index](t, "IndexesOf", must(s.IndexesOf(ctx, wClass)))
	}
}

func (w *wrows) insert(t *testing.T, tx *Tx) {
	t.Helper()
	ctx := context.Background()
	oid, err := tx.InsertNamespace(ctx, w.namespace.Name, w.namespace.Owner)
	if err != nil {
		t.Fatal(err)
	}
	w.namespace.OID = oid
	for what, err := range map[string]error{
		"InsertClass":      tx.InsertClass(ctx, w.class),
		"InsertAttribute":  tx.InsertAttribute(ctx, w.attr),
		"InsertType":       tx.InsertType(ctx, w.typ),
		"InsertAttrDef":    tx.InsertAttrDef(ctx, w.attrdef),
		"InsertConstraint": tx.InsertConstraint(ctx, w.constraint),
		"InsertIndex":      tx.InsertIndex(ctx, w.index),
		"InsertSequence":   tx.InsertSequence(ctx, w.sequence),
		"InsertRewrite":    tx.InsertRewrite(ctx, w.rewrite),
		"InsertTablespace": tx.InsertTablespace(ctx, w.tablespace),
	} {
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
}

// update changes w, and the stored rows with it.
func (w *wrows) update(t *testing.T, tx *Tx) {
	t.Helper()
	ctx := context.Background()
	w.class.Name, w.class.NAtts, w.class.HasIndex, w.class.Kind = "wt2", 2, false, 'v'
	w.attr.Name, w.attr.NotNull, w.attr.TypMod = "b", false, 7
	w.typ.Name, w.typ.Array = "wt2", 0
	w.constraint.Name, w.constraint.Validated, w.constraint.Key = "wt_chk", true, []int16{1, 2}
	w.sequence.Increment, w.sequence.Cycle = 5, true
	w.namespace.Name = "wnsp2"
	w.tablespace.Name, w.tablespace.Options = "wspace2", []string{"seq_page_cost=3", "effective_io_concurrency=5"}
	for what, err := range map[string]error{
		"UpdateClass":      tx.UpdateClass(ctx, w.class),
		"UpdateAttribute":  tx.UpdateAttribute(ctx, w.attr),
		"UpdateType":       tx.UpdateType(ctx, w.typ),
		"UpdateConstraint": tx.UpdateConstraint(ctx, w.constraint),
		"UpdateSequence":   tx.UpdateSequence(ctx, w.sequence),
		"UpdateNamespace":  tx.UpdateNamespace(ctx, w.namespace),
		"UpdateTablespace": tx.UpdateTablespace(ctx, w.tablespace),
	} {
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
}

func (w *wrows) delete(t *testing.T, tx *Tx) {
	t.Helper()
	ctx := context.Background()
	for what, err := range map[string]error{
		"DeleteClass":      tx.DeleteClass(ctx, wClass),
		"DeleteAttributes": tx.DeleteAttributes(ctx, wClass),
		"DeleteType":       tx.DeleteType(ctx, wType),
		"DeleteAttrDef":    tx.DeleteAttrDef(ctx, wDef),
		"DeleteConstraint": tx.DeleteConstraint(ctx, wCon),
		"DeleteIndex":      tx.DeleteIndex(ctx, wIndex),
		"DeleteSequence":   tx.DeleteSequence(ctx, wSeq),
		"DeleteRewrite":    tx.DeleteRewrite(ctx, wRule),
		"DeleteTablespace": tx.DeleteTablespace(ctx, wSpace),
		"DeleteNamespace":  tx.DeleteNamespace(ctx, w.namespace.OID),
	} {
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
}

// checkBoth checks the rows through the Tx and, after COMMIT, through a new snapshot.
func (w *wrows) checkBoth(t *testing.T, db *sqlitex.DB, c *Cache, tx *Tx, present bool) {
	t.Helper()
	w.check(t, tx.Snapshot, present)
	end(t, tx, db.Writer(), "COMMIT")
	s, _ := reader(t, db, c)
	w.check(t, s, present)
}

func TestWritersRoundTrip(t *testing.T) {
	db := newDB(t)
	c := NewCache(2 << 20)
	w := newWRows()

	tx := begin(t, c, db.Writer())
	w.insert(t, tx)
	w.checkBoth(t, db, c, tx, true)

	tx = begin(t, c, db.Writer())
	w.update(t, tx)
	w.checkBoth(t, db, c, tx, true)

	tx = begin(t, c, db.Writer())
	w.delete(t, tx)
	w.checkBoth(t, db, c, tx, false)
}

func TestWritersDependencies(t *testing.T) {
	defer guard(t)
	ctx := context.Background()
	db := newDB(t)
	c := NewCache(2 << 20)
	const rel = 1259
	x, y := ObjectAddress{rel, 41001, 0}, ObjectAddress{rel, 41002, 0}
	r1, r1c2, r2 := ObjectAddress{rel, 41010, 0}, ObjectAddress{rel, 41010, 2}, ObjectAddress{rel, 41011, 0}
	dep := func(obj, ref ObjectAddress) *Depend { return &Depend{Obj: obj, Ref: ref, Type: DepNormal} }
	pinned, pinned2 := ObjectAddress{rel, 1255, 0}, ObjectAddress{rel, 1249, 0}
	count := func(t *testing.T, n int64, err error, want int64) {
		t.Helper()
		if err != nil || n != want {
			t.Fatalf("count = %d, %v, want %d", n, err, want)
		}
	}

	tx := begin(t, c, db.Writer())
	for _, d := range []*Depend{dep(x, r1), dep(y, r1), dep(x, r1c2)} {
		if err := tx.RecordDependencies(ctx, d.Obj, d.Type, d.Ref); err != nil {
			t.Fatal(err)
		}
	}
	n, err := tx.ChangeDependency(ctx, x, r1.ClassID, r1.ObjectID, r2.ObjectID)
	count(t, n, err, 2)
	check := func(t *testing.T, s *Snapshot) {
		t.Helper()
		eqList(t, "Dependents(r1)", must(s.Dependents(ctx, r1)), dep(y, r1))
		eqList(t, "Dependents(r2)", must(s.Dependents(ctx, r2)), dep(x, r2), dep(x, ObjectAddress{rel, 41011, 2}))
		eqList(t, "References(x)", must(s.References(ctx, x)), dep(x, r2), dep(x, ObjectAddress{rel, 41011, 2}))
	}
	check(t, tx.Snapshot)
	end(t, tx, db.Writer(), "COMMIT")
	s, _ := reader(t, db, c)
	check(t, s)

	tx = begin(t, c, db.Writer())
	// both pinned: nothing to do, and 1 so that the caller sees no error
	n, err = tx.ChangeDependency(ctx, y, rel, pinned.ObjectID, pinned2.ObjectID)
	count(t, n, err, 1)
	eqList(t, "References(y)", must(tx.References(ctx, y)), dep(y, r1))
	// old pinned: a new NORMAL dependency
	n, err = tx.ChangeDependency(ctx, y, rel, pinned.ObjectID, r2.ObjectID)
	count(t, n, err, 1)
	eqList(t, "References(y)", must(tx.References(ctx, y)), dep(y, r1), dep(y, r2))
	// new pinned: the rows go
	n, err = tx.ChangeDependency(ctx, x, rel, r2.ObjectID, pinned.ObjectID)
	count(t, n, err, 2)
	eqList[Depend](t, "References(x)", must(tx.References(ctx, x)))

	for _, sub := range []int32{0, 1, 2} {
		if _, err := tx.Exec(ctx, `INSERT INTO pg_description VALUES (?, ?, ?, 'c')`, int64(x.ObjectID), int64(rel), int64(sub)); err != nil {
			t.Fatal(err)
		}
	}
	comments := func() int64 {
		return scalar(t, db.Writer(), `SELECT count(*) FROM pg_description WHERE objoid = ?`, int64(x.ObjectID)).(int64)
	}
	if err := tx.DeleteComments(ctx, ObjectAddress{rel, x.ObjectID, 2}); err != nil || comments() != 2 {
		t.Fatalf("DeleteComments with a subid left %d rows, %v, want 2", comments(), err)
	}
	if err := tx.DeleteComments(ctx, x); err != nil || comments() != 0 {
		t.Fatalf("DeleteComments left %d rows, %v, want 0", comments(), err)
	}

	n, err = tx.DeleteDependencies(ctx, y)
	count(t, n, err, 2)
	eqList[Depend](t, "References(y)", must(tx.References(ctx, y)))
	eqList[Depend](t, "Dependents(r1)", must(tx.Dependents(ctx, r1)))
	end(t, tx, db.Writer(), "COMMIT")
	s, _ = reader(t, db, c)
	eqList[Depend](t, "Dependents(r2)", must(s.Dependents(ctx, r2)))
}

func TestWritersRollback(t *testing.T) {
	defer guard(t)
	ctx := context.Background()
	db := newDB(t)
	c := NewCache(2 << 20)
	w := newWRows()
	tx := begin(t, c, db.Writer())
	w.insert(t, tx)
	if err := tx.RecordDependencies(ctx, ObjectAddress{1259, wClass, 0}, DepNormal, ObjectAddress{2615, w.namespace.OID, 0}); err != nil {
		t.Fatal(err)
	}
	w.check(t, tx.Snapshot, true)
	end(t, tx, db.Writer(), "ROLLBACK")

	s, _ := reader(t, db, c)
	w.check(t, s, false)
	eqList[Depend](t, "Dependents", must(s.Dependents(ctx, ObjectAddress{2615, w.namespace.OID, 0})))
	for table, col := range map[string]string{"pg_class": "oid", "pg_attribute": "attrelid", "pg_type": "oid", "pg_attrdef": "oid",
		"pg_constraint": "oid", "pg_index": "indexrelid", "pg_sequence": "seqrelid", "pg_rewrite": "oid", "pg_tablespace": "oid"} {
		if n := scalar(t, db.Writer(), `SELECT count(*) FROM "`+table+`" WHERE `+col+` BETWEEN 40000 AND 40999`); n != int64(0) {
			t.Errorf("%s has %v rows after ROLLBACK, want 0", table, n)
		}
	}
}

func TestChanged(t *testing.T) {
	db := newDB(t)
	tx := begin(t, NewCache(2<<20), db.Writer())
	if tx.Changed() {
		t.Error("Changed is true before any Exec")
	}
	insertNS(t, tx, "ch")
	if !tx.Changed() {
		t.Error("Changed is false after an Exec")
	}
	end(t, tx, db.Writer(), "ROLLBACK")
}

func TestOIDFloor(t *testing.T) {
	defer guard(t)
	ctx := context.Background()
	db := newDB(t)
	w := db.Writer()
	c := NewCache(2 << 20)
	tx := begin(t, c, w)
	if got := must(tx.NewOID(ctx)); got != 16384 {
		t.Errorf("the default floor gave %d, want 16384", got)
	}
	end(t, tx, w, "ROLLBACK")

	// The floor belongs to the Cache, so a Tx made afterwards uses it.
	db = newDB(t)
	w = db.Writer()
	c = NewCache(2 << 20)
	c.SetOIDFloor(12000)
	exec(t, w, `UPDATE pqlite_meta SET value = 12000 WHERE key = 'next_oid'`) // Init leaves it after its constraints
	tx = begin(t, c, w)
	for _, want := range []uint32{12000, 12001} {
		if got := must(tx.NewOID(ctx)); got != want {
			t.Errorf("a floor of 12000 gave %d, want %d", got, want)
		}
	}
	if got := scalar(t, w, `SELECT value FROM pqlite_meta WHERE key = 'next_oid'`); got != int64(12002) {
		t.Errorf("next_oid = %v, want 12002", got)
	}
	end(t, tx, w, "ROLLBACK")
}

func TestDependentsOrder(t *testing.T) {
	defer guard(t)
	ctx := context.Background()
	db := newDB(t)
	c := NewCache(2 << 20)
	ref := func(sub int32) ObjectAddress { return ObjectAddress{1259, 42000, sub} }
	tx := begin(t, c, db.Writer())
	// inserted in this order; the dependers are in descending OID order on purpose
	for _, d := range []struct {
		obj uint32
		sub int32
	}{{42005, 2}, {42004, 0}, {42003, 1}, {42002, 1}, {42001, 2}} {
		if err := tx.RecordDependencies(ctx, ObjectAddress{1259, d.obj, 0}, DepNormal, ref(d.sub)); err != nil {
			t.Fatal(err)
		}
	}
	ids := func(l []*Depend) (out []uint32) {
		for _, d := range l {
			out = append(out, d.Obj.ObjectID)
		}
		return out
	}
	// pg_depend_reference_index order: the sub-object number, then insertion order
	check := func(t *testing.T, s *Snapshot) {
		t.Helper()
		if got, want := ids(must(s.Dependents(ctx, ref(0)))), []uint32{42004, 42003, 42002, 42005, 42001}; !reflect.DeepEqual(got, want) {
			t.Errorf("Dependents(whole object) = %v, want %v", got, want)
		}
		if got, want := ids(must(s.Dependents(ctx, ref(1)))), []uint32{42003, 42002}; !reflect.DeepEqual(got, want) {
			t.Errorf("Dependents(sub 1) = %v, want %v", got, want)
		}
	}
	check(t, tx.Snapshot)
	end(t, tx, db.Writer(), "COMMIT")
	s, _ := reader(t, db, c)
	check(t, s)
}

func TestPhysNames(t *testing.T) {
	for _, tc := range []struct {
		oid        uint32
		name, att  string
		num        int16
		table, col string
	}{
		{1259, "pg_class", "relname", 2, `"pg_class"`, `"relname"`},
		{11999, "pg_x", "a b", 1, `"pg_x"`, `"a b"`},
		{12000, "v", "relname", 3, "t12000", "c3"},
		{16384, "t1", "a", 1, "t16384", "c1"},
	} {
		c := &Class{OID: tc.oid, Name: tc.name}
		if got := PhysTable(c); got != tc.table {
			t.Errorf("PhysTable(%d) = %s, want %s", tc.oid, got, tc.table)
		}
		if got := PhysColumn(c, &Attribute{RelID: tc.oid, Name: tc.att, Num: tc.num}); got != tc.col {
			t.Errorf("PhysColumn(%d, %s) = %s, want %s", tc.oid, tc.att, got, tc.col)
		}
	}
}

// The accounted bytes of the rows that the writers add must be what the cache holds.
func TestCacheCapWrittenRows(t *testing.T) {
	ctx := context.Background()
	db := newDB(t)
	c := NewCache(2 << 20)
	const n = 1500
	long := strings.Repeat("x", 200)
	tx := begin(t, c, db.Writer())
	for i := uint32(0); i < n; i++ {
		rel, other := 50000+i, 60000+i
		for _, err := range []error{
			tx.InsertConstraint(ctx, &Constraint{OID: rel, Name: "c" + long[:int(i%50)], RelID: rel, Type: 'f', Key: []int16{1, 2}, FKey: []int16{1}, PFEqOp: []uint32{96, 97}, Bin: long}),
			tx.InsertIndex(ctx, &Index{IndexRelID: rel, RelID: rel, NAtts: 2, NKeyAtts: 2, Key: []int16{1, 2}, Collation: []uint32{0, 0}, Class: []uint32{1978, 1978}, Option: []int16{0, 0}, Pred: long}),
			tx.InsertAttrDef(ctx, &AttrDef{OID: rel, RelID: rel, Num: 1, Bin: long}),
			tx.InsertSequence(ctx, &Sequence{RelID: rel, TypID: 20}),
			tx.InsertRewrite(ctx, &Rewrite{OID: rel, Name: "_RETURN", Class: rel, Type: '1', Qual: "<>", Action: long}),
			tx.RecordDependencies(ctx, ObjectAddress{1259, rel, 0}, DepNormal, ObjectAddress{1259, other, 0}, ObjectAddress{1259, other, 1}),
		} {
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	end(t, tx, db.Writer(), "COMMIT")

	r, err := db.OpenReader()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	for _, capBytes := range []int{2 << 20, 256 << 10} {
		t.Run(byteName(capBytes), func(t *testing.T) {
			defer guard(t)
			before := heapInUse()
			c := NewCache(capBytes)
			s, err := c.Begin(ctx, r)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			for i := uint32(0); i < n; i++ {
				rel := 50000 + i
				must(s.Constraint(ctx, rel))
				must(s.ConstraintsOf(ctx, rel))
				must(s.ConstraintByName(ctx, rel, "c"+long[:int(i%50)]))
				must(s.Index(ctx, rel))
				must(s.IndexesOf(ctx, rel))
				must(s.AttrDef(ctx, rel, 1))
				must(s.AttrDefs(ctx, rel))
				must(s.Sequence(ctx, rel))
				must(s.RewriteOf(ctx, rel))
				must(s.Dependents(ctx, ObjectAddress{1259, 60000 + i, 0}))
				must(s.References(ctx, ObjectAddress{1259, rel, 0}))
				if c.Bytes() > capBytes {
					t.Fatalf("after %d relations Bytes() = %d, over the cap %d", i, c.Bytes(), capBytes)
				}
			}
			if c.evictions == 0 {
				t.Error("no entry was evicted")
			}
			after := heapInUse()
			runtime.KeepAlive(c)
			if grown := int(after) - int(before); grown > c.Bytes()+c.Bytes()/50 {
				t.Errorf("heap grew by %d bytes, over the accounted %d: the size functions count too little", grown, c.Bytes())
			}
			if c.Bytes() < capBytes/10*9 {
				t.Errorf("Bytes() = %d, under 90%% of the cap %d", c.Bytes(), capBytes)
			}
		})
	}
}

// The cache shares the rows and lists it returns, and a caller that changes them changes what later
// snapshots read.
func TestSnapshotRowsAreNotShared(t *testing.T) {
	defer guard(t)
	ctx := context.Background()
	db := newDB(t)
	c := NewCache(2 << 20)
	ref := ObjectAddress{1259, 46000, 0}
	order := func(s *Snapshot) (out []uint32) {
		for _, d := range must(s.Dependents(ctx, ref)) {
			out = append(out, d.Obj.ObjectID)
		}
		return out
	}
	tx := begin(t, c, db.Writer())
	for _, o := range []uint32{46001, 46003, 46002} {
		if err := tx.RecordDependencies(ctx, ObjectAddress{1259, o, 0}, DepNormal, ref); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.InsertConstraint(ctx, &Constraint{OID: 47000, Name: "a", RelID: 1259, Type: 'c'}); err != nil {
		t.Fatal(err)
	}
	end(t, tx, db.Writer(), "COMMIT")

	want := []uint32{46001, 46003, 46002}
	sortDesc := func(s *Snapshot) {
		slices.SortFunc(must(s.Dependents(ctx, ref)), func(a, b *Depend) int { return int(b.Obj.ObjectID) - int(a.Obj.ObjectID) })
	}
	s1, _ := reader(t, db, c)
	sortDesc(s1) // the list the cache has just loaded
	s2, _ := reader(t, db, c)
	if got := order(s2); !reflect.DeepEqual(got, want) {
		t.Errorf("Dependents after the first caller sorted its result: %v, want %v", got, want)
	}
	sortDesc(s2) // the list the cache holds
	s3, _ := reader(t, db, c)
	if got := order(s3); !reflect.DeepEqual(got, want) {
		t.Errorf("Dependents after a sort of a cached list: %v, want %v", got, want)
	}

	// the natural read-modify-write of a row read before the Tx's first write
	must(s3.Constraint(ctx, 47000))
	tx = begin(t, c, db.Writer())
	co := must(tx.Constraint(ctx, 47000)).Clone()
	co.Name = "renamed"
	if err := tx.UpdateConstraint(ctx, co); err != nil {
		t.Fatal(err)
	}
	if got := must(tx.Constraint(ctx, 47000)).Name; got != "renamed" {
		t.Errorf("the Tx reads Name = %q after the update, want renamed", got)
	}
	end(t, tx, db.Writer(), "ROLLBACK")
	s4, _ := reader(t, db, c)
	if got := must(s4.Constraint(ctx, 47000)).Name; got != "a" {
		t.Errorf("after ROLLBACK a new snapshot reads Name = %q, want a", got)
	}
}

// A Tx reads again after a write what the write changed, for a list that it had cached before.
func TestReadWriteRead(t *testing.T) {
	defer guard(t)
	ctx := context.Background()
	db := newDB(t)
	tx := begin(t, NewCache(2<<20), db.Writer())
	ref := ObjectAddress{1259, 48000, 0}
	if n := len(must(tx.Dependents(ctx, ref))); n != 0 {
		t.Fatalf("Dependents has %d rows before the write, want 0", n)
	}
	if n := len(must(tx.AttrDefs(ctx, wClass))); n != 0 {
		t.Fatalf("AttrDefs has %d rows before the write, want 0", n)
	}
	if err := tx.RecordDependencies(ctx, ObjectAddress{1259, 48001, 0}, DepNormal, ref); err != nil {
		t.Fatal(err)
	}
	if err := tx.InsertAttrDef(ctx, &AttrDef{OID: wDef, RelID: wClass, Num: 1, Bin: "x"}); err != nil {
		t.Fatal(err)
	}
	if n := len(must(tx.Dependents(ctx, ref))); n != 1 {
		t.Errorf("Dependents has %d rows after the write, want 1", n)
	}
	if n := len(must(tx.AttrDefs(ctx, wClass))); n != 1 {
		t.Errorf("AttrDefs has %d rows after the write, want 1", n)
	}
	end(t, tx, db.Writer(), "ROLLBACK")
}

// An empty array is stored as NULL, as CreateConstraintEntry stores it, and reads back as nil.
func TestEmptyArrayIsNull(t *testing.T) {
	defer guard(t)
	ctx := context.Background()
	db := newDB(t)
	tx := begin(t, NewCache(2<<20), db.Writer())
	if err := tx.InsertConstraint(ctx, &Constraint{OID: wCon, Name: "e", RelID: wClass, Key: []int16{}, ExclOp: []uint32{}, FKey: []int16{1}}); err != nil {
		t.Fatal(err)
	}
	if got := scalar(t, db.Writer(), `SELECT conkey IS NULL AND conexclop IS NULL AND confkey IS NOT NULL FROM pg_constraint WHERE oid = ?`, int64(wCon)); got != int64(1) {
		t.Errorf("the empty arrays are stored as %v, want NULL", got)
	}
	co := must(tx.Constraint(ctx, wCon))
	if co.Key != nil || co.ExclOp != nil || !reflect.DeepEqual(co.FKey, []int16{1}) {
		t.Errorf("Key = %#v, ExclOp = %#v, FKey = %#v, want nil, nil, [1]", co.Key, co.ExclOp, co.FKey)
	}
	end(t, tx, db.Writer(), "ROLLBACK")
}

// A row that initdb generated, read through the accessors and written again under another key, is
// stored as it was: every column equal, the key columns excepted.
func TestWritersStoredForms(t *testing.T) {
	defer guard(t)
	ctx := context.Background()
	db := newDB(t)
	w := db.Writer()
	tx := begin(t, NewCache(2<<20), w)
	same := func(table, oldWhere, newWhere string, key ...int) {
		t.Helper()
		names := rows(t, w, `SELECT name FROM pragma_table_info(?)`, table)
		a, b := rows(t, w, `SELECT * FROM "`+table+`" WHERE `+oldWhere), rows(t, w, `SELECT * FROM "`+table+`" WHERE `+newWhere)
		if len(a) != 1 || len(b) != 1 {
			t.Fatalf("%s: %d and %d rows, want 1 and 1", table, len(a), len(b))
		}
		for i := range a[0] {
			if !slices.Contains(key, i) && !reflect.DeepEqual(a[0][i], b[0][i]) {
				t.Errorf("%s.%v: generated %T %v, written %T %v", table, names[i][0], a[0][i], a[0][i], b[0][i], b[0][i])
			}
		}
	}
	cl := *must(tx.Class(ctx, 1259))
	cl.OID, cl.Name = 45000, "zz"
	if err := tx.InsertClass(ctx, &cl); err != nil {
		t.Fatal(err)
	}
	same("pg_class", "oid = 1259", "oid = 45000", 0, 1)

	at := *must(tx.Attributes(ctx, 1259))[1]
	at.RelID = 45000
	if err := tx.InsertAttribute(ctx, &at); err != nil {
		t.Fatal(err)
	}
	same("pg_attribute", "attrelid = 1259 AND attnum = 2", "attrelid = 45000 AND attnum = 2", 0)

	ty := *must(tx.Type(ctx, 83))
	ty.OID, ty.Name = 45001, "zz"
	if err := tx.InsertType(ctx, &ty); err != nil {
		t.Fatal(err)
	}
	same("pg_type", "oid = 83", "oid = 45001", 0, 1)

	ix := must(tx.Index(ctx, 2662)).Clone()
	ix.IndexRelID = 45002
	if err := tx.InsertIndex(ctx, ix); err != nil {
		t.Fatal(err)
	}
	same("pg_index", "indexrelid = 2662", "indexrelid = 45002", 0)

	ts := *must(tx.Tablespace(ctx, 1663))
	ts.OID, ts.Name = 45003, "zz"
	if err := tx.InsertTablespace(ctx, &ts); err != nil {
		t.Fatal(err)
	}
	same("pg_tablespace", "oid = 1663", "oid = 45003", 0, 1)
	end(t, tx, w, "ROLLBACK")
}

// The role writers store the columns of Role and AuthMember, and the lookups read them back: the role that initdb
// generated, written again under another name, is stored as it was.
func TestRoleWriters(t *testing.T) {
	defer guard(t)
	ctx := context.Background()
	db := newDB(t)
	w := db.Writer()
	tx := begin(t, NewCache(2<<20), w)

	boot := must(tx.RoleByOID(ctx, 10))
	if boot == nil || boot.Name != "postgres" || !boot.Super || !boot.Inherit || !boot.CanLogin || boot.ConnLimit != -1 || boot.Password != nil || boot.ValidUntil != nil {
		t.Fatalf("role 10 = %+v, want the superuser postgres", boot)
	}
	if got := must(tx.RoleByName(ctx, "nosuch")); got != nil {
		t.Errorf("RoleByName(nosuch) = %+v, want nil", got)
	}
	cp := *boot
	cp.OID, cp.Name = 45010, "wr_copy"
	if err := tx.InsertRole(ctx, &cp); err != nil {
		t.Fatal(err)
	}
	a, b := rows(t, w, `SELECT * FROM pg_authid WHERE oid = 10`), rows(t, w, `SELECT * FROM pg_authid WHERE oid = 45010`)
	if len(a) != 1 || len(b) != 1 {
		t.Fatalf("%d and %d rows, want 1 and 1", len(a), len(b))
	}
	for i := 2; i < len(a[0]); i++ {
		if !reflect.DeepEqual(a[0][i], b[0][i]) {
			t.Errorf("pg_authid column %d: generated %T %v, written %T %v", i, a[0][i], a[0][i], b[0][i], b[0][i])
		}
	}

	pw := "SCRAM-SHA-256$4096:x"
	tstz, _ := pgtypes.Lookup(1184)
	valid, err := tstz.In("2030-01-02 03:04:05+00", -1, pgtypes.DefaultEnv())
	if err != nil {
		t.Fatal(err)
	}
	r := &Role{OID: 45011, Name: "wr_a", Super: false, Inherit: true, CreateRole: true, CreateDB: false, CanLogin: true, Replication: false,
		BypassRLS: true, ConnLimit: 7, Password: &pw, ValidUntil: valid}
	if err := tx.InsertRole(ctx, r); err != nil {
		t.Fatal(err)
	}
	eq(t, "RoleByName", must(tx.RoleByName(ctx, "wr_a")), r)
	eq(t, "RoleByOID", must(tx.RoleByOID(ctx, 45011)), r)
	if got := scalar(t, w, `SELECT rolvaliduntil FROM pg_authid WHERE oid = 45011`); !reflect.DeepEqual(got, valid) {
		t.Errorf("rolvaliduntil = %#v, want %#v", got, valid)
	}

	r2 := *r
	r2.Name, r2.Super, r2.Inherit, r2.CreateRole, r2.CreateDB, r2.CanLogin, r2.Replication, r2.BypassRLS = "wr_b", true, false, false, true, false, true, false
	r2.ConnLimit, r2.Password, r2.ValidUntil = -1, nil, nil
	if err := tx.UpdateRole(ctx, &r2); err != nil {
		t.Fatal(err)
	}
	eq(t, "RoleByName after the update", must(tx.RoleByName(ctx, "wr_b")), &r2)
	if got := must(tx.RoleByName(ctx, "wr_a")); got != nil {
		t.Errorf("RoleByName(wr_a) = %+v after the rename, want nil", got)
	}

	// Memberships: 45011 is a member of 45012, which is a member of 45013; the second row has other options.
	m1 := &AuthMember{OID: 45020, RoleID: 45012, Member: 45011, Grantor: 10, Admin: true, Inherit: false, SetOption: true}
	m2 := &AuthMember{OID: 45021, RoleID: 45013, Member: 45012, Grantor: 10, Admin: false, Inherit: true, SetOption: false}
	m3 := &AuthMember{OID: 45022, RoleID: 45012, Member: 45014, Grantor: 45011, Inherit: true, SetOption: true}
	for _, m := range []*AuthMember{m1, m2, m3} {
		if err := tx.InsertAuthMember(ctx, m); err != nil {
			t.Fatal(err)
		}
	}
	eqList(t, "AuthMembers(45012)", must(tx.AuthMembers(ctx, 45012)), m1, m3)
	eqList(t, "AuthMembers(45013)", must(tx.AuthMembers(ctx, 45013)), m2)
	for _, c := range []struct {
		member, role uint32
		want         bool
	}{{45011, 45012, true}, {45011, 45013, true}, {45012, 45011, false}, {45013, 45013, true}, {45014, 45012, true}, {45014, 45013, true}, {45011, 45014, false}} {
		if got := must(tx.IsMemberOf(ctx, c.member, c.role)); got != c.want {
			t.Errorf("IsMemberOf(%d, %d) = %v, want %v", c.member, c.role, got, c.want)
		}
	}

	u := *m1
	u.Admin, u.Inherit, u.SetOption = false, true, false
	if err := tx.UpdateAuthMember(ctx, &u); err != nil {
		t.Fatal(err)
	}
	eqList(t, "AuthMembers(45012) after the update", must(tx.AuthMembers(ctx, 45012)), &u, m3)

	if err := tx.DeleteAuthMember(ctx, 45022); err != nil {
		t.Fatal(err)
	}
	eqList(t, "AuthMembers(45012) after DeleteAuthMember", must(tx.AuthMembers(ctx, 45012)), &u)
	// The rows of 45012 as roleid and as member go; a row that has it as grantor stays.
	g := &AuthMember{OID: 45023, RoleID: 45015, Member: 45016, Grantor: 45012}
	if err := tx.InsertAuthMember(ctx, g); err != nil {
		t.Fatal(err)
	}
	if err := tx.DeleteAuthMembersOf(ctx, 45012); err != nil {
		t.Fatal(err)
	}
	if n := len(must(tx.AuthMembers(ctx, 45012))) + len(must(tx.AuthMembers(ctx, 45013))); n != 0 {
		t.Errorf("%d rows of the role 45012 as roleid or member remain, want 0", n)
	}
	eqList(t, "AuthMembers(45015)", must(tx.AuthMembers(ctx, 45015)), g)

	if err := tx.DeleteRole(ctx, 45011); err != nil {
		t.Fatal(err)
	}
	if got := must(tx.RoleByOID(ctx, 45011)); got != nil {
		t.Errorf("RoleByOID(45011) = %+v after DeleteRole, want nil", got)
	}
	end(t, tx, w, "ROLLBACK")
}
