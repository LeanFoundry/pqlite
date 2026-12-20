package ddl

import (
	"context"
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgfunc"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
	"github.com/LeanFoundry/pqlite/third_party/omni/parser"
)

func init() {
	pgfunc.RegisterC("ddltrig", "trig_noop", func(*pgfunc.Ctx, []pgtypes.Datum) (pgtypes.Datum, error) {
		return nil, nil
	})
}

func TestTriggerDescribeAndDependencies(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	e.run(`CREATE FUNCTION trig_f() RETURNS trigger AS 'ddltrig', 'trig_noop' LANGUAGE C`)
	e.run(`CREATE TABLE trig_d (id int, a int, b text)`)
	e.run(`CREATE TRIGGER t_u AFTER UPDATE OF a, b ON trig_d FOR EACH ROW EXECUTE FUNCTION trig_f('x', 'y')`)
	e.run(`CREATE TRIGGER t_i BEFORE INSERT ON trig_d FOR EACH STATEMENT EXECUTE FUNCTION trig_f()`)

	tbl := e.class("trig_d")
	if !tbl.HasTriggers {
		t.Fatalf("expected relhastriggers=true")
	}
	trigs, err := e.x.Tx.TriggersOf(ctx, tbl.OID)
	if err != nil || len(trigs) != 2 {
		t.Fatalf("TriggersOf = %v, err=%v", trigs, err)
	}

	// Describe formats trigger as "trigger <name> on table <table>".
	for _, tr := range trigs {
		got, err := Describe(ctx, e.x.Tx.Snapshot, e.x.Path, catalog.ObjectAddress{ClassID: triggerRelationID, ObjectID: tr.OID})
		if err != nil {
			t.Fatal(err)
		}
		want := "trigger " + tr.Name + " on table trig_d"
		if got != want {
			t.Errorf("Describe(%s) = %q, want %q", tr.Name, got, want)
		}
	}

	// Simulate DROP FUNCTION dependency check (without modifying Part 1's DROP FUNCTION):
	// findDependents on the function OID finds both triggers as DepNormal dependents.
	fnAddr := catalog.ObjectAddress{ClassID: procedureRelationID, ObjectID: trigs[0].Foid}
	ts, err := findDependents(ctx, e.x, []catalog.ObjectAddress{fnAddr})
	if err != nil {
		t.Fatal(err)
	}
	// Expect 2 triggers + the function itself.
	if len(ts) != 3 {
		t.Fatalf("findDependents(fn) = %+v, want 3 targets", ts)
	}
	// Both trigger targets must be deleted before the function as DepNormal dependents.
	if ts[0].obj.ClassID != triggerRelationID || ts[1].obj.ClassID != triggerRelationID || ts[2].obj != fnAddr {
		t.Fatalf("unexpected target order: %+v", ts)
	}
	if ts[0].flags&depNormal == 0 || ts[1].flags&depNormal == 0 {
		t.Fatalf("expected depNormal on trigger dependents, got %+v", ts)
	}

	// Column dependency RESTRICT check reports trigger description.
	colAddr := catalog.ObjectAddress{ClassID: relationRelationID, ObjectID: tbl.OID, SubID: 2}
	colTS, err := findDependents(ctx, e.x, []catalog.ObjectAddress{colAddr})
	if err != nil {
		t.Fatal(err)
	}
	if err := reportDependents(ctx, e.x, colTS, nodes.DROP_RESTRICT, &colAddr); err == nil {
		t.Fatalf("expected 2BP01 RESTRICT error for column with UPDATE OF trigger")
	} else if !strings.Contains(err.Error(), "cannot drop column a of table trig_d because other objects depend on it") {
		t.Fatalf("unexpected error: %v", err)
	}

	// Delete both triggers through deleteOne (as DROP FUNCTION CASCADE would do): relhastriggers stays true, as in
	// PostgreSQL, which leaves it for VACUUM to clear.
	for _, tgt := range ts {
		if tgt.obj.ClassID == triggerRelationID {
			if err := deleteOne(ctx, e.x, tgt.obj, ts); err != nil {
				t.Fatal(err)
			}
		}
	}
	tblAfter, err := e.x.Tx.Class(ctx, tbl.OID)
	if err != nil {
		t.Fatal(err)
	}
	if !tblAfter.HasTriggers {
		t.Errorf("expected relhastriggers=true after all triggers deleted via dependency cascade")
	}
}

