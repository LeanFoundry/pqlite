package ddl

import (
	"context"
	"fmt"
	"testing"
)

var ctxb = context.Background()

// seqRow is the data row of a sequence: last_value, log_cnt, is_called.
func (e *env) seqRow(name string) string {
	e.t.Helper()
	r := e.rows(fmt.Sprintf(`SELECT c1, c2, c3 FROM t%d`, e.class(name).OID))
	if len(r) != 1 {
		e.t.Fatalf("data of %s: rows %v, want one", name, r)
	}
	return fmt.Sprintf("%s %s %s", r[0][0], r[0][1], r[0][2])
}

// seqParams is the pg_sequence row of a sequence: type, start, increment, max, min, cache, cycle.
func (e *env) seqParams(name string) string {
	e.t.Helper()
	r := e.rows(fmt.Sprintf(`SELECT seqtypid, seqstart, seqincrement, seqmax, seqmin, seqcache, seqcycle FROM pg_sequence WHERE seqrelid = %d`, e.class(name).OID))
	if len(r) != 1 {
		e.t.Fatalf("pg_sequence row of %s: %v, want one", name, r)
	}
	return fmt.Sprint(r[0])
}

// TestSequenceOptions: the errors of init_params (sequence.c:1269), in the order it checks them.
func TestSequenceOptions(t *testing.T) {
	e := newEnv(t)
	for _, c := range []struct{ sql, code, msg, at string }{
		{`CREATE SEQUENCE ddl_seq_e INCREMENT 0`, "22023", "INCREMENT must not be zero", ""},
		{`CREATE SEQUENCE ddl_seq_e MINVALUE 10 MAXVALUE 5`, "22023", "MINVALUE (10) must be less than MAXVALUE (5)", ""},
		{`CREATE SEQUENCE ddl_seq_e START 0`, "22023", "START value (0) cannot be less than MINVALUE (1)", ""},
		{`CREATE SEQUENCE ddl_seq_e START 20 MAXVALUE 10`, "22023", "START value (20) cannot be greater than MAXVALUE (10)", ""},
		{`CREATE SEQUENCE ddl_seq_e AS text`, "22023", "sequence type must be smallint, integer, or bigint", ""},
		{`CREATE SEQUENCE ddl_seq_e AS smallint MAXVALUE 100000`, "22023", "MAXVALUE (100000) is out of range for sequence data type smallint", ""},
		{`CREATE SEQUENCE ddl_seq_e AS integer MINVALUE -3000000000`, "22023", "MINVALUE (-3000000000) is out of range for sequence data type integer", ""},
		{`CREATE SEQUENCE ddl_seq_e CACHE 0`, "22023", "CACHE (0) must be greater than zero", ""},
		{`CREATE SEQUENCE ddl_seq_e RESTART 0`, "22023", "RESTART value (0) cannot be less than MINVALUE (1)", ""},
		{`CREATE SEQUENCE ddl_seq_e AS nosuch`, "42704", `type "nosuch" does not exist`, "nosuch"},
		{`CREATE SEQUENCE ddl_seq_e INCREMENT 1 INCREMENT 2`, "42601", "conflicting or redundant options", "INCREMENT 2"},
		{`CREATE SEQUENCE ddl_seq_e CYCLE NO CYCLE`, "42601", "conflicting or redundant options", "NO CYCLE"},
		{`CREATE SEQUENCE ddl_seq_e SEQUENCE NAME x`, "42601", "invalid sequence option SEQUENCE NAME", "SEQUENCE NAME"},
		{`CREATE SEQUENCE ddl_seq_e INCREMENT 99999999999999999999`, "22003", `value "99999999999999999999" is out of range for type bigint`, ""},
	} {
		e.wantExec(c.sql, c.code, c.msg, c.at)
		if n := e.scalar(`SELECT count(*) FROM pg_class WHERE relname = 'ddl_seq_e'`); n != "0" {
			t.Errorf("%s: left a pg_class row", c.sql)
		}
	}
	e.checkPhys()
}

