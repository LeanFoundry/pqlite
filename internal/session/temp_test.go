package session

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/wire"
)

// insertTempNS commits a pg_temp_<n> schema by hand on s's writer, as the DDL that creates one will
// (Part C), and returns its OID. It does not make it the session's own.
func insertTempNS(t *testing.T, s *Session, n int) uint32 {
	t.Helper()
	ctx := context.Background()
	s.BeginTx()
	if _, err := s.writer(ctx); err != nil {
		t.Fatal(err)
	}
	oid, err := s.ctx.InsertNamespace(ctx, catalog.TempSchemaName(n), 10)
	if err != nil {
		t.Fatal(err)
	}
	mustRun(t, s, "COMMIT")
	return oid
}

func oneInt(t *testing.T, s *Session, sql string) string {
	t.Helper()
	got := rowsOf(t, s, sql)
	if len(got) != 1 {
		t.Fatalf("%s: %v", sql, got)
	}
	return got[0]
}

// The number of a temp schema is the lowest one that no open session has (D3), and a released one
// is taken again.
func TestTempNumberReuse(t *testing.T) {
	h, err := NewHandler(Config{})
	if err != nil {
		t.Fatal(err)
	}
	var ss [4]*Session
	for i := range ss {
		sess, err := h.Open(context.Background(), wire.Startup{User: "postgres", Database: "postgres"})
		if err != nil {
			t.Fatal(err)
		}
		ss[i] = sess.(*Session)
	}
	for i := 0; i < 3; i++ {
		if got := ss[i].tempNumber(); got != i {
			t.Errorf("session %d: number %d, want %d", i, got, i)
		}
	}
	if got := ss[0].tempNumber(); got != 0 {
		t.Errorf("a second call gave %d, the session keeps its number 0", got)
	}
	ss[1].releaseTempNumber()
	ss[1].releaseTempNumber() // twice does no harm
	ss[3].releaseTempNumber() // without a number: nothing
	if got := ss[3].tempNumber(); got != 1 {
		t.Errorf("after releasing 1: number %d, want 1", got)
	}
	if got := ss[1].tempNumber(); got != 3 {
		t.Errorf("released session asks again: number %d, want 3 (0, 1 and 2 are taken)", got)
	}
	ss[0].releaseTempNumber()
	ss[2].releaseTempNumber()
	if got := h.temps.alloc(); got != 0 {
		t.Errorf("after releasing 0 and 2: %d, want 0", got)
	}
	if got := h.temps.alloc(); got != 2 {
		t.Errorf("then %d, want 2", got)
	}
	if got := catalog.TempSchemaName(ss[3].tempNumber()); got != "pg_temp_1" {
		t.Errorf("name %s, want pg_temp_1", got)
	}
}

