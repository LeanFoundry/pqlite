package ddl

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// The tests of DROP run the cases of tests/golden/ddl/drop.sql, whose expected output
// (drop.out) was recorded from PostgreSQL 18.7.

const cascadeHint = "Use DROP ... CASCADE to drop the dependent objects too."

// wantDrop runs a DROP that must fail and checks code, message, DETAIL and HINT, and that the error
// has no position. A failed DROP changes nothing, so the SQLite schema must still agree with the catalog.
func (e *env) wantDrop(sql, code, msg, detail, hint string) {
	e.t.Helper()
	_, err := e.exec(sql)
	pe := wantErr(e.t, err, code, msg)
	if pe.Detail != detail || pe.Hint != hint {
		e.t.Errorf("%s:\n DETAIL %q, want %q\n HINT   %q, want %q", sql, pe.Detail, detail, pe.Hint, hint)
	}
	if pe.Position != 0 {
		e.t.Errorf("%s: position %d, want none", sql, pe.Position)
	}
	e.checkPhys()
}

// wantNotices checks the notices sent since the last call, each as "message" or "message|detail".
func (e *env) wantNotices(sql string, want ...string) {
	e.t.Helper()
	var got []string
	for _, n := range e.notices {
		s := n.Message
		if n.Detail != "" {
			s += "|" + n.Detail
		}
		if n.Severity != "NOTICE" || n.Code != pgerr.SuccessfulCompletion || n.Hint != "" || n.Position != 0 {
			e.t.Errorf("%s: notice %+v: want severity NOTICE, code 00000, no hint, no position", sql, *n)
		}
		got = append(got, s)
	}
	e.notices = nil
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		e.t.Errorf("%s: notices\n got  %q\n want %q", sql, got, want)
	}
}

// exists reports whether a row of the catalog table has the name.
func (e *env) exists(table, col, name string) bool {
	e.t.Helper()
	return e.scalar(`SELECT count(*) FROM `+table+` WHERE `+col+` = ?`, name) != "0"
}

// ids is the OIDs of a table: the relation, its row type and its array type.
type ids struct{ rel, row, array uint32 }

func (e *env) ids(nsp uint32, name string) ids {
	e.t.Helper()
	c := e.classIn(nsp, name)
	ty, err := e.x.Tx.Type(context.Background(), c.Type)
	if err != nil || ty == nil {
		e.t.Fatalf("row type of %s: %v, %v", name, ty, err)
	}
	return ids{c.OID, c.Type, ty.Array}
}

