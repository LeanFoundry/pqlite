package catalog

import (
	"context"
	"testing"
)

const (
	amBtree = 403
	amHash  = 405
)

func TestAggregate(t *testing.T) {
	ctx := context.Background()
	c := NewCache(2 << 20)
	s, _ := reader(t, newDB(t), c)

	got, err := s.Aggregate(ctx, 2803)
	if err != nil || got == nil {
		t.Fatalf("Aggregate(2803) = %+v, %v", got, err)
	}
	if got.FnOID != 2803 || got.Kind != 'n' || got.NumDirectArgs != 0 || got.TransFn != 1219 || got.FinalFn != 0 || got.TransType != 20 {
		t.Errorf("Aggregate(2803) = %+v, want count(*): kind n, transfn int8inc 1219, transtype 20", *got)
	}
	if got, err := s.Aggregate(ctx, 1258); err != nil || got != nil {
		t.Errorf("Aggregate(1258) = %+v, %v, want nil (textcat is no aggregate)", got, err)
	}

	before := c.queries.Load()
	for _, oid := range []uint32{2803, 1258} {
		if _, err := s.Aggregate(ctx, oid); err != nil {
			t.Fatal(err)
		}
	}
	if n := c.queries.Load() - before; n != 0 {
		t.Errorf("repeated Aggregate ran %d queries, want 0", n)
	}
}

// int4Family returns the btree operator family of int4 through DefaultOpclasses.
func int4Family(t *testing.T, s *Snapshot) uint32 {
	t.Helper()
	ocs, err := s.DefaultOpclasses(context.Background(), amBtree)
	if err != nil {
		t.Fatal(err)
	}
	for _, oc := range ocs {
		if oc.InType == 23 {
			return oc.Family
		}
	}
	t.Fatal("no default btree opclass for int4")
	return 0
}

func TestDefaultOpclasses(t *testing.T) {
	ctx := context.Background()
	c := NewCache(2 << 20)
	s, _ := reader(t, newDB(t), c)

	ocs, err := s.DefaultOpclasses(ctx, amBtree)
	if err != nil || len(ocs) == 0 {
		t.Fatalf("DefaultOpclasses(btree) = %d rows, %v", len(ocs), err)
	}
	var int4 *Opclass
	for i, oc := range ocs {
		if oc.Method != amBtree {
			t.Errorf("row %+v has method %d, want %d", *oc, oc.Method, amBtree)
		}
		if i > 0 && oc.OID <= ocs[i-1].OID {
			t.Errorf("rows not ordered by oid: %d after %d", oc.OID, ocs[i-1].OID)
		}
		switch oc.InType {
		case 23:
			int4 = oc
		case 28:
			t.Errorf("xid has the default btree opclass %+v, want none", *oc)
		}
	}
	if int4 == nil || int4.Family == 0 {
		t.Fatalf("no default btree opclass for int4: %+v", int4)
	}
	hash, err := s.DefaultOpclasses(ctx, amHash)
	if err != nil || len(hash) == 0 {
		t.Fatalf("DefaultOpclasses(hash) = %d rows, %v", len(hash), err)
	}
	for _, oc := range hash {
		if oc.Method != amHash {
			t.Errorf("hash row %+v has method %d", *oc, oc.Method)
		}
	}
	if none, err := s.DefaultOpclasses(ctx, 1); err != nil || len(none) != 0 {
		t.Errorf("DefaultOpclasses(1) = %d rows, %v, want none", len(none), err)
	}

	before := c.queries.Load()
	for _, am := range []uint32{amBtree, amHash, 1} {
		if _, err := s.DefaultOpclasses(ctx, am); err != nil {
			t.Fatal(err)
		}
	}
	if n := c.queries.Load() - before; n != 0 {
		t.Errorf("repeated DefaultOpclasses ran %d queries, want 0", n)
	}
}