// A statement resolves pg_temp to the temp schema only while the catalog it runs on has its row
// (D4): a schema whose creation was rolled back, or that was dropped, is not resolved, and the search
// path follows. The session keeps the OID, for a rollback that brings the row back.
func TestTempNamespaceValidation(t *testing.T) {
	ctx := context.Background()
	s := open(t, nil)
	mustRun(t, s, "SET search_path = public, pg_temp")
	my := func() string { return oneInt(t, s, "SELECT pg_my_temp_schema()") }
	if got := my(); got != "0" {
		t.Errorf("without a temp schema pg_my_temp_schema() = %s, want 0", got)
	}

	// A schema created in a transaction that rolls back.
	s.BeginTx()
	if _, err := s.writer(ctx); err != nil {
		t.Fatal(err)
	}
	oid, err := s.ctx.InsertNamespace(ctx, "pg_temp_4", 10)
	if err != nil {
		t.Fatal(err)
	}
	s.tempNS = oid
	if got := my(); got != fmt.Sprint(oid) {
		t.Errorf("in the creating transaction pg_my_temp_schema() = %s, want %d", got, oid)
	}
	mustRun(t, s, "ROLLBACK")
	if got := my(); got != "0" || s.tempNS != oid {
		t.Errorf("after ROLLBACK pg_my_temp_schema() = %s, tempNS %d; want 0 and the OID %d kept", got, s.tempNS, oid)
	}

	// A committed one stays for every statement, until its row is deleted.
	oid = insertTempNS(t, s, 4)
	s.tempNS = oid
	for range 2 {
		if got := my(); got != fmt.Sprint(oid) || s.tempNS != oid {
			t.Errorf("committed schema: pg_my_temp_schema() = %s, tempNS %d; want %d, %d", got, s.tempNS, oid, oid)
		}
	}
	s.BeginTx()
	if _, err := s.writer(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.ctx.DeleteNamespace(ctx, oid); err != nil {
		t.Fatal(err)
	}
	mustRun(t, s, "COMMIT")
	if got := my(); got != "0" || s.tempNS != oid {
		t.Errorf("after the drop pg_my_temp_schema() = %s, tempNS %d; want 0 and the OID %d kept", got, s.tempNS, oid)
	}
}

// pg_my_temp_schema is the OID of the session's temp schema, or 0; pg_is_other_temp_schema is true
// for the temp schema of another session and no other schema (D20).
func TestMyTempSchema(t *testing.T) {
	a, b := openTwo(t)
	const mine, other = "SELECT pg_my_temp_schema()", "SELECT pg_is_other_temp_schema(%d)"
	if got := oneInt(t, a, mine); got != "0" {
		t.Errorf("without a temp schema pg_my_temp_schema() = %s, want 0", got)
	}
	ta, tb := insertTempNS(t, a, 0), insertTempNS(t, b, 1)
	if got := oneInt(t, a, fmt.Sprintf(other, ta)); got != "t" {
		t.Errorf("a without a temp schema: pg_is_other_temp_schema(%d) = %s, want t", ta, got)
	}
	a.tempNS, b.tempNS = ta, tb
	if got := oneInt(t, a, mine); got != fmt.Sprint(ta) {
		t.Errorf("a: pg_my_temp_schema() = %s, want %d", got, ta)
	}
	if got := oneInt(t, b, mine); got != fmt.Sprint(tb) {
		t.Errorf("b: pg_my_temp_schema() = %s, want %d", got, tb)
	}
	for _, c := range []struct {
		s    *Session
		oid  uint32
		want string
	}{
		{a, ta, "f"}, {a, tb, "t"}, {b, ta, "t"}, {b, tb, "f"},
		{a, 2200, "f"}, {a, 11, "f"}, {a, 999999, "f"}, {a, 0, "f"},
	} {
		if got := oneInt(t, c.s, fmt.Sprintf(other, c.oid)); got != c.want {
			t.Errorf("pg_is_other_temp_schema(%d) = %s, want %s", c.oid, got, c.want)
		}
	}
}

// A plan made for the session that owns a temp schema does not serve another session that lists the
// schema in its search_path: the second is refused (D9), so the temp schema is part of the key.
func TestPlanCacheKeyHasTempSchema(t *testing.T) {
	ctx := context.Background()
	a, b := openTwo(t)
	a.BeginTx()
	conn, err := a.writer(ctx)
	if err != nil {
		t.Fatal(err)
	}
	nsp, err := a.ctx.InsertNamespace(ctx, "pg_temp_7", 10)
	if err != nil {
		t.Fatal(err)
	}
	oid, err := a.ctx.NewOID(ctx)
	if err != nil {
		t.Fatal(err)
	}
	base, err := a.ctx.Class(ctx, 1259)
	if err != nil {
		t.Fatal(err)
	}
	cl := *base
	cl.OID, cl.Name, cl.Namespace, cl.Persistence, cl.NAtts = oid, "tmp_a", nsp, 't', 1
	attrs, err := a.ctx.Attributes(ctx, 1259)
	if err != nil {
		t.Fatal(err)
	}
	at := *attrs[0]
	at.RelID = oid
	if err := a.ctx.InsertClass(ctx, &cl); err != nil {
		t.Fatal(err)
	}
	if err := a.ctx.InsertAttribute(ctx, &at); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, fmt.Sprintf("CREATE TABLE %s (%s)", catalog.PhysTable(&cl), catalog.PhysColumn(&cl, &at))); err != nil {
		t.Fatal(err)
	}
	mustRun(t, a, "COMMIT")
	a.tempNS = nsp

	mustRun(t, a, "SET search_path = pg_temp, pg_catalog, public")
	if got := rowsOf(t, a, "SELECT * FROM tmp_a"); len(got) != 0 {
		t.Fatalf("a: %v, want no rows", got)
	}
	if a.plans.Len() == 0 {
		t.Fatal("the plan of a was not cached")
	}
	mustRun(t, b, "SET search_path = pg_temp_7, pg_catalog, public")
	_, err = run(b, "SELECT * FROM tmp_a")
	wantErr(t, err, "0A000", "cannot access temporary tables of other sessions")
}

