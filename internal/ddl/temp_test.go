package ddl

import (
	"context"
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/catalog"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// withTemp gives the env the InitTemp of a session: the first statement that needs the temp schema creates
// pg_temp_0, and setPath finds it from then on.
func (e *env) withTemp() {
	e.x.InitTemp = func(ctx context.Context) (uint32, error) {
		return CreateTempNamespace(ctx, e.x, catalog.TempSchemaName(0))
	}
}

// persistence is the relpersistence of the relation name in nsp.
func (e *env) persistence(nsp uint32, name string) string {
	e.t.Helper()
	return string(e.classIn(nsp, name).Persistence)
}

// tempOID is the OID of pg_temp_0, which must exist.
func (e *env) tempOID() uint32 {
	e.t.Helper()
	n := e.namespace(catalog.TempSchemaName(0))
	if n == nil {
		e.t.Fatal("pg_temp_0 does not exist")
	}
	return n.OID
}

func TestCreateTempTable(t *testing.T) {
	e := newEnv(t)
	e.withTemp()

	// Without a session there is no temp schema to create.
	e.x.InitTemp = nil
	e.fails(`CREATE TEMP TABLE ddl_tt0 (a int)`, "0A000", "temporary tables are not supported in pqlite yet")
	e.withTemp()
	if e.namespace("pg_temp_0") != nil {
		t.Fatal("a refused statement left pg_temp_0")
	}

	// The first temp relation creates the schema; serial, the key and the index are temporary with it.
	e.run(`CREATE TEMP TABLE ddl_tt (id serial PRIMARY KEY, a text UNIQUE)`)
	tmp := e.tempOID()
	if e.x.Path.Temp != tmp {
		t.Errorf("path temp %d, want %d", e.x.Path.Temp, tmp)
	}
	if e.x.Path.Creation == tmp {
		t.Error("creation schema is the temp schema, but search_path does not name it first")
	}
	for _, name := range []string{"ddl_tt", "ddl_tt_id_seq", "ddl_tt_pkey", "ddl_tt_a_key"} {
		if got := e.persistence(tmp, name); got != "t" {
			t.Errorf("%s: relpersistence %s, want t", name, got)
		}
	}
	if n := e.scalar(`SELECT count(*) FROM pg_class WHERE relname LIKE 'ddl_tt%' AND relnamespace <> ?`, int64(tmp)); n != "0" {
		t.Errorf("%s ddl_tt relations outside the temp schema", n)
	}

	// The schema is made once, and the next statements see it from the path.
	e.settle()
	e.run(`CREATE TEMP TABLE ddl_tt2 (a int)`)
	e.run(`CREATE TEMP SEQUENCE ddl_tq START 10`)
	e.run(`CREATE INDEX ddl_tt2_a ON ddl_tt2 (a)`)
	e.run(`CREATE TABLE pg_temp.ddl_tt3 (a int)`)
	e.run(`CREATE TABLE pg_temp_0.ddl_tt4 (a int)`)
	for _, name := range []string{"ddl_tt2", "ddl_tq", "ddl_tt2_a", "ddl_tt3", "ddl_tt4"} {
		if got := e.persistence(tmp, name); got != "t" {
			t.Errorf("%s: relpersistence %s, want t", name, got)
		}
	}
	if n := e.scalar(`SELECT count(*) FROM pg_namespace WHERE nspname LIKE 'pg_temp_%'`); n != "1" {
		t.Errorf("%s temp schemas, want 1", n)
	}

	// A permanent table stays in public, and a temp table of the same name masks it.
	e.run(`CREATE TABLE ddl_tm (a int)`)
	if got := e.persistence(2200, "ddl_tm"); got != "p" {
		t.Errorf("ddl_tm: relpersistence %s, want p", got)
	}
	e.run(`CREATE TEMP TABLE ddl_tm (b int)`)
	e.run(`DROP TABLE ddl_tm`)
	if c, _ := e.x.Tx.ClassByName(context.Background(), "ddl_tm", tmp); c != nil {
		t.Error("DROP TABLE ddl_tm left the temp table, which the path finds first")
	}
	e.classIn(2200, "ddl_tm")

	// Altering and dropping work as for any table.
	e.run(`ALTER TABLE ddl_tt2 ADD COLUMN b text DEFAULT 'x'`)
	e.run(`ALTER TABLE ddl_tt2 RENAME TO ddl_tt2r`)
	e.run(`DROP TABLE ddl_tt, ddl_tt2r, ddl_tt3`)
	e.run(`DROP SEQUENCE ddl_tq`)
}

func TestTempPersistenceErrors(t *testing.T) {
	e := newEnv(t)
	e.withTemp()
	e.run(`CREATE TEMP TABLE ddl_tp (a int)`)
	insertNamespace(t, e, "pg_temp_1")
	e.setPath()

	e.fails(`CREATE UNLOGGED TABLE pg_temp.ddl_tp1 (a int)`, "42P16", "only temporary relations may be created in temporary schemas")
	e.fails(`CREATE TEMP TABLE public.ddl_tp1 (a int)`, "42P16", "cannot create temporary relation in non-temporary schema")
	e.fails(`CREATE TEMP SEQUENCE public.ddl_tp1`, "42P16", "cannot create temporary relation in non-temporary schema")
	e.fails(`CREATE TABLE pg_temp_1.ddl_tp1 (a int)`, "42P16", "cannot create relations in temporary schemas of other sessions")
	e.fails(`CREATE TEMP TABLE pg_temp_1.ddl_tp1 (a int)`, "42P16", "cannot create relations in temporary schemas of other sessions")

	// ON COMMIT: PRESERVE ROWS needs no action; DELETE ROWS and DROP register theirs with the session, and
	// fail where there is none.
	e.run(`CREATE TEMP TABLE ddl_tp2 (a int) ON COMMIT PRESERVE ROWS`)
	e.fails(`CREATE TEMP TABLE ddl_tp3 (a int) ON COMMIT DELETE ROWS`, "0A000", "ON COMMIT is not supported in pqlite yet")
	e.fails(`CREATE TEMP TABLE ddl_tp3 (a int) ON COMMIT DROP`, "0A000", "ON COMMIT is not supported in pqlite yet")
	got := map[uint32]nodes.OnCommitAction{}
	e.x.OnCommit = func(relid uint32, action nodes.OnCommitAction) { got[relid] = action }
	e.run(`CREATE TEMP TABLE ddl_tp3 (a int) ON COMMIT DELETE ROWS`)
	e.run(`CREATE TEMP TABLE ddl_tp4 (a int) ON COMMIT DROP`)
	e.run(`CREATE TEMP TABLE ddl_tp5 (a int)`)
	e.run(`CREATE TEMP TABLE ddl_tp6 (a int) ON COMMIT PRESERVE ROWS`)
	tmp := e.tempOID()
	if len(got) != 2 || got[e.classIn(tmp, "ddl_tp3").OID] != nodes.ONCOMMIT_DELETE_ROWS || got[e.classIn(tmp, "ddl_tp4").OID] != nodes.ONCOMMIT_DROP {
		t.Errorf("registered %v, want DELETE ROWS for ddl_tp3 and DROP for ddl_tp4 only, none for NOOP or PRESERVE ROWS", got)
	}
	e.fails(`CREATE TABLE ddl_tp3 (a int) ON COMMIT DROP`, "42P16", "ON COMMIT can only be used on temporary tables")
	e.fails(`CREATE TABLE ddl_tp3 (a int) ON COMMIT DELETE ROWS`, "42P16", "ON COMMIT can only be used on temporary tables")
}

// insertNamespace commits a schema on the env's Tx, such as another session's temp schema.
func insertNamespace(t *testing.T, e *env, name string) uint32 {
	t.Helper()
	oid, err := e.x.Tx.InsertNamespace(context.Background(), name, e.x.Owner)
	if err != nil {
		t.Fatal(err)
	}
	e.settle()
	return oid
}

func TestTempViewImplicit(t *testing.T) {
	e := newEnv(t)
	e.withTemp()
	e.run(`CREATE TEMP TABLE ddl_vt (a int)`)
	e.run(`CREATE TABLE ddl_vp (a int)`)
	tmp := e.tempOID()
	e.settle()

	// An explicit TEMP view is temporary, with no notice.
	e.notices = nil
	e.run(`CREATE TEMP VIEW ddl_v1 AS SELECT a FROM ddl_vp`)
	if got := e.persistence(tmp, "ddl_v1"); got != "t" || len(e.notices) != 0 {
		t.Errorf("explicit: persistence %s, notices %v", got, e.notices)
	}

	// A view of a temp table is temporary, and says so.
	e.run(`CREATE VIEW ddl_v2 AS SELECT a FROM ddl_vt`)
	if got := e.lastNotice(); got != `NOTICE: view "ddl_v2" will be a temporary view` {
		t.Errorf("notice %q", got)
	}
	if got := e.persistence(tmp, "ddl_v2"); got != "t" {
		t.Errorf("ddl_v2: persistence %s, want t", got)
	}
	// The same through a subquery, a join, an expression and another temp view.
	e.run(`CREATE VIEW ddl_v3 AS SELECT a FROM ddl_vp WHERE a IN (SELECT a FROM ddl_vt)`)
	e.run(`CREATE VIEW ddl_v4 AS SELECT p.a FROM ddl_vp p JOIN ddl_vt t ON t.a = p.a`)
	e.run(`CREATE VIEW ddl_v5 AS SELECT a FROM ddl_v1`)
	e.lastNotice()
	for _, name := range []string{"ddl_v3", "ddl_v4", "ddl_v5"} {
		if got := e.persistence(tmp, name); got != "t" {
			t.Errorf("%s: persistence %s, want t", name, got)
		}
	}
	// A view of permanent tables is permanent.
	e.run(`CREATE VIEW ddl_v6 AS SELECT a FROM ddl_vp`)
	if got := e.persistence(2200, "ddl_v6"); got != "p" || len(e.notices) != 0 {
		t.Errorf("ddl_v6: persistence %s, notices %v", got, e.notices)
	}

	// Only the relations of the range table count: a sequence or a table that a constant names does not.
	e.run(`CREATE TEMP SEQUENCE ddl_vseq`)
	e.settle()
	e.notices = nil
	e.run(`CREATE VIEW ddl_v8 AS SELECT nextval('ddl_vseq') AS n`)
	e.run(`CREATE VIEW public.ddl_v9 AS SELECT 'ddl_vt'::regclass AS c`)
	for _, name := range []string{"ddl_v8", "ddl_v9"} {
		if got := e.persistence(2200, name); got != "p" {
			t.Errorf("%s: persistence %s, want p", name, got)
		}
	}
	if len(e.notices) != 0 {
		t.Errorf("notices %v", e.notices)
	}

	// A named permanent schema cannot hold it: the notice comes first, then the error.
	e.settle()
	e.notices = nil
	e.fails(`CREATE VIEW public.ddl_v7 AS SELECT a FROM ddl_vt`, "42P16", "cannot create temporary relation in non-temporary schema")
	if len(e.notices) != 1 || e.notices[0].Message != `view "ddl_v7" will be a temporary view` {
		t.Errorf("notices %v", e.notices)
	}
	e.fails(`CREATE TEMP VIEW public.ddl_v7 AS SELECT a FROM ddl_vp`, "42P16", "cannot create temporary relation in non-temporary schema")
}

func TestTempForeignKeys(t *testing.T) {
	e := newEnv(t)
	e.withTemp()
	e.run(`CREATE TEMP TABLE ddl_fp (id int PRIMARY KEY)`)
	e.run(`CREATE TABLE ddl_fperm (id int PRIMARY KEY)`)
	e.settle()

	e.run(`CREATE TEMP TABLE ddl_fc (pid int REFERENCES ddl_fp)`)
	e.run(`ALTER TABLE ddl_fc ADD CONSTRAINT ddl_fc_x FOREIGN KEY (pid) REFERENCES ddl_fp`)
	e.settle()
	e.fails(`CREATE TEMP TABLE ddl_fc2 (pid int REFERENCES ddl_fperm)`, "42P16", "constraints on temporary tables may reference only temporary tables")
	e.fails(`CREATE TABLE ddl_fc2 (pid int REFERENCES ddl_fp)`, "42P16", "constraints on permanent tables may reference only permanent tables")
	e.fails(`ALTER TABLE ddl_fperm ADD FOREIGN KEY (id) REFERENCES ddl_fp`, "42P16", "constraints on permanent tables may reference only permanent tables")
	e.fails(`ALTER TABLE ddl_fc ADD CONSTRAINT ddl_fc_y FOREIGN KEY (pid) REFERENCES ddl_fperm`, "42P16", "constraints on temporary tables may reference only temporary tables")

	// An unlogged table may reference permanent and unlogged tables, not temporary ones.
	e.fails(`CREATE UNLOGGED TABLE ddl_fu (pid int REFERENCES ddl_fp)`, "42P16", "constraints on unlogged tables may reference only permanent or unlogged tables")
	e.run(`CREATE UNLOGGED TABLE ddl_fu (id int PRIMARY KEY, pid int REFERENCES ddl_fperm)`)
	e.run(`CREATE UNLOGGED TABLE ddl_fu2 (pid int REFERENCES ddl_fu)`)
}

func TestSetSchemaTemp(t *testing.T) {
	const msg = "cannot move objects into or out of temporary schemas"
	e := newEnv(t)
	e.withTemp()
	e.run(`CREATE TEMP TABLE ddl_st (a int)`)
	e.run(`CREATE TABLE ddl_sp (a int)`)
	e.run(`CREATE SCHEMA ddl_sch`)
	e.settle()

	e.fails(`ALTER TABLE ddl_st SET SCHEMA public`, "0A000", msg)
	e.fails(`ALTER TABLE ddl_sp SET SCHEMA pg_temp`, "0A000", msg)
	e.fails(`ALTER TABLE ddl_sp SET SCHEMA pg_temp_0`, "0A000", msg)
	e.fails(`ALTER TABLE ddl_st SET SCHEMA ddl_sch`, "0A000", msg)
	insertNamespace(t, e, "pg_temp_1")
	e.fails(`ALTER TABLE ddl_sp SET SCHEMA pg_temp_1`, "0A000", msg)
	e.fails(`ALTER TABLE ddl_st SET SCHEMA pg_temp_1`, "0A000", msg)
	e.fails(`ALTER TABLE ddl_sp SET SCHEMA nonexistent`, "3F000", `schema "nonexistent" does not exist`)
	e.run(`ALTER TABLE ddl_sp SET SCHEMA ddl_sch`)

	// With no temp schema yet, SET SCHEMA pg_temp creates it for the error, as PostgreSQL does, and the
	// rollback takes it away.
	e2 := newEnv(t)
	e2.withTemp()
	e2.run(`CREATE TABLE ddl_sp (a int)`)
	e2.fails(`ALTER TABLE ddl_sp SET SCHEMA pg_temp`, "0A000", msg)
	if e2.namespace("pg_temp_0") != nil {
		t.Error("the failed statement left pg_temp_0")
	}
}

func TestTempNamespaceDrop(t *testing.T) {
	e := newEnv(t)
	e.withTemp()
	e.run(`CREATE TEMP TABLE ddl_dn (id serial PRIMARY KEY, a int DEFAULT 1)`)
	e.run(`CREATE TEMP VIEW ddl_dnv AS SELECT a FROM ddl_dn`)
	e.run(`CREATE TEMP SEQUENCE ddl_dnq`)
	tmp := e.tempOID()
	e.notices = nil

	// D12: the schema goes with its contents, and nobody is told.
	if err := DropTempNamespaces(context.Background(), e.x, []uint32{tmp}); err != nil {
		t.Fatal(err)
	}
	if len(e.notices) != 0 {
		t.Errorf("notices %v", e.notices)
	}
	e.checkPhys()
	if e.namespace("pg_temp_0") != nil {
		t.Error("pg_temp_0 is still there")
	}
	if n := e.scalar(`SELECT count(*) FROM pg_class WHERE relnamespace = ?`, int64(tmp)); n != "0" {
		t.Errorf("%s relations left", n)
	}
	if n := e.scalar(`SELECT count(*) FROM pg_depend WHERE objid = ? OR refobjid = ?`, int64(tmp), int64(tmp)); n != "0" {
		t.Errorf("%s dependencies on the schema left", n)
	}
	if n := e.scalar(`SELECT count(*) FROM pg_type WHERE typnamespace = ?`, int64(tmp)); n != "0" {
		t.Errorf("%s types left", n)
	}

	// D5: a leftover schema of the same name is dropped with its tables, and a new one is made.
	e.setPath()
	e.run(`CREATE TEMP TABLE ddl_dn2 (a int)`)
	old := e.tempOID()
	e.settle()
	e.setPath()
	e.x.Path.Temp = 0 // a new session does not know the leftover
	e.run(`CREATE TEMP TABLE ddl_dn3 (a int)`)
	if e.tempOID() == old {
		t.Error("the leftover schema was kept")
	}
	if c, _ := e.x.Tx.ClassByName(context.Background(), "ddl_dn2", old); c != nil {
		t.Error("the leftover table was kept")
	}
	if n := e.scalar(`SELECT count(*) FROM pg_class WHERE relname LIKE 'ddl_dn%'`); strings.TrimSpace(n) != "1" {
		t.Errorf("%s ddl_dn tables, want 1", n)
	}
}

// The temp schema belongs to the bootstrap superuser, whoever makes it (InitTempTableNamespace, namespace.c:4463).
func TestTempNamespaceOwner(t *testing.T) {
	e := newEnv(t)
	e.withTemp()
	e.x.Owner = 16384
	e.run(`CREATE TEMP TABLE ddl_ow (a int)`)
	if got := e.namespace("pg_temp_0").Owner; got != 10 {
		t.Errorf("owner %d, want 10", got)
	}
}

// DISCARD TEMP and DISCARD ALL drop the temp schema with what it holds (ResetTempTableNamespace); the other
// DISCARDs are the session's, and a session without a temp schema has nothing to drop.
func TestDiscardTemp(t *testing.T) {
	e := newEnv(t)
	e.withTemp()
	e.run(`DISCARD TEMP`)
	if e.namespace("pg_temp_0") != nil {
		t.Fatal("DISCARD TEMP created pg_temp_0")
	}
	e.run(`CREATE TEMP TABLE ddl_dt (a int)`)
	e.run(`CREATE TABLE ddl_dp (a int)`)
	tmp := e.tempOID()
	e.run(`DISCARD PLANS`)
	e.run(`DISCARD SEQUENCES`)
	e.classIn(tmp, "ddl_dt")
	e.run(`DISCARD TEMP`)
	if e.namespace("pg_temp_0") != nil {
		t.Error("DISCARD TEMP left pg_temp_0")
	}
	if n := e.scalar(`SELECT count(*) FROM pg_class WHERE relname = 'ddl_dt'`); n != "0" {
		t.Errorf("%s ddl_dt relations after DISCARD TEMP", n)
	}
	e.classIn(2200, "ddl_dp") // permanent tables stay
	e.settle()
	e.run(`CREATE TEMP TABLE ddl_dt2 (a int)`) // the schema is made again
	e.tempOID()
	e.run(`DISCARD ALL`)
	if e.namespace("pg_temp_0") != nil {
		t.Error("DISCARD ALL left pg_temp_0")
	}
}

// DISCARD ALL is refused in a transaction block with 25001 (discard.c:42), by PreventInBlock before Exec.
func TestPreventInBlockDiscard(t *testing.T) {
	wantErr(t, PreventInBlock(parseOne(t, "DISCARD ALL"), true), "25001", "DISCARD ALL cannot run inside a transaction block")
	for _, c := range []struct {
		sql     string
		inBlock bool
	}{{"DISCARD ALL", false}, {"DISCARD TEMP", true}, {"DISCARD PLANS", true}, {"DISCARD SEQUENCES", true}} {
		if err := PreventInBlock(parseOne(t, c.sql), c.inBlock); err != nil {
			t.Errorf("%s (block %v): %v", c.sql, c.inBlock, err)
		}
	}
}

// CREATE INDEX and ALTER TABLE are refused on a temp table of another session (DefineIndex, indexcmds.c:748;
// CheckAlterTableIsSafe, tablecmds.c:4471).
func TestOtherTempIndexAlter(t *testing.T) {
	e := newEnv(t)
	e.withTemp()
	e.run(`CREATE TEMP TABLE ddl_ot_t (a int)`)
	e.settle()
	e.x.Path.Temp = 0 // the session that owns pg_temp_0 is another one
	_, err := e.exec(`CREATE INDEX ON pg_temp_0.ddl_ot_t (a)`)
	wantErr(t, err, "0A000", "cannot create indexes on temporary tables of other sessions")
	_, err = e.exec(`ALTER TABLE pg_temp_0.ddl_ot_t ADD COLUMN b int`)
	wantErr(t, err, "0A000", "cannot alter temporary tables of other sessions")
}
