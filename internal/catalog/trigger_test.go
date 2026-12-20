package catalog

import (
	"context"
	"reflect"
	"testing"
)

func TestTriggerRoundTripAndCache(t *testing.T) {
	ctx := context.Background()
	db := newDB(t)
	cache := NewCache(2 << 20)
	tx := begin(t, cache, db.Writer())
	defer tx.Close()

	// Create a dummy class so SetRelHasTriggers and Class.HasTriggers can be tested too.
	const relOID uint32 = 41001
	cl := &Class{
		OID: relOID, Name: "trig_cat_t", Namespace: 2200, Owner: 10, AM: 2,
		Kind: 'r', Persistence: 'p', NAtts: 2, Tablespace: 1663, FileNode: relOID,
	}
	if err := tx.InsertClass(ctx, cl); err != nil {
		t.Fatal(err)
	}
	gotCl, err := tx.Class(ctx, relOID)
	if err != nil || gotCl == nil || gotCl.HasTriggers {
		t.Fatalf("initial Class = %+v, err=%v; want HasTriggers=false", gotCl, err)
	}

	if err := tx.SetRelHasTriggers(ctx, relOID, true); err != nil {
		t.Fatal(err)
	}
	gotCl, err = tx.Class(ctx, relOID)
	if err != nil || gotCl == nil || !gotCl.HasTriggers {
		t.Fatalf("after SetRelHasTriggers(true): %+v, err=%v", gotCl, err)
	}

	// UpdateClass preserves HasTriggers.
	renamed := *gotCl
	renamed.Name = "trig_cat_t2"
	if err := tx.UpdateClass(ctx, &renamed); err != nil {
		t.Fatal(err)
	}
	gotCl, err = tx.Class(ctx, relOID)
	if err != nil || gotCl == nil || !gotCl.HasTriggers || gotCl.Name != "trig_cat_t2" {
		t.Fatalf("after UpdateClass: %+v, err=%v", gotCl, err)
	}

	// Insert two triggers (inserted out of alphabetical order to verify TriggersOf sorting).
	trZ := &Trigger{
		OID:     41010,
		RelID:   relOID,
		Name:    "z_trig",
		Foid:    41099,
		Type:    TriggerTypeRow | TriggerTypeUpdate,
		Enabled: TriggerFiresOrigin,
		NArgs:   2,
		Attr:    []int16{2, 1},
		Args:    []byte("x\x00y\x00"),
	}
	trA := &Trigger{
		OID:     41011,
		RelID:   relOID,
		Name:    "a_trig",
		Foid:    41099,
		Type:    TriggerTypeBefore | TriggerTypeInsert,
		Enabled: TriggerFiresOrigin,
		NArgs:   0,
		Attr:    nil,
		Args:    nil,
	}
	if err := tx.InsertTrigger(ctx, trZ); err != nil {
		t.Fatal(err)
	}
	if err := tx.InsertTrigger(ctx, trA); err != nil {
		t.Fatal(err)
	}

	// Round-trip TriggerByOID and TriggerByName.
	gotZ, err := tx.TriggerByOID(ctx, trZ.OID)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(gotZ, trZ) {
		t.Fatalf("TriggerByOID(z) = %+v, want %+v", gotZ, trZ)
	}
	gotA, err := tx.TriggerByName(ctx, relOID, "a_trig")
	if err != nil {
		t.Fatal(err)
	}
	if gotA == nil || gotA.OID != trA.OID || len(gotA.Attr) != 0 || len(gotA.Args) != 0 {
		t.Fatalf("TriggerByName(a) = %+v", gotA)
	}

	// TriggersOf returns ordered by tgname and clone-safe slice.
	list, err := tx.TriggersOf(ctx, relOID)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 || list[0].Name != "a_trig" || list[1].Name != "z_trig" {
		t.Fatalf("TriggersOf = %+v", list)
	}
	// Mutating returned slice must not affect cached copy.
	list[0] = nil
	list2, err := tx.TriggersOf(ctx, relOID)
	if err != nil || len(list2) != 2 || list2[0] == nil || list2[0].Name != "a_trig" {
		t.Fatalf("TriggersOf after caller slice mutation = %+v, err=%v", list2, err)
	}

	// Clone does not alias Attr or Args.
	cloned := gotZ.Clone()
	cloned.Attr[0] = 99
	cloned.Args[0] = '!'
	if gotZ.Attr[0] != 2 || gotZ.Args[0] != 'x' {
		t.Fatalf("Clone aliased slices: %+v", gotZ)
	}

	// SetTriggerEnabled updates tgenabled and invalidates cache.
	if err := tx.SetTriggerEnabled(ctx, trZ.OID, TriggerDisabled); err != nil {
		t.Fatal(err)
	}
	gotZ, err = tx.TriggerByOID(ctx, trZ.OID)
	if err != nil || gotZ.Enabled != TriggerDisabled {
		t.Fatalf("after SetTriggerEnabled: %+v, err=%v", gotZ, err)
	}

	// UpdateTrigger replaces fields.
	upd := gotZ.Clone()
	upd.Foid = 41100
	upd.Type = TriggerTypeRow | TriggerTypeInsert
	upd.Enabled = TriggerFiresAlways
	upd.NArgs = 1
	upd.Attr = nil
	upd.Args = []byte("only\x00")
	if err := tx.UpdateTrigger(ctx, upd); err != nil {
		t.Fatal(err)
	}
	gotZ, err = tx.TriggerByOID(ctx, trZ.OID)
	if err != nil || gotZ.Foid != 41100 || gotZ.Enabled != TriggerFiresAlways || gotZ.NArgs != 1 || string(gotZ.Args) != "only\x00" || len(gotZ.Attr) != 0 {
		t.Fatalf("after UpdateTrigger: %+v, err=%v", gotZ, err)
	}

	// DeleteTrigger removes row.
	if err := tx.DeleteTrigger(ctx, trZ.OID); err != nil {
		t.Fatal(err)
	}
	gotZ, err = tx.TriggerByOID(ctx, trZ.OID)
	if err != nil || gotZ != nil {
		t.Fatalf("after DeleteTrigger: %+v, err=%v", gotZ, err)
	}
	list, err = tx.TriggersOf(ctx, relOID)
	if err != nil || len(list) != 1 || list[0].OID != trA.OID {
		t.Fatalf("TriggersOf after delete = %+v, err=%v", list, err)
	}

	if err := tx.SetRelHasTriggers(ctx, relOID, false); err != nil {
		t.Fatal(err)
	}
	gotCl, err = tx.Class(ctx, relOID)
	if err != nil || gotCl.HasTriggers {
		t.Fatalf("after SetRelHasTriggers(false): %+v, err=%v", gotCl, err)
	}
}