// myTemp is pg_my_temp_schema() of the session: 0 until it has a temp schema.
func myTemp(t *testing.T, s *Session) string {
	t.Helper()
	return oneInt(t, s, "SELECT pg_my_temp_schema()")
}

// A temp table masks a permanent one of the same name until it is dropped, and a search_path that
// names pg_temp after public does not mask it.
func TestTempMasksPermanent(t *testing.T) {
	s := open(t, nil)
	runSteps(t, s, []seqStep{
		{sql: "CREATE TABLE tm_t (a int)"},
		{sql: "INSERT INTO tm_t VALUES (1)"},
		{sql: "CREATE TEMP TABLE tm_t (a int)"},
		{sql: "INSERT INTO tm_t VALUES (2)"},
		{sql: "SELECT a FROM tm_t", rows: []string{"2"}},
		{sql: "SELECT a FROM public.tm_t", rows: []string{"1"}},
		{sql: "SELECT a FROM pg_temp.tm_t", rows: []string{"2"}},
		{sql: "SELECT relname, relpersistence FROM pg_class WHERE relname = 'tm_t' ORDER BY relpersistence", rows: []string{"tm_t|p", "tm_t|t"}},
		{sql: "SET search_path = public, pg_temp"},
		{sql: "SELECT a FROM tm_t", rows: []string{"1"}},
		{sql: "RESET search_path"},
		{sql: "SELECT a FROM tm_t", rows: []string{"2"}},
		{sql: "DROP TABLE tm_t"},
		{sql: "SELECT a FROM tm_t", rows: []string{"1"}},
		{sql: "CREATE TABLE pg_temp.tm_u (a int)"},
		{sql: "SELECT relpersistence FROM pg_class WHERE relname = 'tm_u'", rows: []string{"t"}},
	})
	if myTemp(t, s) == "0" {
		t.Error("pg_my_temp_schema() is 0 after temp tables were made")
	}
}

// A transaction that rolls back leaves no temp schema and no temp table; a failed statement that
// would have made the schema does the same.
func TestTempRollback(t *testing.T) {
	s := open(t, nil)
	runSteps(t, s, []seqStep{
		{sql: "BEGIN"},
		{sql: "CREATE TEMP TABLE tr_t (a int)"},
		{sql: "INSERT INTO tr_t VALUES (1)"},
		{sql: "SELECT a FROM tr_t", rows: []string{"1"}},
		{sql: "ROLLBACK"},
		{sql: "SELECT a FROM tr_t", code: "42P01", msg: `relation "tr_t" does not exist`, pos: 15},
	})
	if got := myTemp(t, s); got != "0" {
		t.Errorf("after ROLLBACK pg_my_temp_schema() = %s, want 0", got)
	}
	runSteps(t, s, []seqStep{
		{sql: "CREATE TEMP TABLE tr_t (a int, a int)", code: "42701", msg: `column "a" specified more than once`},
	})
	if got := myTemp(t, s); got != "0" {
		t.Errorf("after the failed statement pg_my_temp_schema() = %s, want 0", got)
	}
	runSteps(t, s, []seqStep{
		{sql: "CREATE TEMP TABLE tr_t (a int)"},
		{sql: "INSERT INTO tr_t VALUES (7)"},
		{sql: "SELECT a FROM tr_t", rows: []string{"7"}},
	})
	if got := myTemp(t, s); got == "0" {
		t.Error("pg_my_temp_schema() is 0 after the table was made")
	}
}