// wantCleanedUp checks that no catalog row names a dropped table, that no pg_depend row names an
// object that is gone on either side, and that the SQLite schema agrees with the catalog.
func (e *env) wantCleanedUp(what string, tabs ...ids) {
	e.t.Helper()
	for _, id := range tabs {
		in := fmt.Sprintf("(%d, %d, %d)", id.rel, id.row, id.array)
		for _, q := range []string{
			`SELECT count(*) FROM pg_class WHERE oid = %[1]d`,
			`SELECT count(*) FROM pg_attribute WHERE attrelid = %[1]d`,
			`SELECT count(*) FROM pg_attrdef WHERE adrelid = %[1]d`,
			`SELECT count(*) FROM pg_constraint WHERE conrelid = %[1]d`,
			`SELECT count(*) FROM pg_index WHERE indrelid = %[1]d`,
			`SELECT count(*) FROM pg_constraint WHERE confrelid = %[1]d`,
			`SELECT count(*) FROM pg_type WHERE oid IN ` + in + ` OR typrelid = %[1]d`,
			`SELECT count(*) FROM pg_depend WHERE objid IN ` + in + ` OR refobjid IN ` + in,
			`SELECT count(*) FROM pg_description WHERE objoid IN ` + in,
			`SELECT count(*) FROM sqlite_schema WHERE name = 't%[1]d'`,
		} {
			q = strings.ReplaceAll(q, "%[1]d", fmt.Sprint(id.rel))
			if n := e.scalar(q); n != "0" {
				e.t.Errorf("%s: %s = %s, want 0", what, q, n)
			}
		}
	}
	// An index row of a table that is gone, or of an index that is, and the other way round.
	if r := e.rows(`SELECT indexrelid FROM pg_index i WHERE NOT EXISTS (SELECT 1 FROM pg_class c WHERE c.oid = i.indexrelid) OR NOT EXISTS (SELECT 1 FROM pg_class c WHERE c.oid = i.indrelid)`); len(r) != 0 {
		e.t.Errorf("%s: pg_index rows of a missing index or table: %v", what, r)
	}
	if r := e.rows(`SELECT oid FROM pg_class c WHERE relkind = 'i' AND oid >= 16384 AND NOT EXISTS (SELECT 1 FROM pg_index i WHERE i.indexrelid = c.oid)`); len(r) != 0 {
		e.t.Errorf("%s: index relations without a pg_index row: %v", what, r)
	}
	for _, side := range []string{"", "ref"} {
		q := strings.ReplaceAll(`SELECT d.@classid, d.@objid FROM pg_depend d WHERE d.@objid >= 16384 AND (
			d.@classid = 1259 AND NOT EXISTS (SELECT 1 FROM pg_class c WHERE c.oid = d.@objid) OR
			d.@classid = 1247 AND NOT EXISTS (SELECT 1 FROM pg_type c WHERE c.oid = d.@objid) OR
			d.@classid = 2606 AND NOT EXISTS (SELECT 1 FROM pg_constraint c WHERE c.oid = d.@objid) OR
			d.@classid = 2604 AND NOT EXISTS (SELECT 1 FROM pg_attrdef c WHERE c.oid = d.@objid) OR
			d.@classid = 2615 AND NOT EXISTS (SELECT 1 FROM pg_namespace c WHERE c.oid = d.@objid))`, "@", side)
		if r := e.rows(q); len(r) != 0 {
			e.t.Errorf("%s: pg_depend rows (%sclassid, %sobjid) name a missing object: %v", what, side, side, r)
		}
	}
	e.checkPhys()
}