func TestAmop(t *testing.T) {
	ctx := context.Background()
	c := NewCache(2 << 20)
	s, _ := reader(t, newDB(t), c)
	fam := int4Family(t, s)

	for _, tc := range []struct {
		strategy int16
		want     uint32
	}{{1, 97}, {3, 96}, {5, 521}, {2, 523}, {4, 525}, {6, 0}} {
		if got, err := s.AmopOperator(ctx, fam, 23, 23, tc.strategy); err != nil || got != tc.want {
			t.Errorf("AmopOperator(int4, strategy %d) = %d, %v, want %d", tc.strategy, got, err, tc.want)
		}
	}
	if got, err := s.AmopOperator(ctx, fam, 23, 28, 1); err != nil || got != 0 {
		t.Errorf("AmopOperator(int4, xid, 1) = %d, %v, want 0", got, err)
	}
	if got, err := s.AmopOperator(ctx, 1, 23, 23, 1); err != nil || got != 0 {
		t.Errorf("AmopOperator(family 1, ...) = %d, %v, want 0", got, err)
	}

	// int4 < int4 (97) is a search operator of btree integer_ops with strategy 1, and of no other
	// family the btree and hash methods share.
	amops, err := s.AmopsByOperator(ctx, 97)
	if err != nil || len(amops) == 0 {
		t.Fatalf("AmopsByOperator(97) = %d rows, %v", len(amops), err)
	}
	found := false
	for i, a := range amops {
		if a.Opr != 97 {
			t.Errorf("row %+v has operator %d, want 97", *a, a.Opr)
		}
		if i > 0 && a.Family < amops[i-1].Family {
			t.Errorf("rows not ordered by family: %d after %d", a.Family, amops[i-1].Family)
		}
		if a.Family == fam && a.Left == 23 && a.Right == 23 && a.Method == amBtree && a.Strategy == 1 {
			found = true
		}
	}
	if !found {
		t.Errorf("AmopsByOperator(97) lacks int4_ops strategy 1: %d rows", len(amops))
	}
	if none, err := s.AmopsByOperator(ctx, 99999); err != nil || len(none) != 0 {
		t.Errorf("AmopsByOperator(99999) = %d rows, %v, want none", len(none), err)
	}

	before := c.queries.Load()
	if _, err := s.AmopOperator(ctx, fam, 23, 23, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AmopOperator(ctx, fam, 23, 28, 1); err != nil {
		t.Fatal(err)
	}
	for _, opr := range []uint32{97, 99999} {
		if _, err := s.AmopsByOperator(ctx, opr); err != nil {
			t.Fatal(err)
		}
	}
	if n := c.queries.Load() - before; n != 0 {
		t.Errorf("repeated lookups ran %d queries, want 0", n)
	}
}

// A new catalog version starts a new generation: the lists are loaded again.
func TestOpclassInvalidation(t *testing.T) {
	ctx := context.Background()
	db := newDB(t)
	c := NewCache(2 << 20)
	s1, _ := reader(t, db, c)
	fam := int4Family(t, s1)
	if _, err := s1.AmopOperator(ctx, fam, 23, 23, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := s1.AmopsByOperator(ctx, 97); err != nil {
		t.Fatal(err)
	}
	if _, err := s1.Aggregate(ctx, 2803); err != nil {
		t.Fatal(err)
	}

	exec(t, db.Writer(), `UPDATE pqlite_meta SET value = value + 1 WHERE key = 'catalog_version'`)
	s2, _ := reader(t, db, c)
	if s2.Version() != s1.Version()+1 {
		t.Fatalf("versions %d and %d, want consecutive", s1.Version(), s2.Version())
	}
	before := c.queries.Load()
	if _, err := s2.DefaultOpclasses(ctx, amBtree); err != nil {
		t.Fatal(err)
	}
	if _, err := s2.AmopOperator(ctx, fam, 23, 23, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := s2.AmopsByOperator(ctx, 97); err != nil {
		t.Fatal(err)
	}
	if _, err := s2.Aggregate(ctx, 2803); err != nil {
		t.Fatal(err)
	}
	if n := c.queries.Load() - before; n != 4 {
		t.Errorf("lookups in the new version ran %d queries, want 4", n)
	}
}

func TestRange(t *testing.T) {
	ctx := context.Background()
	c := NewCache(2 << 20)
	s, _ := reader(t, newDB(t), c)

	// int4range and its multirange int4multirange, whose subtype is int4.
	for _, typ := range []uint32{3904, 4451} {
		got, err := s.Range(ctx, typ)
		if err != nil || got == nil {
			t.Fatalf("Range(%d) = %+v, %v", typ, got, err)
		}
		if got.Type != 3904 || got.Subtype != 23 || got.Multirange != 4451 {
			t.Errorf("Range(%d) = %+v, want int4range 3904 over int4 23 with multirange 4451", typ, *got)
		}
	}
	if got, err := s.Range(ctx, 23); err != nil || got != nil {
		t.Errorf("Range(23) = %+v, %v, want nil (int4 is no range)", got, err)
	}
	before := c.queries.Load()
	for _, typ := range []uint32{3904, 4451, 23} {
		if _, err := s.Range(ctx, typ); err != nil {
			t.Fatal(err)
		}
	}
	if n := c.queries.Load() - before; n != 0 {
		t.Errorf("repeated Range ran %d queries, want 0", n)
	}
}