// ROLLBACK TO a savepoint removes the temp tables made after it, and the schema when it was made
// there too.
func TestTempSavepointRollback(t *testing.T) {
	s := open(t, nil)
	runSteps(t, s, []seqStep{
		{sql: "BEGIN"},
		{sql: "SAVEPOINT a"},
		{sql: "CREATE TEMP TABLE sp_t (a int)"},
		{sql: "ROLLBACK TO a"},
	})
	if got := myTemp(t, s); got != "0" {
		t.Errorf("after ROLLBACK TO pg_my_temp_schema() = %s, want 0", got)
	}
	runSteps(t, s, []seqStep{
		{sql: "SELECT a FROM sp_t", code: "42P01", msg: `relation "sp_t" does not exist`, pos: 15},
		{sql: "ROLLBACK"},
		{sql: "BEGIN"},
		{sql: "CREATE TEMP TABLE sp_x (a int)"},
		{sql: "SAVEPOINT a"},
		{sql: "CREATE TEMP TABLE sp_y (a int)"},
		{sql: "INSERT INTO sp_x VALUES (1)"},
		{sql: "ROLLBACK TO a"},
		{sql: "SELECT a FROM sp_x", rows: []string{}},
		{sql: "SAVEPOINT b"},
		{sql: "SELECT a FROM sp_y", code: "42P01", msg: `relation "sp_y" does not exist`, pos: 15},
		{sql: "ROLLBACK TO b"},
		{sql: "CREATE TEMP TABLE sp_y (b int)"},
		{sql: "COMMIT"},
		{sql: "SELECT count(*) FROM sp_y", rows: []string{"0"}},
	})
	if got := myTemp(t, s); got == "0" {
		t.Error("pg_my_temp_schema() is 0 after the commit")
	}
}

// A search_path that begins with pg_temp before the schema exists makes a plain CREATE TABLE create it
// and put the table in it (the pending temp creation, namespace.c:694).
func TestTempPendingCreation(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "SET search_path = pg_temp, public")
	if got := myTemp(t, s); got != "0" {
		t.Fatalf("pg_my_temp_schema() = %s before, want 0", got)
	}
	runSteps(t, s, []seqStep{
		{sql: "CREATE TABLE pc_t (a int)"},
		{sql: "SELECT relpersistence FROM pg_class WHERE relname = 'pc_t'", rows: []string{"t"}},
		{sql: "CREATE VIEW pc_v AS SELECT 1 AS n"},
		{sql: "SELECT relpersistence FROM pg_class WHERE relname = 'pc_v'", rows: []string{"t"}},
		{sql: "CREATE TABLE public.pc_p (a int)"},
		{sql: "SELECT relpersistence FROM pg_class WHERE relname = 'pc_p'", rows: []string{"p"}},
	})
	if got := myTemp(t, s); got == "0" {
		t.Error("pg_my_temp_schema() is 0 after the CREATE TABLE")
	}
	// With public first, a plain CREATE TABLE does not make the schema.
	s2 := open(t, nil)
	mustRun(t, s2, "SET search_path = public, pg_temp")
	mustRun(t, s2, "CREATE TABLE pc_t2 (a int)")
	if got := myTemp(t, s2); got != "0" {
		t.Errorf("pg_my_temp_schema() = %s after a permanent CREATE TABLE, want 0", got)
	}
}