func TestTriggerDeparse(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	e.run(`CREATE SCHEMA s_trig`)
	e.run(`CREATE FUNCTION s_trig.f_trig() RETURNS trigger AS 'ddltrig', 'trig_noop' LANGUAGE C`)
	e.run(`CREATE TABLE "My Tab" ("Col A" int, "select" text)`)
	e.run(`CREATE TRIGGER "My Trig" BEFORE UPDATE OF "Col A", "select" OR DELETE OR INSERT ON "My Tab" FOR EACH ROW EXECUTE FUNCTION s_trig.f_trig('a''b', 'c\d')`)

	tbl := e.class("My Tab")
	tr, err := e.x.Tx.TriggerByName(ctx, tbl.OID, "My Trig")
	if err != nil || tr == nil {
		t.Fatalf("TriggerByName: %v, %v", tr, err)
	}

	plain, found, err := e.deparser().TriggerDef(ctx, tr.OID, PrettyFlags(false))
	if err != nil || !found {
		t.Fatalf("TriggerDef plain: %v, %v", found, err)
	}
	wantPlain := `CREATE TRIGGER "My Trig" BEFORE INSERT OR DELETE OR UPDATE OF "Col A", "select" ON public."My Tab" FOR EACH ROW EXECUTE FUNCTION s_trig.f_trig('a''b', 'c\d')`
	if plain != wantPlain {
		t.Errorf("plain =\n  %s\nwant\n  %s", plain, wantPlain)
	}

	pretty, found, err := e.deparser().TriggerDef(ctx, tr.OID, PrettyFlags(true))
	if err != nil || !found {
		t.Fatalf("TriggerDef pretty: %v, %v", found, err)
	}
	wantPretty := `CREATE TRIGGER "My Trig" BEFORE INSERT OR DELETE OR UPDATE OF "Col A", "select" ON "My Tab" FOR EACH ROW EXECUTE FUNCTION s_trig.f_trig('a''b', 'c\d')`
	if pretty != wantPretty {
		t.Errorf("pretty =\n  %s\nwant\n  %s", pretty, wantPretty)
	}

	// Missing OID returns found=false, no error.
	if _, found, err := e.deparser().TriggerDef(ctx, 999999, PrettyFlags(false)); err != nil || found {
		t.Errorf("missing OID: found=%v err=%v; want false, nil", found, err)
	}
}

func TestTriggerEnableDisableUserVsAll(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	e.run(`CREATE FUNCTION trig_f() RETURNS trigger AS 'ddltrig', 'trig_noop' LANGUAGE C`)
	e.run(`CREATE TABLE trig_ua (id int)`)
	e.run(`CREATE TRIGGER t_user BEFORE INSERT ON trig_ua FOR EACH ROW EXECUTE FUNCTION trig_f()`)

	tbl := e.class("trig_ua")
	userTr, err := e.x.Tx.TriggerByName(ctx, tbl.OID, "t_user")
	if err != nil || userTr == nil {
		t.Fatalf("TriggerByName: %v, %v", userTr, err)
	}

	// Insert an internal trigger row directly to verify USER skips it while ALL updates it.
	intOID, err := e.x.Tx.NewOID(ctx)
	if err != nil {
		t.Fatal(err)
	}
	intTr := &catalog.Trigger{
		OID: intOID, RelID: tbl.OID, Name: "t_internal", Foid: userTr.Foid,
		Type: catalog.TriggerTypeRow | catalog.TriggerTypeInsert, Enabled: catalog.TriggerFiresOrigin, IsInternal: true,
	}
	if err := e.x.Tx.InsertTrigger(ctx, intTr); err != nil {
		t.Fatal(err)
	}

	e.run(`ALTER TABLE trig_ua DISABLE TRIGGER USER`)
	if got, _ := e.x.Tx.TriggerByOID(ctx, userTr.OID); got.Enabled != catalog.TriggerDisabled {
		t.Errorf("USER disable did not disable user trigger: %c", got.Enabled)
	}
	if got, _ := e.x.Tx.TriggerByOID(ctx, intOID); got.Enabled != catalog.TriggerFiresOrigin {
		t.Errorf("USER disable touched internal trigger: %c", got.Enabled)
	}

	e.run(`ALTER TABLE trig_ua DISABLE TRIGGER ALL`)
	if got, _ := e.x.Tx.TriggerByOID(ctx, intOID); got.Enabled != catalog.TriggerDisabled {
		t.Errorf("ALL disable did not disable internal trigger: %c", got.Enabled)
	}

	e.run(`ALTER TABLE trig_ua ENABLE TRIGGER USER`)
	if got, _ := e.x.Tx.TriggerByOID(ctx, userTr.OID); got.Enabled != catalog.TriggerFiresOrigin {
		t.Errorf("USER enable did not enable user trigger: %c", got.Enabled)
	}
	if got, _ := e.x.Tx.TriggerByOID(ctx, intOID); got.Enabled != catalog.TriggerDisabled {
		t.Errorf("USER enable touched internal trigger: %c", got.Enabled)
	}

	e.run(`ALTER TABLE trig_ua ENABLE TRIGGER ALL`)
	if got, _ := e.x.Tx.TriggerByOID(ctx, intOID); got.Enabled != catalog.TriggerFiresOrigin {
		t.Errorf("ALL enable did not enable internal trigger: %c", got.Enabled)
	}
}

