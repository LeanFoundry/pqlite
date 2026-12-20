package catalog

import (
	"context"
	"slices"
	"testing"
)

// TestDescriptionLookups: Description reads the pg_description row of the object, the sub-object and,
// unless the class is 0, the catalog; SharedDescription, RoleOID and RoleName read their catalogs by key.
func TestDescriptionLookups(t *testing.T) {
	ctx := context.Background()
	db := newDB(t)
	w := db.Writer()
	exec(t, w, `INSERT INTO pg_description (objoid, classoid, objsubid, description) VALUES (16384, 1259, 0, 'a table'), (16384, 1259, 2, 'a column'), (16384, 1247, 0, 'a type')`)
	exec(t, w, `INSERT INTO pg_shdescription (objoid, classoid, description) VALUES (16385, 1260, 'a role')`)
	s, _ := reader(t, db, NewCache(2<<20))
	for _, c := range []struct {
		obj, class uint32
		sub        int32
		want       string
		found      bool
	}{
		{16384, 1259, 0, "a table", true},
		{16384, 1259, 2, "a column", true},
		{16384, 1259, 1, "", false},
		{16384, 1247, 0, "a type", true},
		{16384, 2615, 0, "", false},
		{16384, 0, 0, "a table", true}, // any class: the first row
		{16399, 0, 0, "", false},
	} {
		got, found, err := s.Description(ctx, c.obj, c.class, c.sub)
		if err != nil || found != c.found || got != c.want {
			t.Errorf("Description(%d, %d, %d) = %q, %v, %v; want %q, %v", c.obj, c.class, c.sub, got, found, err, c.want, c.found)
		}
	}
	if got, found, err := s.SharedDescription(ctx, 16385, 1260); err != nil || !found || got != "a role" {
		t.Errorf("SharedDescription = %q, %v, %v", got, found, err)
	}
	if got, found, err := s.SharedDescription(ctx, 16385, 1262); err != nil || found || got != "" {
		t.Errorf("SharedDescription of another class = %q, %v, %v", got, found, err)
	}
	if oid, found, err := s.RoleOID(ctx, "postgres"); err != nil || !found || oid != 10 {
		t.Errorf("RoleOID(postgres) = %d, %v, %v", oid, found, err)
	}
	if oid, found, err := s.RoleOID(ctx, "nosuch"); err != nil || found || oid != 0 {
		t.Errorf("RoleOID(nosuch) = %d, %v, %v", oid, found, err)
	}
	if name, found, err := s.RoleName(ctx, 10); err != nil || !found || name != "postgres" {
		t.Errorf("RoleName(10) = %q, %v, %v", name, found, err)
	}
	if name, found, err := s.RoleName(ctx, 99); err != nil || found || name != "" {
		t.Errorf("RoleName(99) = %q, %v, %v", name, found, err)
	}
}

// TestConstraintsByName: the constraints of a name in one schema, of any table, in OID order.
func TestConstraintsByName(t *testing.T) {
	ctx := context.Background()
	db := newDB(t)
	w := db.Writer()
	exec(t, w, `INSERT INTO pg_constraint (oid, conname, connamespace, contype, condeferrable, condeferred, conenforced, convalidated, conrelid, contypid, conindid, conparentid, confrelid, confupdtype, confdeltype, confmatchtype, conislocal, coninhcount, connoinherit, conperiod)
		VALUES (16410, 'c', 2200, 'f', 1, 0, 1, 1, 16400, 0, 0, 0, 16401, 'a', 'a', 's', 1, 0, 1, 0),
		       (16405, 'c', 2200, 'f', 0, 0, 1, 1, 16402, 0, 0, 0, 16401, 'a', 'a', 's', 1, 0, 1, 0),
		       (16420, 'c', 11, 'f', 1, 0, 1, 1, 16403, 0, 0, 0, 16401, 'a', 'a', 's', 1, 0, 1, 0)`)
	s, _ := reader(t, db, NewCache(2<<20))
	got, err := s.ConstraintsByName(ctx, "c", 2200)
	if err != nil {
		t.Fatal(err)
	}
	var oids []uint32
	for _, c := range got {
		oids = append(oids, c.OID)
	}
	if !slices.Equal(oids, []uint32{16405, 16410}) || got[0].Deferrable || !got[1].Deferrable || got[1].RelID != 16400 {
		t.Errorf("ConstraintsByName(c, public) = %v, %+v", oids, got)
	}
	if got, err := s.ConstraintsByName(ctx, "c", 2615); err != nil || len(got) != 0 {
		t.Errorf("ConstraintsByName in another schema = %v, %v", got, err)
	}
	if got, err := s.ConstraintsByName(ctx, "nosuch", 2200); err != nil || len(got) != 0 {
		t.Errorf("ConstraintsByName(nosuch) = %v, %v", got, err)
	}
}

// TestDistinctProcs: of functions with the same argument types only the first stays, the one that an earlier
// schema of the search path gives.
func TestDistinctProcs(t *testing.T) {
	a := &Proc{OID: 1, ArgTypes: []uint32{23}}
	b := &Proc{OID: 2, ArgTypes: []uint32{23}}
	c := &Proc{OID: 3, ArgTypes: []uint32{25}}
	d := &Proc{OID: 4}
	e := &Proc{OID: 5, ArgTypes: []uint32{}}
	got := DistinctProcs([]*Proc{a, b, c, d, e})
	if !slices.Equal(got, []*Proc{a, c, d}) {
		t.Errorf("DistinctProcs kept %v", got)
	}
	if got := DistinctProcs(nil); got != nil {
		t.Errorf("DistinctProcs(nil) = %v", got)
	}
}