// A prepared statement that read a permanent table reads the temp table of the same name that is made
// after it, as a statement that is parsed again does.
func TestPreparedSeesTempMask(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE pm_t (a int)")
	mustRun(t, s, "INSERT INTO pm_t VALUES (1)")
	mustParse(t, s, "p", "SELECT a FROM pm_t")
	read := func() string {
		t.Helper()
		mustBind(t, s, "", "p")
		c := mustExec(t, s, "")
		if len(c.sets) != 1 || len(c.sets[0].rows) != 1 {
			t.Fatalf("result %v", c.sets)
		}
		return strings.Join(c.sets[0].rows[0], ",")
	}
	if got := read(); got != "1" {
		t.Fatalf("before: %s, want 1", got)
	}
	if got := read(); got != "1" {
		t.Fatalf("again: %s, want 1", got)
	}
	mustRun(t, s, "CREATE TEMP TABLE pm_t (a int)")
	mustRun(t, s, "INSERT INTO pm_t VALUES (2)")
	if got := read(); got != "2" {
		t.Errorf("after CREATE TEMP TABLE: %s, want 2", got)
	}
	mustRun(t, s, "DROP TABLE pm_t")
	if got := read(); got != "1" {
		t.Errorf("after DROP of the temp table: %s, want 1", got)
	}
}

// A DROP SCHEMA of the session's temp schema that is rolled back, in a transaction or to a savepoint,
// leaves the session its schema: the statements that ran inside saw none, and the ones after see it
// again with its tables (D4).
func TestTempDropRolledBack(t *testing.T) {
	for _, savepoint := range []bool{false, true} {
		s := open(t, nil)
		runSteps(t, s, []seqStep{
			{sql: "CREATE TEMP TABLE keep (a int)"},
			{sql: "INSERT INTO keep VALUES (1)"},
		})
		name := rowsOf(t, s, "SELECT nspname FROM pg_namespace WHERE oid = pg_my_temp_schema()")[0]
		oid := myTemp(t, s)
		steps := []seqStep{{sql: "BEGIN"}}
		end := "ROLLBACK"
		if savepoint {
			steps = append(steps, seqStep{sql: "SAVEPOINT a"})
			end = "ROLLBACK TO a"
		}
		steps = append(steps,
			seqStep{sql: "DROP SCHEMA " + name + " CASCADE"},
			seqStep{sql: "SELECT 1", rows: []string{"1"}},
			seqStep{sql: end},
			seqStep{sql: "SELECT a FROM keep", rows: []string{"1"}},
			seqStep{sql: "CREATE TEMP TABLE y (a int)"},
			seqStep{sql: "SELECT a FROM keep", rows: []string{"1"}},
			seqStep{sql: "COMMIT"},
			seqStep{sql: "SELECT a FROM keep", rows: []string{"1"}},
		)
		runSteps(t, s, steps)
		if got := myTemp(t, s); got != oid {
			t.Errorf("savepoint %v: pg_my_temp_schema() = %s, want %s", savepoint, got, oid)
		}
	}

	// A temp table made after the drop makes a schema of the same name in the transaction; the
	// rollback removes it, and the old one is the session's again, found by its name.
	s := open(t, nil)
	runSteps(t, s, []seqStep{
		{sql: "CREATE TEMP TABLE keep (a int)"},
		{sql: "INSERT INTO keep VALUES (1)"},
	})
	name := rowsOf(t, s, "SELECT nspname FROM pg_namespace WHERE oid = pg_my_temp_schema()")[0]
	oid := myTemp(t, s)
	runSteps(t, s, []seqStep{
		{sql: "BEGIN"},
		{sql: "DROP SCHEMA " + name + " CASCADE"},
		{sql: "CREATE TEMP TABLE z (a int)"},
		{sql: "ROLLBACK"},
		{sql: "SELECT a FROM keep", rows: []string{"1"}},
		{sql: "CREATE TEMP TABLE z (a int)"},
		{sql: "SELECT a FROM keep", rows: []string{"1"}},
	})
	if got := myTemp(t, s); got != oid {
		t.Errorf("after the rollback pg_my_temp_schema() = %s, want %s", got, oid)
	}
}
