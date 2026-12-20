package ddl

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/catalog"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// The tests of the deletion engine call it below DROP, for the cases that a DROP statement cannot
// reach yet: other classes of object, internal dependencies and constraints of a table that stays.

func rel(oid uint32) catalog.ObjectAddress {
	return catalog.ObjectAddress{ClassID: relationRelationID, ObjectID: oid}
}
func typ(oid uint32) catalog.ObjectAddress {
	return catalog.ObjectAddress{ClassID: typeRelationID, ObjectID: oid}
}
func con(oid uint32) catalog.ObjectAddress {
	return catalog.ObjectAddress{ClassID: constraintRelationID, ObjectID: oid}
}
func def(oid uint32) catalog.ObjectAddress {
	return catalog.ObjectAddress{ClassID: attrDefRelationID, ObjectID: oid}
}
func nsp(oid uint32) catalog.ObjectAddress {
	return catalog.ObjectAddress{ClassID: namespaceRelationID, ObjectID: oid}
}

// addrs is the objects of a findDependents result, in order.
func addrs(ts []target) []catalog.ObjectAddress {
	out := make([]catalog.ObjectAddress, len(ts))
	for i, t := range ts {
		out[i] = t.obj
	}
	return out
}

// TestDropOrder: the dependents of an object are visited in the order of object_address_comparator
// (OID, highest first), each one after everything that depends on it; the list is the order of
// deletion, and the report reads it from the back, so it shows the objects in the order of their
// creation.
func TestDropOrder(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	e.run(`CREATE TABLE ddl_o1 (a integer NOT NULL DEFAULT 1 CHECK (a > 0))`)
	r := e.class("ddl_o1")
	cons := e.constraints(r.OID)
	defs, err := e.x.Tx.AttrDefs(ctx, r.OID)
	if err != nil || len(defs) != 1 {
		t.Fatalf("defaults: %v, %v", defs, err)
	}
	// Created in this order: relation, array type, row type, default, CHECK, NOT NULL. The highest OID
	// is visited first; the array type is internal to the row type and goes first of the two.
	ts, err := findDependents(ctx, e.x, []catalog.ObjectAddress{rel(r.OID)})
	if err != nil {
		t.Fatal(err)
	}
	want := []catalog.ObjectAddress{con(cons["ddl_o1_a_not_null"].OID), con(cons["ddl_o1_a_check"].OID), def(defs[0].OID), typ(r.OID + 1), typ(r.Type), rel(r.OID)}
	if fmt.Sprint(addrs(ts)) != fmt.Sprint(want) {
		t.Errorf("targets\n got  %v\n want %v", addrs(ts), want)
	}
	if f := ts[len(ts)-1].flags; f&depOriginal == 0 {
		t.Errorf("the table has flags %#x, want DEPFLAG_ORIGINAL", f)
	}
	for _, i := range []int{3, 4} {
		if f := ts[i].flags; f&depInternal == 0 || f&depOriginal != 0 {
			t.Errorf("%v has flags %#x, want DEPFLAG_INTERNAL only", ts[i].obj, f)
		}
	}
	if f := ts[0].flags; f&depAuto == 0 {
		t.Errorf("the NOT NULL constraint has flags %#x, want DEPFLAG_AUTO", f)
	}

	// Tables of one schema, created in the order 3, 1, 2: the later one is visited first, so the list
	// has them in the order 2, 1, 3 and the schema last, and the report in the order of creation.
	e.run(`CREATE SCHEMA ddl_o CREATE TABLE t3 (a integer) CREATE TABLE t1 (a integer) CREATE TABLE t2 (a integer)`)
	ns := e.namespace("ddl_o").OID
	ts, err = findDependents(ctx, e.x, []catalog.ObjectAddress{nsp(ns)})
	if err != nil {
		t.Fatal(err)
	}
	var tables []string
	for _, a := range addrs(ts) {
		if a.ClassID == relationRelationID {
			c, _ := e.x.Tx.Class(ctx, a.ObjectID)
			tables = append(tables, c.Name)
		}
	}
	if got := strings.Join(tables, ","); got != "t2,t1,t3" || ts[len(ts)-1].obj != nsp(ns) {
		t.Errorf("tables in the list: %s, last %v; want t2,t1,t3 and the schema", got, ts[len(ts)-1].obj)
	}
	e.wantDrop(`DROP SCHEMA ddl_o`, "2BP01", `cannot drop schema ddl_o because other objects depend on it`,
		"table ddl_o.t3 depends on schema ddl_o\ntable ddl_o.t1 depends on schema ddl_o\ntable ddl_o.t2 depends on schema ddl_o", cascadeHint)
	e.run(`DROP SCHEMA ddl_o CASCADE`)

	// Two targets: the list of the first comes first.
	e.run(`CREATE TABLE ddl_o2 (a integer)`)
	e.run(`CREATE TABLE ddl_o3 (a integer)`)
	o2, o3 := e.class("ddl_o2"), e.class("ddl_o3")
	ts, err = findDependents(ctx, e.x, []catalog.ObjectAddress{rel(o3.OID), rel(o2.OID)})
	if err != nil {
		t.Fatal(err)
	}
	if want := []catalog.ObjectAddress{typ(o3.OID + 1), typ(o3.Type), rel(o3.OID), typ(o2.OID + 1), typ(o2.Type), rel(o2.OID)}; fmt.Sprint(addrs(ts)) != fmt.Sprint(want) {
		t.Errorf("two targets\n got  %v\n want %v", addrs(ts), want)
	}
}