func TestDropTable(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE TABLE ddl_drop_a (a integer NOT NULL DEFAULT 1 CHECK (a > 0), b text DEFAULT 'x', CONSTRAINT ddl_drop_a_ab CHECK (b <> ''))`)
	a := e.ids(2200, "ddl_drop_a")
	// A comment on the table and one on a column go with it (deleteOneObject, dependency.c:1333).
	for _, sub := range []int{0, 1} {
		if _, err := e.x.Tx.Exec(context.Background(), `INSERT INTO pg_description (objoid, classoid, objsubid, description) VALUES (?, 1259, ?, 'c')`, int64(a.rel), int64(sub)); err != nil {
			t.Fatal(err)
		}
	}
	tag, err := e.exec(`DROP TABLE ddl_drop_a`)
	if err != nil || tag != "DROP TABLE" || len(e.notices) != 0 {
		t.Fatalf("DROP TABLE: %q, %v, notices %v", tag, err, e.notices)
	}
	e.wantCleanedUp("DROP TABLE", a)
	if e.exists("pg_type", "typname", "ddl_drop_a") || e.exists("pg_type", "typname", "_ddl_drop_a") || e.exists("pg_class", "relname", "ddl_drop_a") {
		t.Error("the names of the table and its types are still taken")
	}

	// The name can be used again, with other columns.
	e.run(`CREATE TABLE ddl_drop_a (z text)`)
	if got := e.scalar(`SELECT group_concat(attname) FROM pg_attribute WHERE attrelid = ? AND attnum > 0`, int64(e.class("ddl_drop_a").OID)); got != "z" {
		t.Errorf("columns of the new table: %s, want z", got)
	}
	if e.class("ddl_drop_a").OID == a.rel {
		t.Error("the new table reuses the OID of the dropped one")
	}
}

// TestDropMany: all the names of a statement are looked up before anything is deleted.
func TestDropMany(t *testing.T) {
	e := newEnv(t)
	for _, n := range []string{"ddl_drop_a", "ddl_drop_b", "ddl_drop_c"} {
		e.run(`CREATE TABLE ` + n + ` (z text)`)
	}
	_, err := e.exec(`DROP TABLE ddl_drop_a, ddl_drop_nosuch`)
	wantErr(t, err, "42P01", `table "ddl_drop_nosuch" does not exist`)
	for _, n := range []string{"ddl_drop_a", "ddl_drop_b", "ddl_drop_c"} {
		if !e.exists("pg_class", "relname", n) {
			t.Errorf("%s was dropped by a statement that failed", n)
		}
	}
	e.run(`DROP TABLE ddl_drop_a, ddl_drop_b, ddl_drop_b`)
	if e.exists("pg_class", "relname", "ddl_drop_a") || e.exists("pg_class", "relname", "ddl_drop_b") || !e.exists("pg_class", "relname", "ddl_drop_c") {
		t.Error("DROP TABLE a, b, b did not drop a and b only")
	}
}

func TestDropIfExists(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE TABLE ddl_drop_b (a integer)`)
	e.run(`CREATE TABLE ddl_drop_c (a integer)`)
	for _, c := range []struct {
		sql     string
		notices []string
	}{
		{`DROP TABLE IF EXISTS ddl_drop_a, ddl_drop_nosuch, ddl_drop_b`, []string{`table "ddl_drop_a" does not exist, skipping`, `table "ddl_drop_nosuch" does not exist, skipping`}},
		{`DROP TABLE IF EXISTS ddl_drop_nosuch_s.t`, []string{`schema "ddl_drop_nosuch_s" does not exist, skipping`}},
		{`DROP TABLE IF EXISTS ddl_drop_nosuch_s.t, ddl_drop_c CASCADE`, []string{`schema "ddl_drop_nosuch_s" does not exist, skipping`}},
		{`DROP INDEX IF EXISTS ddl_drop_nosuch`, []string{`index "ddl_drop_nosuch" does not exist, skipping`}},
		{`DROP SEQUENCE IF EXISTS ddl_drop_nosuch`, []string{`sequence "ddl_drop_nosuch" does not exist, skipping`}},
		{`DROP VIEW IF EXISTS ddl_drop_nosuch`, []string{`view "ddl_drop_nosuch" does not exist, skipping`}},
		{`DROP MATERIALIZED VIEW IF EXISTS ddl_drop_nosuch`, []string{`materialized view "ddl_drop_nosuch" does not exist, skipping`}},
		{`DROP FOREIGN TABLE IF EXISTS ddl_drop_nosuch`, []string{`foreign table "ddl_drop_nosuch" does not exist, skipping`}},
		{`DROP SCHEMA IF EXISTS ddl_drop_e`, []string{`schema "ddl_drop_e" does not exist, skipping`}},
	} {
		tag, err := e.exec(c.sql)
		if err != nil {
			t.Fatalf("%s: %v", c.sql, err)
		}
		if want := CommandTag(parseOne(t, c.sql)); tag != want || tag == unknownTag {
			t.Errorf("%s: tag %q, want %q", c.sql, tag, want)
		}
		e.wantNotices(c.sql, c.notices...)
	}
	if e.exists("pg_class", "relname", "ddl_drop_b") || e.exists("pg_class", "relname", "ddl_drop_c") {
		t.Error("IF EXISTS did not drop the tables that exist")
	}
	e.checkPhys()

	// Without IF EXISTS the same names are errors.
	for _, c := range []struct{ sql, code, msg string }{
		{`DROP TABLE ddl_drop_nosuch`, "42P01", `table "ddl_drop_nosuch" does not exist`},
		{`DROP TABLE ddl_drop_nosuch_s.t`, "3F000", `schema "ddl_drop_nosuch_s" does not exist`},
		{`DROP TABLE ddl_drop_b`, "42P01", `table "ddl_drop_b" does not exist`},
		{`DROP INDEX ddl_drop_nosuch`, "42704", `index "ddl_drop_nosuch" does not exist`},
		{`DROP SEQUENCE ddl_drop_nosuch`, "42P01", `sequence "ddl_drop_nosuch" does not exist`},
		{`DROP VIEW ddl_drop_nosuch`, "42P01", `view "ddl_drop_nosuch" does not exist`},
		{`DROP MATERIALIZED VIEW ddl_drop_nosuch`, "42P01", `materialized view "ddl_drop_nosuch" does not exist`},
		{`DROP FOREIGN TABLE ddl_drop_nosuch`, "42704", `foreign table "ddl_drop_nosuch" does not exist`},
		{`DROP SCHEMA ddl_drop_e`, "3F000", `schema "ddl_drop_e" does not exist`},
		{`DROP TABLE a.b.c.d`, "42601", `improper relation name (too many dotted names): a.b.c.d`},
		{`DROP TABLE IF EXISTS other_db.public.t`, "0A000", `cross-database references are not implemented: "other_db.public.t"`},
	} {
		e.wantDrop(c.sql, c.code, c.msg, "", "")
	}
	if len(e.notices) != 0 {
		t.Errorf("notices %v", e.notices)
	}
}