// TestSequenceOptionsExisting: init_params runs before the existing-relation check, which is the
// error of DefineRelation, and IF NOT EXISTS skips before init_params.
func TestSequenceOptionsExisting(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE SEQUENCE ddl_seq_x`)
	e.wantExec(`CREATE SEQUENCE ddl_seq_x INCREMENT 0`, "22023", "INCREMENT must not be zero", "")
	e.wantExec(`CREATE SEQUENCE ddl_seq_x`, "42P07", `relation "ddl_seq_x" already exists`, "")
	e.run(`CREATE SEQUENCE IF NOT EXISTS ddl_seq_x INCREMENT 0`)
	if len(e.notices) != 1 || e.notices[0].Code != "42P07" || e.notices[0].Message != `relation "ddl_seq_x" already exists, skipping` {
		t.Errorf("IF NOT EXISTS: notices %v", e.notices)
	}
	e.notices = nil
	e.run(`CREATE TABLE ddl_seq_tab (a integer)`)
	e.wantExec(`CREATE SEQUENCE ddl_seq_tab`, "42P07", `relation "ddl_seq_tab" already exists`, "")
}

func TestCreateSequence(t *testing.T) {
	e := newEnv(t)
	tag, err := e.exec(`CREATE SEQUENCE ddl_seq_a`)
	if err != nil || tag != "CREATE SEQUENCE" {
		t.Fatalf("CREATE SEQUENCE: %q, %v", tag, err)
	}
	e.checkPhys()
	cl := e.class("ddl_seq_a")
	if cl.Kind != 'S' || cl.NAtts != 3 || cl.Persistence != 'p' || cl.Type != 0 || cl.AM != 0 || cl.HasIndex || cl.FileNode != cl.OID || cl.Owner != 10 {
		t.Errorf("pg_class row %+v", *cl)
	}
	// One OID, for the relation: a sequence has no row type or array type.
	if next, err := e.x.Tx.NewOID(ctxb); err != nil || next != cl.OID+1 {
		t.Errorf("next OID %d, %v after relation %d", next, err, cl.OID)
	}
	if got := e.rows(fmt.Sprintf(`SELECT attnum, attname, atttypid, attnotnull FROM pg_attribute WHERE attrelid = %d AND attnum > 0 ORDER BY attnum`, cl.OID)); fmt.Sprint(got) != "[[1 last_value 20 1] [2 log_cnt 20 1] [3 is_called 16 1]]" {
		t.Errorf("attributes %v", got)
	}
	if n := e.scalar(fmt.Sprintf(`SELECT count(*) FROM pg_attribute WHERE attrelid = %d AND attnum < 0`, cl.OID)); n != "6" {
		t.Errorf("%s system attributes, want 6", n)
	}
	if n := e.scalar(`SELECT count(*) FROM pg_type WHERE typname IN ('ddl_seq_a', '_ddl_seq_a')`); n != "0" {
		t.Errorf("%s types of a sequence", n)
	}
	if got, want := e.seqParams("ddl_seq_a"), "[20 1 1 9223372036854775807 1 1 0]"; got != want {
		t.Errorf("pg_sequence %s, want %s", got, want)
	}
	if got := e.seqRow("ddl_seq_a"); got != "1 0 0" {
		t.Errorf("data %s, want 1 0 0", got)
	}
	if got := e.rows(fmt.Sprintf(`SELECT refclassid, refobjid, deptype FROM pg_depend WHERE classid = 1259 AND objid = %d`, cl.OID)); fmt.Sprint(got) != "[[2615 2200 n]]" {
		t.Errorf("dependencies %v", got)
	}

	e.run(`CREATE SEQUENCE ddl_seq_b AS smallint INCREMENT BY -2 MINVALUE -10 MAXVALUE 10 START WITH 5 CACHE 1 CYCLE`)
	if got, want := e.seqParams("ddl_seq_b"), "[21 5 -2 10 -10 1 1]"; got != want {
		t.Errorf("pg_sequence %s, want %s", got, want)
	}
	e.run(`CREATE SEQUENCE ddl_seq_d AS integer INCREMENT -1`)
	if got, want := e.seqParams("ddl_seq_d"), "[23 -1 -1 -1 -2147483648 1 0]"; got != want {
		t.Errorf("pg_sequence %s, want %s", got, want)
	}
	if got := e.seqRow("ddl_seq_d"); got != "-1 0 0" {
		t.Errorf("data %s, want -1 0 0", got)
	}
	e.run(`CREATE SEQUENCE ddl_seq_r START 5 RESTART 7`)
	if got := e.seqRow("ddl_seq_r"); got != "7 0 0" {
		t.Errorf("data %s, want 7 0 0", got)
	}
	e.run(`CREATE SCHEMA ddl_seq_s`)
	e.run(`CREATE SEQUENCE ddl_seq_s.q`)
	e.run(`CREATE SCHEMA ddl_seq_el CREATE SEQUENCE s1 START 3`)
	e.wantExec(`CREATE SEQUENCE pg_catalog.ddl_seq_c`, "42501", `permission denied to create "pg_catalog.ddl_seq_c"`, "")
}

// TestCreateSequenceTypeName: the name of a sequence is also the name of a type for the check of
// heap_create_with_catalog, and an array type that has that name gives way.
func TestCreateSequenceTypeName(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE TABLE ddl_seq_n (a integer)`)
	// _ddl_seq_n is the array type of ddl_seq_n; a sequence of that name moves it.
	e.run(`CREATE SEQUENCE _ddl_seq_n`)
	if n := e.scalar(`SELECT count(*) FROM pg_type WHERE typname = '_ddl_seq_n'`); n != "0" {
		t.Errorf("%s types named _ddl_seq_n, want 0 as the array type moved", n)
	}
	if n := e.scalar(`SELECT typname FROM pg_type WHERE typname LIKE '%ddl_seq_n' AND typtype = 'b'`); n != "__ddl_seq_n" {
		t.Errorf("array type is now %s, want __ddl_seq_n", n)
	}
}