// TestDropInternal: an object that is part of another is not dropped alone, unless its owner is dropped
// in the same statement (findDependentObjects, dependency.c:567).
func TestDropInternal(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	e.run(`CREATE TABLE ddl_i (a integer)`)
	r := e.class("ddl_i")
	for _, c := range []struct {
		obj           catalog.ObjectAddress
		msg, hintLine string
	}{
		{typ(r.Type), "cannot drop type ddl_i because table ddl_i requires it", "You can drop table ddl_i instead."},
		{typ(r.OID + 1), "cannot drop type ddl_i[] because type ddl_i requires it", "You can drop type ddl_i instead."},
	} {
		err := performMultipleDeletions(ctx, e.x, []catalog.ObjectAddress{c.obj}, nodes.DROP_CASCADE)
		pe := wantErr(t, err, "2BP01", c.msg)
		if pe.Hint != c.hintLine {
			t.Errorf("%s: hint %q, want %q", c.msg, pe.Hint, c.hintLine)
		}
	}
	e.checkPhys()

	// With the owner in the same call, the row type is dropped with it and no error is raised.
	if err := performMultipleDeletions(ctx, e.x, []catalog.ObjectAddress{typ(r.Type), rel(r.OID)}, nodes.DROP_RESTRICT); err != nil {
		t.Fatal(err)
	}
	e.wantCleanedUp("owner and part", ids{r.OID, r.Type, r.OID + 1})
}

// TestDropPinnedObject: an object with a pinned OID is refused whatever its class.
func TestDropPinnedObject(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	for _, c := range []struct {
		obj catalog.ObjectAddress
		msg string
	}{
		{typ(23), "cannot drop type integer because it is required by the database system"},
		{rel(1259), "cannot drop table pg_class because it is required by the database system"},
		{nsp(11), "cannot drop schema pg_catalog because it is required by the database system"},
	} {
		for _, b := range []nodes.DropBehavior{nodes.DROP_RESTRICT, nodes.DROP_CASCADE} {
			wantErr(t, performMultipleDeletions(ctx, e.x, []catalog.ObjectAddress{c.obj}, b), "2BP01", c.msg)
		}
	}
	// A pinned object among several makes the whole call fail before anything is deleted.
	e.run(`CREATE TABLE ddl_p (a integer)`)
	wantErr(t, performMultipleDeletions(ctx, e.x, []catalog.ObjectAddress{rel(e.class("ddl_p").OID), typ(23)}, nodes.DROP_CASCADE),
		"2BP01", "cannot drop type integer because it is required by the database system")
	if !e.exists("pg_class", "relname", "ddl_p") {
		t.Error("a table was deleted by a call that failed")
	}
}

