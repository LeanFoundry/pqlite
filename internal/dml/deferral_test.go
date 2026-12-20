package dml

import (
	"context"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// TestDeferral: a foreign key that is not DEFERRABLE is never deferred; of the others a name overrides ALL, which
// overrides the declaration, and SET CONSTRAINTS ALL forgets the names. The nil Deferral changes nothing.
func TestDeferral(t *testing.T) {
	plain := &catalog.Constraint{OID: 1}
	immediate := &catalog.Constraint{OID: 2, Deferrable: true}
	deferred := &catalog.Constraint{OID: 3, Deferrable: true, Deferred: true}
	var nilD *Deferral
	if nilD.Active() || nilD.Deferred(plain) || nilD.Deferred(immediate) || !nilD.Deferred(deferred) || nilD.Clone() != nil {
		t.Error("the nil Deferral is not the declaration")
	}
	d := &Deferral{}
	if d.Active() || d.Deferred(immediate) || !d.Deferred(deferred) {
		t.Error("the empty Deferral is not the declaration")
	}
	d.SetAll(true)
	if !d.Active() || d.Deferred(plain) || !d.Deferred(immediate) || !d.Deferred(deferred) {
		t.Error("ALL DEFERRED")
	}
	d.Set(2, false)
	d.Set(1, true) // not deferrable: no effect on Deferred
	if d.Deferred(plain) || d.Deferred(immediate) || !d.Deferred(deferred) {
		t.Error("a name overrides ALL")
	}
	c := d.Clone()
	d.SetAll(false)
	if d.Deferred(deferred) || len(d.Keys) != 0 {
		t.Error("ALL IMMEDIATE does not forget the names")
	}
	if c.Deferred(immediate) || !c.Deferred(deferred) || len(c.Keys) != 2 || !*c.All {
		t.Error("the clone changed with its original")
	}
	c.Set(3, false)
	if _, ok := d.Keys[3]; ok {
		t.Error("the original changed with its clone")
	}
	only := &Deferral{}
	only.Set(2, true)
	if !only.Active() || !only.Deferred(immediate) || only.Deferred(plain) || !only.Deferred(deferred) {
		t.Error("a name alone")
	}
}

// TestViolation: the probe finds a child row without a parent for the deferrable keys that want selects, in the
// order of the constraint OIDs, with the error of the insert; DeferredViolation selects those that are
// deferred now.
func TestViolation(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE TABLE dml_vp (a integer PRIMARY KEY)`)
	e.run(`CREATE TABLE dml_vc (x integer, y integer, CONSTRAINT dml_vc_x FOREIGN KEY (x) REFERENCES dml_vp DEFERRABLE INITIALLY DEFERRED, CONSTRAINT dml_vc_y FOREIGN KEY (y) REFERENCES dml_vp DEFERRABLE)`)
	e.run(`CREATE TABLE dml_vn (z integer REFERENCES dml_vp)`)
	ctx := context.Background()
	all := func(*catalog.Constraint) bool { return true }
	if pe, err := Violation(ctx, e.ctx(), false, all); pe != nil || err != nil {
		t.Fatalf("empty tables: %v, %v", pe, err)
	}
	e.exec("PRAGMA defer_foreign_keys=ON") // as the replay does: the rows are written, their keys are not tested
	e.insert("dml_vp", "c1", "(1)")
	e.insert("dml_vc", "c1, c2", "(1, 7)", "(8, NULL)")
	e.insert("dml_vn", "c1", "(9)")
	// Of the two broken keys the first by OID is x; the key that is not DEFERRABLE is not probed.
	pe, err := Violation(ctx, e.ctx(), false, all)
	if err != nil {
		t.Fatal(err)
	}
	want(t, pe, pgerr.ForeignKeyViolation, `insert or update on table "dml_vc" violates foreign key constraint "dml_vc_x"`, `Key (x)=(8) is not present in table "dml_vp".`)
	pe, err = Violation(ctx, e.ctx(), false, func(fk *catalog.Constraint) bool { return fk.Name == "dml_vc_y" })
	if err != nil {
		t.Fatal(err)
	}
	want(t, pe, pgerr.ForeignKeyViolation, `insert or update on table "dml_vc" violates foreign key constraint "dml_vc_y"`, `Key (y)=(7) is not present in table "dml_vp".`)
	if pe, err := Violation(ctx, e.ctx(), false, func(*catalog.Constraint) bool { return false }); pe != nil || err != nil {
		t.Errorf("nothing selected: %v, %v", pe, err)
	}
	// With all set the key that is not DEFERRABLE is probed too.
	pe, err = Violation(ctx, e.ctx(), true, func(fk *catalog.Constraint) bool { return !fk.Deferrable })
	if err != nil {
		t.Fatal(err)
	}
	want(t, pe, pgerr.ForeignKeyViolation, `insert or update on table "dml_vn" violates foreign key constraint "dml_vn_z_fkey"`, `Key (z)=(9) is not present in table "dml_vp".`)
	if pe, err := Violation(ctx, e.ctx(), false, func(fk *catalog.Constraint) bool { return !fk.Deferrable }); pe != nil || err != nil {
		t.Errorf("a key that is not DEFERRABLE without all: %v, %v", pe, err)
	}
	// As declared only x is deferred; ALL IMMEDIATE leaves none, and a name makes y deferred.
	pe, err = DeferredViolation(ctx, e.ctx())
	if err != nil {
		t.Fatal(err)
	}
	want(t, pe, pgerr.ForeignKeyViolation, `insert or update on table "dml_vc" violates foreign key constraint "dml_vc_x"`, `Key (x)=(8) is not present in table "dml_vp".`)
	rc := e.ctx()
	rc.Defer = &Deferral{}
	rc.Defer.SetAll(false)
	if pe, err := DeferredViolation(ctx, rc); pe != nil || err != nil {
		t.Errorf("ALL IMMEDIATE: %v, %v", pe, err)
	}
	cs, err := e.x.Tx.Snapshot.ConstraintsByName(ctx, "dml_vc_y", 2200)
	if err != nil || len(cs) != 1 {
		t.Fatalf("constraint dml_vc_y: %v, %v", cs, err)
	}
	rc.Defer.Set(cs[0].OID, true)
	// ImmediateDeferred: dml_vc_y is declared immediate, and it is deferred only now; dml_vc_x is declared deferred.
	probes := Probes.Load()
	for _, c := range []struct {
		name  string
		state func(*Deferral)
		want  bool
	}{
		{"none", func(*Deferral) {}, false},
		{"ALL IMMEDIATE", func(d *Deferral) { d.SetAll(false) }, false},
		{"ALL DEFERRED", func(d *Deferral) { d.SetAll(true) }, true},
		{"dml_vc_y", func(d *Deferral) { d.Set(cs[0].OID, true) }, true},
		{"dml_vc_y back", func(d *Deferral) { d.SetAll(true); d.Set(cs[0].OID, false) }, false},
	} {
		rc := e.ctx()
		rc.Defer = &Deferral{}
		c.state(rc.Defer)
		if got, err := ImmediateDeferred(ctx, rc); err != nil || got != c.want {
			t.Errorf("ImmediateDeferred with %s = %v, %v; want %v", c.name, got, err, c.want)
		}
	}
	if got := Probes.Load() - probes; got != 5 {
		t.Errorf("%d probes counted for 5 calls", got)
	}
	pe, err = DeferredViolation(ctx, rc)
	if err != nil {
		t.Fatal(err)
	}
	want(t, pe, pgerr.ForeignKeyViolation, `insert or update on table "dml_vc" violates foreign key constraint "dml_vc_y"`, `Key (y)=(7) is not present in table "dml_vp".`)
}