func TestAlterSequence(t *testing.T) {
	e := newEnv(t)
	var calls []string
	e.x.SeqAltered = func(oid uint32, rewrote bool) { calls = append(calls, fmt.Sprint(oid, rewrote)) }
	e.run(`CREATE SEQUENCE ddl_seq_a`)
	cl := e.class("ddl_seq_a")
	// A session moves the sequence on; ALTER reads that row.
	if _, err := e.x.Conn.Exec(ctxb, fmt.Sprintf(`UPDATE t%d SET c1 = 100, c2 = 31, c3 = 1`, cl.OID)); err != nil {
		t.Fatal(err)
	}

	// RESTART WITH makes a new data row and a new relfilenode.
	oid := fmt.Sprint(cl.OID)
	e.run(`ALTER SEQUENCE ddl_seq_a INCREMENT BY 10 RESTART WITH 1000`)
	if got := e.seqRow("ddl_seq_a"); got != "1000 0 0" {
		t.Errorf("data %s, want 1000 0 0", got)
	}
	if got, want := e.seqParams("ddl_seq_a"), "[20 1 10 9223372036854775807 1 1 0]"; got != want {
		t.Errorf("pg_sequence %s, want %s", got, want)
	}
	re := e.class("ddl_seq_a")
	if re.FileNode == cl.OID || re.OID != cl.OID {
		t.Errorf("relfilenode %d of %d, want a new one", re.FileNode, re.OID)
	}
	if fmt.Sprint(calls) != fmt.Sprint([]string{oid + " true"}) {
		t.Errorf("hook calls %v", calls)
	}

	// Without RESTART the data row keeps its values but log_cnt is reset.
	if _, err := e.x.Conn.Exec(ctxb, fmt.Sprintf(`UPDATE t%d SET c1 = 1020, c2 = 29, c3 = 1`, cl.OID)); err != nil {
		t.Fatal(err)
	}
	e.run(`ALTER SEQUENCE ddl_seq_a MAXVALUE 5000`)
	if got := e.seqRow("ddl_seq_a"); got != "1020 0 1" {
		t.Errorf("data %s, want 1020 0 1", got)
	}
	e.run(`ALTER SEQUENCE ddl_seq_a RESTART`)
	if got := e.seqRow("ddl_seq_a"); got != "1 0 0" {
		t.Errorf("data %s, want 1 0 0", got)
	}
	e.run(`ALTER SEQUENCE ddl_seq_a MAXVALUE 50 NO CYCLE START 7`)
	if got, want := e.seqParams("ddl_seq_a"), "[20 7 10 50 1 1 0]"; got != want {
		t.Errorf("pg_sequence %s, want %s", got, want)
	}
	// A change of type moves a limit that is the limit of the old type, and keeps one that is not.
	e.run(`ALTER SEQUENCE ddl_seq_a AS smallint`)
	if got, want := e.seqParams("ddl_seq_a"), "[21 7 10 50 1 1 0]"; got != want {
		t.Errorf("pg_sequence %s, want %s", got, want)
	}
	e.run(`CREATE SEQUENCE ddl_seq_t AS integer`)
	e.run(`ALTER SEQUENCE ddl_seq_t AS bigint`)
	if got, want := e.seqParams("ddl_seq_t"), "[20 1 1 9223372036854775807 1 1 0]"; got != want {
		t.Errorf("pg_sequence %s, want %s", got, want)
	}
	e.wantExec(`ALTER SEQUENCE ddl_seq_a MINVALUE 60`, "22023", "MINVALUE (60) must be less than MAXVALUE (50)", "")
	e.wantExec(`ALTER SEQUENCE ddl_seq_a RESTART 99`, "22023", "RESTART value (99) cannot be greater than MAXVALUE (50)", "")
	e.wantExec(`ALTER SEQUENCE ddl_seq_a CACHE 2 CACHE 3`, "42601", "conflicting or redundant options", "CACHE 3")
	e.wantExec(`ALTER SEQUENCE ddl_seq_nosuch RESTART`, "42P01", `relation "ddl_seq_nosuch" does not exist`, "")
	e.wantExec(`ALTER SEQUENCE ddl_seq_nosuch_s.x RESTART`, "3F000", `schema "ddl_seq_nosuch_s" does not exist`, "")
	e.wantExec(`ALTER SEQUENCE pg_class RESTART`, "42501", `permission denied: "pg_class" is a system catalog`, "")
	if _, err := e.exec(`ALTER SEQUENCE IF EXISTS ddl_seq_nosuch RESTART`); err != nil {
		t.Fatal(err)
	}
	e.wantNotices("IF EXISTS", `relation "ddl_seq_nosuch" does not exist, skipping`)
	if _, err := e.exec(`ALTER SEQUENCE IF EXISTS ddl_seq_nosuch_s.x RESTART`); err != nil {
		t.Fatal(err)
	}
	e.wantNotices("IF EXISTS, no schema", `relation "x" does not exist, skipping`)

	// Not a sequence: sequence_open (sequence.c validate_relation_kind).
	e.run(`CREATE TABLE ddl_seq_tab (a integer)`)
	pe := e.wantExec(`ALTER SEQUENCE ddl_seq_tab RESTART`, "42809", `cannot open relation "ddl_seq_tab"`, "")
	if pe.Detail != "This operation is not supported for tables." {
		t.Errorf("DETAIL %q", pe.Detail)
	}
	e.run(`CREATE INDEX ddl_seq_ix ON ddl_seq_tab (a)`)
	pe = e.wantExec(`ALTER SEQUENCE ddl_seq_ix RESTART`, "42809", `cannot open relation "ddl_seq_ix"`, "")
	if pe.Detail != "This operation is not supported for indexes." {
		t.Errorf("DETAIL %q", pe.Detail)
	}
	e.checkPhys()
}