// TestDropConstraintOfSurvivingTable: a CHECK constraint that is deleted while its table stays takes
// the check out of the SQLite table and counts down relchecks; a default clears atthasdef.
func TestDropConstraintOfSurvivingTable(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	e.run(`CREATE TABLE ddl_c (a integer DEFAULT 1 CHECK (a > 0), b integer CHECK (b > 0))`)
	r := e.class("ddl_c")
	cons := e.constraints(r.OID)
	ca := cons["ddl_c_a_check"]
	if r.Checks != 2 || ca == nil {
		t.Fatalf("setup: relchecks %d, constraints %v", r.Checks, cons)
	}
	if err := performMultipleDeletions(ctx, e.x, []catalog.ObjectAddress{con(ca.OID)}, nodes.DROP_RESTRICT); err != nil {
		t.Fatal(err)
	}
	e.checkPhys()
	if got := e.class("ddl_c").Checks; got != 1 {
		t.Errorf("relchecks %d, want 1", got)
	}
	sql := e.scalar(`SELECT sql FROM sqlite_schema WHERE name = ?`, fmt.Sprintf("t%d", r.OID))
	if strings.Contains(sql, fmt.Sprintf("k%d", ca.OID)) || !strings.Contains(sql, fmt.Sprintf("k%d", cons["ddl_c_b_check"].OID)) {
		t.Errorf("SQLite table after the constraint went: %s", sql)
	}
	if e.exists("pg_constraint", "conname", "ddl_c_a_check") || e.scalar(`SELECT count(*) FROM pg_depend WHERE classid = 2606 AND objid = ?`, int64(ca.OID)) != "0" {
		t.Error("the constraint or its dependencies remain")
	}

	defs, err := e.x.Tx.AttrDefs(ctx, r.OID)
	if err != nil || len(defs) != 1 {
		t.Fatalf("defaults %v, %v", defs, err)
	}
	if err := performMultipleDeletions(ctx, e.x, []catalog.ObjectAddress{def(defs[0].OID)}, nodes.DROP_RESTRICT); err != nil {
		t.Fatal(err)
	}
	e.checkPhys()
	if e.scalar(`SELECT count(*) FROM pg_attrdef WHERE adrelid = ?`, int64(r.OID)) != "0" ||
		e.scalar(`SELECT atthasdef FROM pg_attribute WHERE attrelid = ? AND attnum = 1`, int64(r.OID)) != "0" {
		t.Error("the default or atthasdef remains")
	}
	// The table and its remaining constraint are intact, and the table still drops.
	e.run(`DROP TABLE ddl_c`)
}

// TestDropUnsupportedClass: a class that the engine does not delete yet is an error, not a skipped
// object.
func TestDropUnsupportedClass(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	for i, kind := range []byte{'m', 'f'} {
		name := fmt.Sprintf("ddl_u%d", i)
		oid := 90000 + uint32(i)
		if err := e.x.Tx.InsertClass(ctx, &catalog.Class{OID: oid, Name: name, Namespace: 2200, Owner: 10, Kind: kind, Persistence: 'p'}); err != nil {
			t.Fatal(err)
		}
		err := performMultipleDeletions(ctx, e.x, []catalog.ObjectAddress{rel(oid)}, nodes.DROP_RESTRICT)
		wantErr(t, err, "XX000", fmt.Sprintf("cannot delete a relation of kind %c yet", kind))
	}
	e.run(`CREATE TABLE ddl_u (a integer)`)
	wantErr(t, performMultipleDeletions(ctx, e.x, []catalog.ObjectAddress{{ClassID: relationRelationID, ObjectID: e.class("ddl_u").OID, SubID: 1}}, nodes.DROP_RESTRICT),
		"0A000", "tables without columns are not supported in pqlite yet")
	wantErr(t, performMultipleDeletions(ctx, e.x, []catalog.ObjectAddress{{ClassID: operatorRelationID, ObjectID: 90100}}, nodes.DROP_RESTRICT),
		"XX000", "unsupported object class: 2617")
}

// TestDropColumnOfPartitionedTable: a cascade that deletes a NOT NULL column of a partitioned table
// writes the SQLite table of the tree again, which no longer has the NOT NULL, so a row without the
// column is accepted as in PostgreSQL.
func TestDropColumnOfPartitionedTable(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE TYPE ddl_dp_e AS ENUM ('a')`)
	e.run(`CREATE TABLE ddl_dp (a int, b ddl_dp_e NOT NULL, c text) PARTITION BY LIST (a)`)
	e.run(`CREATE TABLE ddl_dp1 PARTITION OF ddl_dp FOR VALUES IN (1)`)
	e.run(`DROP TYPE ddl_dp_e CASCADE`)
	e.checkPhys()
	if _, err := e.x.Conn.Exec(context.Background(), "INSERT INTO "+e.phys("ddl_dp")+" (c1, c3) VALUES (1, 'x')"); err != nil {
		t.Errorf("INSERT after the column went: %v", err)
	}
}