func TestTriggerEdgeCases(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)

	// F1: direct call to a plpgsql-language trigger function has no Position and carries PL/pgSQL CONTEXT.
	plOID, err := e.x.Tx.NewOID(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.x.Tx.InsertProc(ctx, &catalog.Proc{
		OID: plOID, Name: "pl_trig", Namespace: 2200, Owner: 10, Lang: 13500, Kind: 'f',
		Volatile: 'v', Parallel: 'u', RetType: pgoid.TRIGGEROID, Src: "BEGIN RETURN NEW; END;",
	}); err != nil {
		t.Fatal(err)
	}
	stmts, err := parser.Parse(`SELECT pl_trig()`)
	if err != nil {
		t.Fatal(err)
	}
	_, err = e.x.Analyzer().Statement(ctx, `SELECT pl_trig()`, stmts.Items[0].(*nodes.RawStmt).Stmt)
	pe, ok := err.(*pgerr.Error)
	if !ok {
		t.Fatalf("expected *pgerr.Error, got %v", err)
	}
	if pe.Code != pgerr.FeatureNotSupported || pe.Message != "trigger functions can only be called as triggers" || pe.Position != 0 || pe.Where != `compilation of PL/pgSQL function "pl_trig" near line 1` {
		t.Errorf("got %+v", pe)
	}

	// F5: lookupTriggerFunc skips procedures (prokind = 'p').
	procOID, err := e.x.Tx.NewOID(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.x.Tx.InsertProc(ctx, &catalog.Proc{
		OID: procOID, Name: "only_proc", Namespace: 2200, Owner: 10, Lang: pgoid.SQLlanguageId, Kind: 'p',
		Volatile: 'v', Parallel: 'u', RetType: pgoid.VOIDOID, Src: "SELECT 1",
	}); err != nil {
		t.Fatal(err)
	}
	e.run(`CREATE TABLE trig_proc_t (id int)`)
	e.fails(`CREATE TRIGGER t_proc BEFORE INSERT ON trig_proc_t FOR EACH ROW EXECUTE FUNCTION only_proc()`, "42883", "function only_proc() does not exist")
}

// TestTriggerRelationKind: CREATE TRIGGER and DROP TRIGGER open the relation as table_openrv does, which refuses an
// index or a composite type with "cannot open relation" (table.c:143); a sequence cannot have triggers.
func TestTriggerRelationKind(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE FUNCTION trig_f() RETURNS trigger AS 'ddltrig', 'trig_noop' LANGUAGE C`)
	e.run(`CREATE TABLE trig_k (a int, b int)`)
	e.run(`CREATE INDEX trig_k_ix ON trig_k (b)`)
	e.run(`CREATE SEQUENCE trig_k_sq`)
	e.run(`CREATE TYPE trig_k_ct AS (x int)`)
	for _, c := range []struct{ rel, code, msg, detail string }{
		{"trig_k_ix", "42809", `cannot open relation "trig_k_ix"`, "This operation is not supported for indexes."},
		{"trig_k_ct", "42809", `cannot open relation "trig_k_ct"`, "This operation is not supported for composite types."},
	} {
		for _, sql := range []string{
			`CREATE TRIGGER x BEFORE INSERT ON ` + c.rel + ` FOR EACH ROW EXECUTE FUNCTION trig_f()`,
			`DROP TRIGGER x ON ` + c.rel,
			`DROP TRIGGER IF EXISTS x ON ` + c.rel,
		} {
			if pe := e.fails(sql, c.code, c.msg); pe.Detail != c.detail {
				t.Errorf("%s: DETAIL %q, want %q", sql, pe.Detail, c.detail)
			}
		}
	}
	pe := e.fails(`CREATE TRIGGER x BEFORE INSERT ON trig_k_sq FOR EACH ROW EXECUTE FUNCTION trig_f()`, "42809", `relation "trig_k_sq" cannot have triggers`)
	if pe.Detail != "This operation is not supported for sequences." {
		t.Errorf("DETAIL %q", pe.Detail)
	}
}