// TestSequenceOwnedBy is process_owned_by (sequence.c:1605).
func TestSequenceOwnedBy(t *testing.T) {
	e := newEnv(t)
	var calls []string
	e.x.SeqAltered = func(oid uint32, rewrote bool) { calls = append(calls, fmt.Sprint(rewrote)) }
	e.run(`CREATE SEQUENCE ddl_seq_a`)
	e.run(`CREATE SCHEMA ddl_seq_s`)
	e.run(`CREATE SEQUENCE ddl_seq_s.q`)
	e.run(`CREATE TABLE ddl_seq_t (a integer, b text)`)
	a := relObj(e.class("ddl_seq_a").OID)
	before := e.class("ddl_seq_a")
	e.run(`ALTER SEQUENCE ddl_seq_a OWNED BY ddl_seq_t.a`)
	if after := e.class("ddl_seq_a"); after.FileNode != before.FileNode {
		t.Errorf("relfilenode %d, want %d: OWNED BY does not rewrite", after.FileNode, before.FileNode)
	}
	if fmt.Sprint(calls) != "[false]" {
		t.Errorf("hook calls %v", calls)
	}
	if got := e.relDeps(a); got != "a1" {
		t.Errorf("dependencies %q, want a1", got)
	}
	// A new OWNED BY replaces the dependency; NONE removes it.
	e.run(`ALTER SEQUENCE ddl_seq_a OWNED BY ddl_seq_t.b`)
	if got := e.relDeps(a); got != "a2" {
		t.Errorf("dependencies %q, want a2", got)
	}
	e.run(`ALTER SEQUENCE ddl_seq_a OWNED BY NONE`)
	if got := e.relDeps(a); got != "" {
		t.Errorf("dependencies %q, want none", got)
	}
	e.run(`ALTER SEQUENCE ddl_seq_a OWNED BY ddl_seq_t.a`)

	e.wantExec(`ALTER SEQUENCE ddl_seq_a OWNED BY ddl_seq_t.nosuch`, "42703", `column "nosuch" of relation "ddl_seq_t" does not exist`, "")
	e.wantExec(`ALTER SEQUENCE ddl_seq_s.q OWNED BY ddl_seq_t.a`, "55000", "sequence must be in same schema as table it is linked to", "")
	pe := e.wantExec(`ALTER SEQUENCE ddl_seq_a OWNED BY ddl_seq_a.last_value`, "42809", `sequence cannot be owned by relation "ddl_seq_a"`, "")
	if pe.Detail != "This operation is not supported for sequences." {
		t.Errorf("DETAIL %q", pe.Detail)
	}
	pe = e.wantExec(`ALTER SEQUENCE ddl_seq_a OWNED BY foo`, "42601", "invalid OWNED BY option", "")
	if pe.Hint != "Specify OWNED BY table.column or OWNED BY NONE." {
		t.Errorf("HINT %q", pe.Hint)
	}
	e.wantExec(`ALTER SEQUENCE ddl_seq_a OWNED BY ddl_seq_nosuch.a`, "42P01", `relation "ddl_seq_nosuch" does not exist`, "")
	e.wantExec(`ALTER SEQUENCE ddl_seq_a OWNED BY ddl_seq_t.a OWNED BY NONE`, "42601", "conflicting or redundant options", "OWNED BY NONE")

	// The sequence is the one that was dropped with its table.
	e.run(`CREATE SEQUENCE ddl_seq_o OWNED BY ddl_seq_t.b`)
	if got := e.relDeps(relObj(e.class("ddl_seq_o").OID)); got != "a2" {
		t.Errorf("dependencies of a created sequence %q, want a2", got)
	}
	aOID, oOID := e.class("ddl_seq_a").OID, e.class("ddl_seq_o").OID
	tag, err := e.exec(`DROP TABLE ddl_seq_t`)
	if err != nil || tag != "DROP TABLE" || len(e.notices) != 0 {
		t.Fatalf("DROP TABLE: %q, %v, notices %v", tag, err, e.notices)
	}
	for _, oid := range []uint32{aOID, oOID} {
		if n := e.scalar(fmt.Sprintf(`SELECT count(*) FROM pg_class WHERE oid = %d`, oid)); n != "0" {
			t.Errorf("sequence %d is still there", oid)
		}
	}
	e.wantCleanedUp("owned sequences", ids{rel: aOID}, ids{rel: oOID})
	if n := e.scalar(`SELECT count(*) FROM pg_sequence WHERE seqrelid NOT IN (SELECT oid FROM pg_class)`); n != "0" {
		t.Errorf("%s pg_sequence rows without a sequence", n)
	}
	e.run(`CREATE SEQUENCE ddl_seq_n OWNED BY NONE`)
}