func TestDropWrongKind(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.run(`CREATE TABLE ddl_drop_k (a integer)`)
	for _, c := range []struct{ sql, msg string }{
		{`DROP INDEX ddl_drop_k`, `"ddl_drop_k" is not an index`},
		{`DROP INDEX IF EXISTS ddl_drop_k`, `"ddl_drop_k" is not an index`},
		{`DROP SEQUENCE ddl_drop_k`, `"ddl_drop_k" is not a sequence`},
		{`DROP VIEW ddl_drop_k`, `"ddl_drop_k" is not a view`},
		{`DROP MATERIALIZED VIEW ddl_drop_k`, `"ddl_drop_k" is not a materialized view`},
		{`DROP FOREIGN TABLE ddl_drop_k`, `"ddl_drop_k" is not a foreign table`},
	} {
		e.wantDrop(c.sql, "42809", c.msg, "", "Use DROP TABLE to remove a table.")
	}
	e.wantDrop(`DROP TABLE pg_namespace_oid_index`, "42809", `"pg_namespace_oid_index" is not a table`, "", "Use DROP INDEX to remove an index.")

	// The hint names the kind of relation that was found; a kind with no entry in the table gets none.
	for i, k := range []struct {
		kind byte
		hint string
	}{
		{'S', "Use DROP SEQUENCE to remove a sequence."},
		{'v', "Use DROP VIEW to remove a view."},
		{'m', "Use DROP MATERIALIZED VIEW to remove a materialized view."},
		{'i', "Use DROP INDEX to remove an index."},
		{'I', "Use DROP INDEX to remove an index."},
		{'c', "Use DROP TYPE to remove a type."},
		{'f', "Use DROP FOREIGN TABLE to remove a foreign table."},
		{'t', ""},
	} {
		name := fmt.Sprintf("ddl_drop_kind%d", i)
		if k.kind == 'S' { // a sequence has a table, which a bare pg_class row would lack
			e.run(`CREATE SEQUENCE ` + name)
		} else if err := e.x.Tx.InsertClass(ctx, &catalog.Class{OID: 90000 + uint32(i), Name: name, Namespace: 2200, Owner: 10, Kind: k.kind, Persistence: 'p'}); err != nil {
			t.Fatal(err)
		}
		e.wantDrop(`DROP TABLE `+name, "42809", fmt.Sprintf(`"%s" is not a table`, name), "", k.hint)
	}
	e.wantDrop(`DROP VIEW ddl_drop_kind0`, "42809", `"ddl_drop_kind0" is not a view`, "", "Use DROP SEQUENCE to remove a sequence.")
	e.wantDrop(`DROP SEQUENCE ddl_drop_kind1`, "42809", `"ddl_drop_kind1" is not a sequence`, "", "Use DROP VIEW to remove a view.")
	if !e.exists("pg_class", "relname", "ddl_drop_k") {
		t.Error("the table was dropped by DROP INDEX")
	}
	e.run(`DROP TABLE ddl_drop_k`)
}

