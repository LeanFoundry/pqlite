package catalog

import (
	"context"
	"reflect"
	"testing"
)

func TestPartitionRows(t *testing.T) {
	ctx := context.Background()
	db := newDB(t)
	cache := NewCache(2 << 20)
	tx := begin(t, cache, db.Writer())
	defer tx.Close()

	const root, p1, p2 uint32 = 42001, 42002, 42003
	cl := func(oid uint32, name string) *Class {
		return &Class{OID: oid, Name: name, Namespace: 2200, Owner: 10, Kind: 'r', Persistence: 'p', NAtts: 1, Tablespace: 1663}
	}
	r := cl(root, "part_root")
	r.Kind, r.AM, r.HasSubclass = 'p', 0, true
	if err := tx.InsertClass(ctx, r); err != nil {
		t.Fatal(err)
	}
	pt := &PartitionedTable{RelID: root, Strat: 'l', NAtts: 1, Attrs: []int16{1}, Class: []uint32{3126}, Collation: []uint32{100}}
	if err := tx.InsertPartitionedTable(ctx, pt); err != nil {
		t.Fatal(err)
	}
	got, err := tx.PartitionedTable(ctx, root)
	if err != nil || !reflect.DeepEqual(got, pt) {
		t.Fatalf("PartitionedTable = %+v, %v; want %+v", got, err, pt)
	}
	if got, err := tx.PartitionedTable(ctx, p1); err != nil || got != nil {
		t.Fatalf("PartitionedTable of a table that is not partitioned = %+v, %v; want nil", got, err)
	}

	// U5: pg_inherits first, and the Class that is read next has its Parent.
	for i, c := range []*Class{cl(p1, "part_a"), cl(p2, "part_default")} {
		if err := tx.InsertInherits(ctx, c.OID, root, int32(i+1)); err != nil {
			t.Fatal(err)
		}
		c.IsPartition, c.PartBound = true, "{PARTITIONBOUNDSPEC}"
		if err := tx.InsertClass(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
	for _, oid := range []uint32{p1, p2} {
		c, err := tx.Class(ctx, oid)
		if err != nil || c == nil || !c.IsPartition || c.Parent != root || c.PartBound != "{PARTITIONBOUNDSPEC}" {
			t.Fatalf("Class(%d) = %+v, %v; want a partition of %d with its bound", oid, c, err, root)
		}
		if got, want := PhysTable(c), "t42001"; got != want {
			t.Fatalf("PhysTable(%d) = %s, want %s", oid, got, want)
		}
	}
	if c, err := tx.Class(ctx, root); err != nil || c.IsPartition || !c.HasSubclass || c.Parent != 0 || c.PartBound != "" {
		t.Fatalf("Class(root) = %+v, %v", c, err)
	}

	if c, _ := tx.Class(ctx, root); c.Root != 0 || c.TreeRoot() != root {
		t.Fatalf("Root of the root = %d, TreeRoot %d; want 0 and %d", c.Root, c.TreeRoot(), root)
	}

	// A partition of a partition: the Root of a tree of any depth is the top, and PhysTable is its table.
	const mid, leaf uint32 = 42004, 42005
	for i, c := range []*Class{cl(mid, "part_mid"), cl(leaf, "part_leaf")} {
		parent := []uint32{p1, mid}[i]
		if err := tx.InsertInherits(ctx, c.OID, parent, 1); err != nil {
			t.Fatal(err)
		}
		c.IsPartition, c.PartBound = true, "{PARTITIONBOUNDSPEC}"
		if err := tx.InsertClass(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
	for _, oid := range []uint32{p1, mid, leaf} {
		c, err := tx.Class(ctx, oid)
		if err != nil || c == nil || c.Root != root || c.TreeRoot() != root || PhysTable(c) != "t42001" {
			t.Fatalf("Class(%d) = %+v, %v; want the Root %d", oid, c, err, root)
		}
	}
	if c, _ := tx.Class(ctx, leaf); c.Parent != mid {
		t.Fatalf("Parent of the leaf = %d, want %d", c.Parent, mid)
	}
	if err := tx.DeleteInherits(ctx, leaf); err != nil {
		t.Fatal(err)
	}
	if err := tx.DeleteInherits(ctx, mid); err != nil {
		t.Fatal(err)
	}
	if err := tx.DeleteClass(ctx, leaf); err != nil {
		t.Fatal(err)
	}
	if err := tx.DeleteClass(ctx, mid); err != nil {
		t.Fatal(err)
	}

	parts, err := tx.PartitionsOf(ctx, root)
	if err != nil || len(parts) != 2 || parts[0].OID != p1 || parts[1].OID != p2 {
		t.Fatalf("PartitionsOf = %+v, %v; want %d, %d", parts, err, p1, p2)
	}

	// UpdateClass keeps what pg_class holds, and UpdatePartDefault sets partdefid.
	upd := *parts[0]
	upd.Persistence = 'u'
	if err := tx.UpdateClass(ctx, &upd); err != nil {
		t.Fatal(err)
	}
	if c, _ := tx.Class(ctx, p1); !c.IsPartition || c.Parent != root || c.PartBound == "" || c.Persistence != 'u' {
		t.Fatalf("after UpdateClass: %+v", c)
	}
	if err := tx.UpdatePartDefault(ctx, root, p2); err != nil {
		t.Fatal(err)
	}
	if got, _ := tx.PartitionedTable(ctx, root); got.DefID != p2 {
		t.Fatalf("DefID = %d, want %d", got.DefID, p2)
	}

	if err := tx.DeleteInherits(ctx, p2); err != nil {
		t.Fatal(err)
	}
	if err := tx.DeletePartitionedTable(ctx, root); err != nil {
		t.Fatal(err)
	}
	if got, _ := tx.PartitionedTable(ctx, root); got != nil {
		t.Fatalf("PartitionedTable after delete = %+v", got)
	}
	if parts, _ := tx.PartitionsOf(ctx, root); len(parts) != 1 || parts[0].OID != p1 {
		t.Fatalf("PartitionsOf after DeleteInherits = %+v", parts)
	}
}