func TestDropSequence(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE SEQUENCE ddl_seq_b`)
	e.run(`CREATE SEQUENCE ddl_seq_c`)
	e.run(`CREATE SEQUENCE ddl_seq_d`)
	e.wantDrop(`DROP TABLE ddl_seq_b`, "42809", `"ddl_seq_b" is not a table`, "", "Use DROP SEQUENCE to remove a sequence.")
	e.wantDrop(`DROP SEQUENCE ddl_seq_nosuch`, "42P01", `sequence "ddl_seq_nosuch" does not exist`, "", "")
	b, c := e.class("ddl_seq_b").OID, e.class("ddl_seq_c").OID
	tag, err := e.exec(`DROP SEQUENCE ddl_seq_b, ddl_seq_c`)
	if err != nil || tag != "DROP SEQUENCE" {
		t.Fatalf("DROP SEQUENCE: %q, %v", tag, err)
	}
	e.wantCleanedUp("dropped sequences", ids{rel: b}, ids{rel: c})
	if n := e.scalar(fmt.Sprintf(`SELECT count(*) FROM pg_sequence WHERE seqrelid IN (%d, %d)`, b, c)); n != "0" {
		t.Errorf("%s pg_sequence rows of dropped sequences", n)
	}
	if _, err := e.exec(`DROP SEQUENCE IF EXISTS ddl_seq_b, ddl_seq_d`); err != nil {
		t.Fatal(err)
	}
	e.wantNotices("IF EXISTS", `sequence "ddl_seq_b" does not exist, skipping`)

	e.run(`CREATE SCHEMA ddl_seq_s CREATE SEQUENCE q`)
	q := e.classIn(e.namespace("ddl_seq_s").OID, "q").OID
	tag, err = e.exec(`DROP SCHEMA ddl_seq_s CASCADE`)
	if err != nil || tag != "DROP SCHEMA" {
		t.Fatalf("DROP SCHEMA: %q, %v", tag, err)
	}
	e.wantNotices("DROP SCHEMA", "drop cascades to sequence ddl_seq_s.q")
	e.wantCleanedUp("schema", ids{rel: q})
	e.run(`CREATE SCHEMA ddl_seq_s2 CREATE SEQUENCE q`)
	e.wantDrop(`DROP SCHEMA ddl_seq_s2`, "2BP01", "cannot drop schema ddl_seq_s2 because other objects depend on it",
		"sequence ddl_seq_s2.q depends on schema ddl_seq_s2", cascadeHint)
}

// TestSequenceOwnedBySystemColumn: get_attnum finds a system column, so OWNED BY table.ctid is accepted, with the
// attribute number -1; a view has no system columns.
func TestSequenceOwnedBySystemColumn(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE SEQUENCE ddl_seq_sc`)
	e.run(`CREATE TABLE ddl_seq_sct (a integer)`)
	e.run(`CREATE VIEW ddl_seq_scv AS SELECT a FROM ddl_seq_sct`)
	e.run(`ALTER SEQUENCE ddl_seq_sc OWNED BY ddl_seq_sct.ctid`)
	if got := e.relDeps(relObj(e.class("ddl_seq_sc").OID)); got != "a-1" {
		t.Errorf("dependencies %q, want a-1", got)
	}
	e.run(`ALTER SEQUENCE ddl_seq_sc OWNED BY ddl_seq_sct.tableoid`)
	if got := e.relDeps(relObj(e.class("ddl_seq_sc").OID)); got != "a-6" {
		t.Errorf("dependencies %q, want a-6", got)
	}
	e.wantExec(`ALTER SEQUENCE ddl_seq_sc OWNED BY ddl_seq_scv.ctid`, "42703", `column "ctid" of relation "ddl_seq_scv" does not exist`, "")
}