func TestDropSystemCatalog(t *testing.T) {
	e := newEnv(t)
	for _, sql := range []string{`DROP TABLE pg_class`, `DROP TABLE pg_catalog.pg_class`} {
		e.wantDrop(sql, "42501", `permission denied: "pg_class" is a system catalog`, "", "")
	}
	// The wrong-kind error comes first, as in RangeVarCallbackForDropRelation.
	e.wantDrop(`DROP TABLE pg_catalog.pg_namespace_oid_index`, "42809", `"pg_namespace_oid_index" is not a table`, "", "Use DROP INDEX to remove an index.")
	// A relation of the pg_toast schema is a system catalog whatever its OID (IsToastClass). The row
	// has no SQLite table, so checkPhys stays out.
	if err := e.x.Tx.InsertClass(context.Background(), &catalog.Class{OID: 90100, Name: "pg_toast_90000", Namespace: 99, Owner: 10, Kind: 'r', Persistence: 'p'}); err != nil {
		t.Fatal(err)
	}
	_, err := e.exec(`DROP TABLE pg_toast.pg_toast_90000`)
	wantErr(t, err, "42501", `permission denied: "pg_toast_90000" is a system catalog`)
}

func TestDropPinned(t *testing.T) {
	e := newEnv(t)
	for _, s := range []string{"pg_catalog", "pg_toast"} {
		for _, sql := range []string{`DROP SCHEMA ` + s, `DROP SCHEMA ` + s + ` CASCADE`} {
			e.wantDrop(sql, "2BP01", `cannot drop schema `+s+` because it is required by the database system`, "", "")
		}
	}
	// The public schema is not pinned: it can go once it is empty.
	e.run(`DROP SCHEMA public`)
	if e.exists("pg_namespace", "nspname", "public") {
		t.Error("public was not dropped")
	}
}

func TestDropRestrictMessage(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE SCHEMA ddl_drop_s CREATE TABLE t2 (a integer CHECK (a > 0)) CREATE TABLE t1 (b text DEFAULT 'y')`)
	detail := "table ddl_drop_s.t2 depends on schema ddl_drop_s\ntable ddl_drop_s.t1 depends on schema ddl_drop_s"
	e.wantDrop(`DROP SCHEMA ddl_drop_s`, "2BP01", `cannot drop schema ddl_drop_s because other objects depend on it`, detail, cascadeHint)
	e.wantDrop(`DROP SCHEMA ddl_drop_s RESTRICT`, "2BP01", `cannot drop schema ddl_drop_s because other objects depend on it`, detail, cascadeHint)
	// The statement dropped nothing.
	if !e.exists("pg_namespace", "nspname", "ddl_drop_s") || e.scalar(`SELECT count(*) FROM pg_class WHERE relname IN ('t1', 't2')`) != "2" {
		t.Error("a refused DROP SCHEMA deleted something")
	}

	// Several targets: the message cannot name one.
	e.run(`CREATE SCHEMA ddl_drop_s2`)
	e.run(`CREATE SCHEMA ddl_drop_s3 CREATE TABLE t (a integer)`)
	e.wantDrop(`DROP SCHEMA ddl_drop_s2, ddl_drop_s3`, "2BP01", `cannot drop desired object(s) because other objects depend on them`,
		"table ddl_drop_s3.t depends on schema ddl_drop_s3", cascadeHint)

	// A relation on the search path is not qualified.
	e.run(`CREATE TABLE ddl_drop_vis (a integer)`)
	e.run(`CREATE SCHEMA ddl_drop_s4 CREATE TABLE ddl_drop_vis (a integer)`)
	e.wantDrop(`DROP SCHEMA ddl_drop_s4`, "2BP01", `cannot drop schema ddl_drop_s4 because other objects depend on it`,
		"table ddl_drop_s4.ddl_drop_vis depends on schema ddl_drop_s4", cascadeHint)
	e.setPath("ddl_drop_s4", "public")
	e.wantDrop(`DROP SCHEMA ddl_drop_s4`, "2BP01", `cannot drop schema ddl_drop_s4 because other objects depend on it`,
		"table ddl_drop_vis depends on schema ddl_drop_s4", cascadeHint)
	e.setPath()

	// Not a schema: a table with a dependent that is not part of it. The dependent is a table that
	// depends on a column of the first; it is reported as depending on the table.
	e.run(`CREATE TABLE ddl_drop_p (a integer)`)
	e.run(`CREATE TABLE ddl_drop_q (a integer)`)
	e.depends("ddl_drop_q", catalog.DepNormal, "ddl_drop_p", 1)
	e.wantDrop(`DROP TABLE ddl_drop_p`, "2BP01", `cannot drop table ddl_drop_p because other objects depend on it`,
		"table ddl_drop_q depends on table ddl_drop_p", cascadeHint)
	// Dropped together, the dependent is part of the statement and nothing is refused.
	e.run(`DROP TABLE ddl_drop_p, ddl_drop_q`)

	// More than MAX_REPORTED_DEPS (100): the client gets 100 lines and a count.
	e.run(`CREATE SCHEMA ddl_drop_m`)
	for i := 1; i <= 102; i++ {
		e.run(fmt.Sprintf(`CREATE TABLE ddl_drop_m.t%d (a integer)`, i))
	}
	_, err := e.exec(`DROP SCHEMA ddl_drop_m`)
	pe := wantErr(t, err, "2BP01", `cannot drop schema ddl_drop_m because other objects depend on it`)
	lines := strings.Split(pe.Detail, "\n")
	if len(lines) != 101 || lines[0] != "table ddl_drop_m.t1 depends on schema ddl_drop_m" || lines[99] != "table ddl_drop_m.t100 depends on schema ddl_drop_m" ||
		lines[100] != "and 2 other objects (see server log for list)" {
		t.Errorf("detail has %d lines, first %q, last %q", len(lines), lines[0], lines[len(lines)-1])
	}
	e.checkPhys()
}

// depends records that table from depends on column col of table to (the table when col is 0).
func (e *env) depends(from string, dt catalog.DepType, to string, col int32) {
	e.t.Helper()
	f, o := e.class(from), e.class(to)
	err := e.x.Tx.RecordDependencies(context.Background(), catalog.ObjectAddress{ClassID: relationRelationID, ObjectID: f.OID}, dt,
		catalog.ObjectAddress{ClassID: relationRelationID, ObjectID: o.OID, SubID: col})
	if err != nil {
		e.t.Fatal(err)
	}
}

func TestDropCascadeNotice(t *testing.T) {
	e := newEnv(t)
	cascade := func(sql string, want ...string) {
		t.Helper()
		tag, err := e.exec(sql)
		if err != nil || tag != "DROP SCHEMA" && tag != "DROP TABLE" {
			t.Fatalf("%s: %q, %v", sql, tag, err)
		}
		e.wantNotices(sql, want...)
		e.checkPhys()
	}

	// One dependent: its description is the message.
	e.run(`CREATE SCHEMA ddl_drop_s1 CREATE TABLE t (a integer)`)
	t1 := e.ids(e.namespace("ddl_drop_s1").OID, "t")
	cascade(`DROP SCHEMA ddl_drop_s1 CASCADE`, `drop cascades to table ddl_drop_s1.t`)
	e.wantCleanedUp("one dependent", t1)

	// Several: a count, and the descriptions as DETAIL.
	e.run(`CREATE SCHEMA ddl_drop_s CREATE TABLE t2 (a integer CHECK (a > 0)) CREATE TABLE t1 (b text DEFAULT 'y')`)
	nsp := e.namespace("ddl_drop_s").OID
	t2, t1 := e.ids(nsp, "t2"), e.ids(nsp, "t1")
	cascade(`DROP SCHEMA ddl_drop_s CASCADE`, "drop cascades to 2 other objects|drop cascades to table ddl_drop_s.t2\ndrop cascades to table ddl_drop_s.t1")
	e.wantCleanedUp("several dependents", t2, t1)

	// Two targets, one with a dependent.
	e.run(`CREATE SCHEMA ddl_drop_s2`)
	e.run(`CREATE SCHEMA ddl_drop_s3 CREATE TABLE t (a integer)`)
	cascade(`DROP SCHEMA ddl_drop_s2, ddl_drop_s3 CASCADE`, `drop cascades to table ddl_drop_s3.t`)

	// Twelve, in the order of creation.
	var create, detail []string
	for i := 1; i <= 12; i++ {
		create = append(create, fmt.Sprintf(" CREATE TABLE t%d (a integer)", i))
		detail = append(detail, fmt.Sprintf("drop cascades to table ddl_drop_m.t%d", i))
	}
	e.run(`CREATE SCHEMA ddl_drop_m` + strings.Join(create, ""))
	cascade(`DROP SCHEMA ddl_drop_m CASCADE`, "drop cascades to 12 other objects|"+strings.Join(detail, "\n"))

	// More than 100: the client's list stops at 100 and counts the rest; the number is the whole.
	e.run(`CREATE SCHEMA ddl_drop_b`)
	detail = nil
	for i := 1; i <= 103; i++ {
		e.run(fmt.Sprintf(`CREATE TABLE ddl_drop_b.t%d (a integer)`, i))
		if i <= 100 {
			detail = append(detail, fmt.Sprintf("drop cascades to table ddl_drop_b.t%d", i))
		}
	}
	cascade(`DROP SCHEMA ddl_drop_b CASCADE`, "drop cascades to 103 other objects|"+strings.Join(detail, "\n")+"\nand 3 other objects (see server log for list)")

	// A table and the tables that depend on it, through a normal dependency on a column: reported;
	// through an auto dependency: dropped without a word.
	e.run(`CREATE TABLE ddl_drop_p (a integer)`)
	e.run(`CREATE TABLE ddl_drop_q (a integer)`)
	e.run(`CREATE TABLE ddl_drop_r (a integer)`)
	e.depends("ddl_drop_q", catalog.DepNormal, "ddl_drop_p", 1)
	e.depends("ddl_drop_r", catalog.DepAuto, "ddl_drop_p", 0)
	cascade(`DROP TABLE ddl_drop_p CASCADE`, `drop cascades to table ddl_drop_q`)
	if e.exists("pg_class", "relname", "ddl_drop_r") || e.exists("pg_class", "relname", "ddl_drop_q") {
		t.Error("dependent tables remain")
	}
	e.run(`CREATE TABLE ddl_drop_p (a integer)`)
	e.run(`CREATE TABLE ddl_drop_r (a integer)`)
	e.depends("ddl_drop_r", catalog.DepAuto, "ddl_drop_p", 0)
	cascade(`DROP TABLE ddl_drop_p`) // RESTRICT: an auto dependent goes with it
	if e.exists("pg_class", "relname", "ddl_drop_r") {
		t.Error("the auto dependent remains")
	}
}

func TestDropSchemaCascade(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE TABLE t1 (z text)`) // a table of public with the name of one in the schema
	e.run(`CREATE SCHEMA ddl_drop_s CREATE TABLE t2 (a integer NOT NULL DEFAULT 1 CHECK (a > 0), c text CHECK (c <> '')) CREATE TABLE t1 (b text DEFAULT 'y', CONSTRAINT t1_ck CHECK (b <> 'n'))`)
	nsp := e.namespace("ddl_drop_s").OID
	t1, t2 := e.ids(nsp, "t1"), e.ids(nsp, "t2")
	pub := e.ids(2200, "t1")
	if tag, err := e.exec(`DROP SCHEMA ddl_drop_s CASCADE`); err != nil || tag != "DROP SCHEMA" {
		t.Fatalf("DROP SCHEMA CASCADE: %q, %v", tag, err)
	}
	e.notices = nil
	e.wantCleanedUp("DROP SCHEMA CASCADE", t1, t2)
	if e.namespace("ddl_drop_s") != nil {
		t.Error("the schema is still in pg_namespace")
	}
	if e.scalar(`SELECT count(*) FROM pg_depend WHERE refclassid = 2615 AND refobjid = ?`, int64(nsp)) != "0" {
		t.Error("pg_depend rows still reference the schema")
	}
	// The table of public is untouched, and so is its SQLite table.
	if e.class("t1").OID != pub.rel {
		t.Error("the table of public changed")
	}
	if n := e.scalar(`SELECT count(*) FROM sqlite_schema WHERE name = ?`, fmt.Sprintf("t%d", pub.rel)); n != "1" {
		t.Errorf("SQLite table of the public t1: %s rows, want 1", n)
	}

	// An empty schema goes without a word, and its name is free again.
	e.run(`CREATE SCHEMA ddl_drop_e`)
	e.run(`DROP SCHEMA ddl_drop_e`)
	e.run(`CREATE SCHEMA ddl_drop_e CREATE TABLE t (a integer)`)
	if len(e.notices) != 0 {
		t.Errorf("notices %v", e.notices)
	}
}

// TestDropIndexConcurrently: the checks of ExecDropStmt (utility.c:2011) and RemoveRelations
// (tablecmds.c:1560) that come before the lookup.
func TestDropIndexConcurrently(t *testing.T) {
	e := newEnv(t)
	e.wantDrop(`DROP INDEX CONCURRENTLY ddl_drop_nosuch`, "42704", `index "ddl_drop_nosuch" does not exist`, "", "")
	if _, err := e.exec(`DROP INDEX CONCURRENTLY IF EXISTS ddl_drop_nosuch`); err != nil {
		t.Fatal(err)
	}
	e.wantNotices(`DROP INDEX CONCURRENTLY IF EXISTS`, `index "ddl_drop_nosuch" does not exist, skipping`)
	e.wantDrop(`DROP INDEX CONCURRENTLY ddl_drop_a, ddl_drop_b`, "0A000", `DROP INDEX CONCURRENTLY does not support dropping multiple objects`, "", "")
	e.wantDrop(`DROP INDEX CONCURRENTLY ddl_drop_a CASCADE`, "0A000", `DROP INDEX CONCURRENTLY does not support CASCADE`, "", "")
	e.x.InBlock = true
	e.wantDrop(`DROP INDEX CONCURRENTLY ddl_drop_a`, "25001", `DROP INDEX CONCURRENTLY cannot run inside a transaction block`, "", "")
	e.x.InBlock, e.x.TopLevel = false, false
	e.wantDrop(`DROP INDEX CONCURRENTLY ddl_drop_a`, "25001", `DROP INDEX CONCURRENTLY cannot be executed from a function`, "", "")
}

// TestDropPartitionedIndexConcurrently: a partitioned index is not dropped concurrently (tablecmds.c:1685).
func TestDropPartitionedIndexConcurrently(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE TABLE ddl_dpi (a int, b int) PARTITION BY LIST (a)`)
	e.run(`CREATE TABLE ddl_dpi1 PARTITION OF ddl_dpi FOR VALUES IN (1)`)
	e.run(`CREATE INDEX ddl_dpi_i ON ddl_dpi (b)`)
	e.wantDrop(`DROP INDEX CONCURRENTLY ddl_dpi_i`, "0A000", `cannot drop partitioned index "ddl_dpi_i" concurrently`, "", "")
	if !e.exists("pg_class", "relname", "ddl_dpi_i") {
		t.Error("the index went with the error")
	}
}
