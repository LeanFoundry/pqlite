package ddl

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// conList is "name/type" of every constraint of the table, sorted.
func (e *env) conList(table string) []string {
	e.t.Helper()
	var out []string
	for k, c := range e.constraints(e.class(table).OID) {
		out = append(out, k+"/"+string(c.Type))
	}
	slices.Sort(out)
	return out
}

// TestNotNullNoInheritPrimaryKey is section 17 of alter_constraint.sql: a PRIMARY KEY column cannot have
// a NO INHERIT not-null constraint.
func TestNotNullNoInheritPrimaryKey(t *testing.T) {
	e := newEnv(t)
	e.fails(`CREATE TABLE ddl_acn_x (a integer PRIMARY KEY NOT NULL NO INHERIT)`, "42601",
		`conflicting NO INHERIT declarations for not-null constraints on column "a"`)
}

// TestAlterAddConstraint is the ADD CONSTRAINT part of alter_constraint.sql on empty tables.
func TestAlterAddConstraint(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE TABLE ddl_acn_p (id integer, name text, code varchar(10))`)
	e.run(`CREATE TABLE ddl_acn_c (pid integer, note text, qty smallint)`)
	e.run(`ALTER TABLE ddl_acn_p ADD PRIMARY KEY (id)`)
	e.run(`ALTER TABLE ddl_acn_p ADD CONSTRAINT ddl_acn_name_uq UNIQUE (name)`)
	e.run(`ALTER TABLE ddl_acn_p ADD CHECK (length(code) > 1)`)
	e.run(`ALTER TABLE ddl_acn_c ADD CONSTRAINT ddl_acn_fk FOREIGN KEY (pid) REFERENCES ddl_acn_p ON DELETE CASCADE`)
	e.run(`ALTER TABLE ddl_acn_c ADD CONSTRAINT ddl_acn_qty CHECK (qty >= 0), ADD UNIQUE (pid, note)`)

	if got, want := e.conList("ddl_acn_p"), []string{"ddl_acn_name_uq/u", "ddl_acn_p_code_check/c", "ddl_acn_p_id_not_null/n", "ddl_acn_p_pkey/p"}; !slices.Equal(got, want) {
		t.Errorf("constraints of ddl_acn_p %v, want %v", got, want)
	}
	if got, want := e.conList("ddl_acn_c"), []string{"ddl_acn_c_pid_note_key/u", "ddl_acn_fk/f", "ddl_acn_qty/c"}; !slices.Equal(got, want) {
		t.Errorf("constraints of ddl_acn_c %v, want %v", got, want)
	}
	// The primary key made id NOT NULL.
	if got := e.rows(`SELECT attname, attnotnull FROM pg_attribute WHERE attrelid = ? AND attnum > 0 ORDER BY attnum`, int64(e.class("ddl_acn_p").OID)); fmt.Sprint(got) != "[[id 1] [name 0] [code 0]]" {
		t.Errorf("pg_attribute %v", got)
	}
	p, c := e.class("ddl_acn_p"), e.class("ddl_acn_c")
	if p.Checks != 1 || c.Checks != 1 || !p.HasIndex || !c.HasIndex {
		t.Errorf("relchecks %d %d, relhasindex %v %v", p.Checks, c.Checks, p.HasIndex, c.HasIndex)
	}
	fk := e.constraints(c.OID)["ddl_acn_fk"]
	pk := e.constraints(p.OID)["ddl_acn_p_pkey"]
	if fk.IndID != pk.IndID || fk.DelType != 'c' || fk.FRelID != p.OID {
		t.Errorf("foreign key %+v, primary key index %d", fk, pk.IndID)
	}
	// The unique index and the CHECK are in SQLite.
	if got := e.rows(`SELECT count(*) FROM sqlite_schema WHERE type = 'index' AND tbl_name = ?`, e.phys("ddl_acn_p")); got[0][0] != "2" {
		t.Errorf("indexes of ddl_acn_p in SQLite: %v", got)
	}

	// Errors.
	e.fails(`ALTER TABLE ddl_acn_p ADD PRIMARY KEY (name)`, "42P16", `multiple primary keys for table "ddl_acn_p" are not allowed`)
	e.fails(`ALTER TABLE ddl_acn_p ADD CONSTRAINT ddl_acn_name_uq UNIQUE (code)`, "42P07", `relation "ddl_acn_name_uq" already exists`)
	e.fails(`ALTER TABLE ddl_acn_p ADD CONSTRAINT ddl_acn_p_pkey CHECK (id > 0)`, "42710", `constraint "ddl_acn_p_pkey" for relation "ddl_acn_p" already exists`)
	e.fails(`ALTER TABLE ddl_acn_p ADD UNIQUE (nosuch)`, "42703", `column "nosuch" named in key does not exist`)
	e.fails(`ALTER TABLE ddl_acn_p ADD CHECK (nosuch > 0)`, "42703", `column "nosuch" does not exist`)
	e.fails(`ALTER TABLE ddl_acn_p ADD CHECK (id > (SELECT 1))`, "0A000", `cannot use subquery in check constraint`)
	pe := e.fails(`ALTER TABLE ddl_acn_c ADD FOREIGN KEY (note) REFERENCES ddl_acn_p`, "42804", `foreign key constraint "ddl_acn_c_note_fkey" cannot be implemented`)
	if want := `Key columns "note" of the referencing table and "id" of the referenced table are of incompatible types: text and integer.`; pe.Detail != want {
		t.Errorf("detail %q, want %q", pe.Detail, want)
	}
	e.fails(`ALTER TABLE ddl_acn_c ADD FOREIGN KEY (pid) REFERENCES ddl_acn_p (code)`, "42830", `there is no unique constraint matching given keys for referenced table "ddl_acn_p"`)
	e.fails(`ALTER TABLE ddl_acn_c ADD FOREIGN KEY (pid) REFERENCES ddl_acn_nosuch`, "42P01", `relation "ddl_acn_nosuch" does not exist`)
	e.fails(`ALTER TABLE ddl_acn_c ADD FOREIGN KEY (pid) REFERENCES ddl_acn_p NOT VALID`, "0A000", `this form of the statement is not supported in pqlite yet`)

	// SQLite runs a CHECK on UPDATE only when the UPDATE sets a column the CHECK reads, so one that reads
	// no column would never be checked again.
	e.fails(`ALTER TABLE ddl_acn_c ADD CONSTRAINT ddl_acn_nc CHECK (false) NOT VALID`, "0A000", `NOT VALID check constraints that read no column are not supported in pqlite yet`)
	// NOT VALID: the constraint is there, not validated, and SQLite still checks new rows.
	e.run(`ALTER TABLE ddl_acn_c ADD CONSTRAINT ddl_acn_nv CHECK (qty < 100) NOT VALID`)
	nv := e.constraints(c.OID)["ddl_acn_nv"]
	if nv.Validated || !nv.Enforced {
		t.Errorf("NOT VALID constraint %+v", nv)
	}
	if !strings.Contains(e.rows(`SELECT sql FROM sqlite_schema WHERE name = ?`, e.phys("ddl_acn_c"))[0][0], fmt.Sprintf("k%d", nv.OID)) {
		t.Errorf("the NOT VALID CHECK is not in the SQLite table")
	}
	e.run(`ALTER TABLE ddl_acn_c VALIDATE CONSTRAINT ddl_acn_qty`)
	e.run(`ALTER TABLE ddl_acn_c VALIDATE CONSTRAINT ddl_acn_nv`)
	if !e.constraints(c.OID)["ddl_acn_nv"].Validated {
		t.Errorf("ddl_acn_nv is not validated")
	}
	e.fails(`ALTER TABLE ddl_acn_c VALIDATE CONSTRAINT nosuch`, "42704", `constraint "nosuch" of relation "ddl_acn_c" does not exist`)
	e.fails(`ALTER TABLE ddl_acn_c VALIDATE CONSTRAINT ddl_acn_c_pid_note_key`, "42809", `cannot validate constraint "ddl_acn_c_pid_note_key" of relation "ddl_acn_c"`)
	if got := e.scalar(`SELECT count(*) FROM pg_constraint con JOIN pg_class c ON c.oid = con.conrelid WHERE c.relname LIKE 'ddl_acn%'`); got != "8" {
		t.Errorf("constraints %s, want 8", got)
	}

	// NOT NULL by name, and ADD COLUMN with the index and foreign key forms.
	e.run(`ALTER TABLE ddl_acn_p ADD CONSTRAINT ddl_acn_nn NOT NULL name`)
	if got := e.rows(`SELECT attnotnull FROM pg_attribute WHERE attrelid = ? AND attname = 'name'`, int64(p.OID)); got[0][0] != "1" {
		t.Errorf("attnotnull of name %v", got)
	}
	e.run(`ALTER TABLE ddl_acn_c ADD COLUMN u integer UNIQUE, ADD COLUMN r integer REFERENCES ddl_acn_p`)
	if got, want := e.conList("ddl_acn_c"), []string{"ddl_acn_c_pid_note_key/u", "ddl_acn_c_r_fkey/f", "ddl_acn_c_u_key/u", "ddl_acn_fk/f", "ddl_acn_nv/c", "ddl_acn_qty/c"}; !slices.Equal(got, want) {
		t.Errorf("constraints of ddl_acn_c %v, want %v", got, want)
	}
	e.run(`ALTER TABLE ddl_acn_c ADD COLUMN k integer PRIMARY KEY`)
	if got := e.rows(`SELECT attnotnull FROM pg_attribute WHERE attrelid = ? AND attname = 'k'`, int64(c.OID)); got[0][0] != "1" {
		t.Errorf("attnotnull of the primary key column %v", got)
	}
}

// TestAlterAddConstraintRows is data_alter_constraint.sql up to ALTER COLUMN TYPE: the rows are
// there before the constraints are.
func TestAlterAddConstraintRows(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE TABLE ddl_dac_p (id integer, name text, n text)`)
	e.insertRows("ddl_dac_p", "c1, c2, c3", "(1, 'a', '10')", "(2, 'b', '20')", "(3, 'b', NULL)")
	e.run(`CREATE TABLE ddl_dac_c (pid integer, q integer)`)
	e.insertRows("ddl_dac_c", "c1, c2", "(1, 5)", "(4, -1)")

	pe := e.fails(`ALTER TABLE ddl_dac_p ADD UNIQUE (name)`, "23505", `could not create unique index "ddl_dac_p_name_key"`)
	if pe.Detail != "Key (name)=(b) is duplicated." {
		t.Errorf("detail %q", pe.Detail)
	}
	e.fails(`ALTER TABLE ddl_dac_p ADD CONSTRAINT ddl_dac_n_nn NOT NULL n`, "23502", `column "n" of relation "ddl_dac_p" contains null values`)
	e.run(`ALTER TABLE ddl_dac_p ADD PRIMARY KEY (id)`)
	e.fails(`ALTER TABLE ddl_dac_c ADD CHECK (q > 0)`, "23514", `check constraint "ddl_dac_c_q_check" of relation "ddl_dac_c" is violated by some row`)
	pe = e.fails(`ALTER TABLE ddl_dac_c ADD FOREIGN KEY (pid) REFERENCES ddl_dac_p`, "23503", `insert or update on table "ddl_dac_c" violates foreign key constraint "ddl_dac_c_pid_fkey"`)
	if pe.Detail != `Key (pid)=(4) is not present in table "ddl_dac_p".` {
		t.Errorf("detail %q", pe.Detail)
	}
	// NULLS NOT DISTINCT makes the NULL keys duplicates.
	e.insertRows("ddl_dac_p", "c1, c2, c3", "(4, NULL, NULL)", "(5, NULL, NULL)")
	pe = e.fails(`ALTER TABLE ddl_dac_p ADD CONSTRAINT ddl_dac_u2 UNIQUE NULLS NOT DISTINCT (n)`, "23505", `could not create unique index "ddl_dac_u2"`)
	if pe.Detail != "Key (n)=(null) is duplicated." {
		t.Errorf("detail %q", pe.Detail)
	}
	e.fails(`ALTER TABLE ddl_dac_p ADD CONSTRAINT ddl_dac_self FOREIGN KEY (n) REFERENCES ddl_dac_p (id)`, "42804", `foreign key constraint "ddl_dac_self" cannot be implemented`)

	// ddl_dac_c has the row (4, -1) that the NOT VALID check does not accept, which CheckPhys reports, so
	// the statements until it is gone do not use e.run and e.fails.
	if _, err := e.exec(`ALTER TABLE ddl_dac_c ADD CONSTRAINT ddl_dac_nv CHECK (q > 0) NOT VALID`); err != nil {
		t.Fatal(err)
	}
	_, err := e.x.Conn.Exec(context.Background(), `INSERT INTO `+e.phys("ddl_dac_c")+` (c1, c2) VALUES (1, 0)`)
	wantCode(t, err, "23514")
	e.settle()
	_, err = e.exec(`ALTER TABLE ddl_dac_c VALIDATE CONSTRAINT ddl_dac_nv`)
	wantErr(t, err, "23514", `check constraint "ddl_dac_nv" of relation "ddl_dac_c" is violated by some row`)
	e.end("ROLLBACK")
	e.begin()
	if _, err := e.x.Conn.Exec(context.Background(), `DELETE FROM `+e.phys("ddl_dac_c")+` WHERE c2 <= 0`); err != nil {
		t.Fatal(err)
	}
	e.run(`ALTER TABLE ddl_dac_c VALIDATE CONSTRAINT ddl_dac_nv`)
	if got := e.rows(`SELECT conname, convalidated FROM pg_constraint WHERE conrelid = ?`, int64(e.class("ddl_dac_c").OID)); fmt.Sprint(got) != "[[ddl_dac_nv 1]]" {
		t.Errorf("pg_constraint %v", got)
	}
	e.run(`ALTER TABLE ddl_dac_c ADD FOREIGN KEY (pid) REFERENCES ddl_dac_p`)
	if _, err := e.x.Conn.Exec(context.Background(), `INSERT INTO `+e.phys("ddl_dac_c")+` (c1, c2) VALUES (9, 1)`); err == nil {
		t.Errorf("insert of a row that breaks the foreign key worked")
	} else {
		wantCode(t, err, "23503")
	}
}

// TestAlterDropConstraint is the DROP CONSTRAINT and NOT NULL parts of alter_constraint.sql.
func TestAlterDropConstraint(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE TABLE ddl_acn_p (id integer, name text, code varchar(10))`)
	e.run(`CREATE TABLE ddl_acn_c (pid integer, note text, qty smallint)`)
	e.run(`ALTER TABLE ddl_acn_p ADD PRIMARY KEY (id), ADD CONSTRAINT ddl_acn_name_uq UNIQUE (name), ADD CHECK (length(code) > 1)`)
	e.run(`ALTER TABLE ddl_acn_c ADD CONSTRAINT ddl_acn_fk FOREIGN KEY (pid) REFERENCES ddl_acn_p ON DELETE CASCADE`)
	e.run(`ALTER TABLE ddl_acn_c ADD CONSTRAINT ddl_acn_qty CHECK (qty >= 0), ADD UNIQUE (pid, note)`)

	pe := e.fails(`ALTER TABLE ddl_acn_p DROP CONSTRAINT ddl_acn_p_pkey`, "2BP01", `cannot drop constraint ddl_acn_p_pkey on table ddl_acn_p because other objects depend on it`)
	if pe.Detail != "constraint ddl_acn_fk on table ddl_acn_c depends on index ddl_acn_p_pkey" || pe.Hint != "Use DROP ... CASCADE to drop the dependent objects too." {
		t.Errorf("detail %q hint %q", pe.Detail, pe.Hint)
	}
	e.run(`ALTER TABLE ddl_acn_p DROP CONSTRAINT ddl_acn_p_pkey CASCADE`)
	if got := e.lastNotice(); got != "NOTICE: drop cascades to constraint ddl_acn_fk on table ddl_acn_c" {
		t.Errorf("notice %q", got)
	}
	if got, want := e.conList("ddl_acn_p"), []string{"ddl_acn_name_uq/u", "ddl_acn_p_code_check/c", "ddl_acn_p_id_not_null/n"}; !slices.Equal(got, want) {
		t.Errorf("constraints of ddl_acn_p %v, want %v", got, want)
	}
	if got := e.scalar(`SELECT count(*) FROM pg_class WHERE relname = 'ddl_acn_p_pkey'`); got != "0" {
		t.Errorf("the primary key index is still there")
	}
	e.run(`ALTER TABLE ddl_acn_c DROP CONSTRAINT ddl_acn_qty, DROP CONSTRAINT ddl_acn_c_pid_note_key`)
	e.fails(`ALTER TABLE ddl_acn_c DROP CONSTRAINT nosuch`, "42704", `constraint "nosuch" of relation "ddl_acn_c" does not exist`)
	e.run(`ALTER TABLE ddl_acn_c DROP CONSTRAINT IF EXISTS nosuch`)
	if got := e.lastNotice(); got != `NOTICE: constraint "nosuch" of relation "ddl_acn_c" does not exist, skipping` {
		t.Errorf("notice %q", got)
	}
	e.run(`ALTER TABLE ddl_acn_p DROP CONSTRAINT ddl_acn_p_code_check`)
	if p, c := e.class("ddl_acn_p"), e.class("ddl_acn_c"); p.Checks != 0 || c.Checks != 0 {
		t.Errorf("relchecks %d %d", p.Checks, c.Checks)
	}
	if got := e.rows(`SELECT attnotnull FROM pg_attribute WHERE attrelid = ? AND attname = 'id'`, int64(e.class("ddl_acn_p").OID)); got[0][0] != "1" {
		t.Errorf("attnotnull of id %v", got)
	}

	e.run(`ALTER TABLE ddl_acn_p ADD CONSTRAINT ddl_acn_nn NOT NULL name`)
	e.run(`ALTER TABLE ddl_acn_p DROP CONSTRAINT ddl_acn_nn`)
	if got := e.rows(`SELECT attnotnull FROM pg_attribute WHERE attrelid = ? AND attname = 'name'`, int64(e.class("ddl_acn_p").OID)); got[0][0] != "0" {
		t.Errorf("attnotnull of name %v", got)
	}
	// The not-null constraint of a primary key column stays while the key is there.
	e.run(`ALTER TABLE ddl_acn_p ADD PRIMARY KEY (id)`)
	e.fails(`ALTER TABLE ddl_acn_p DROP CONSTRAINT ddl_acn_p_id_not_null`, "42P16", `column "id" is in a primary key`)
}

// TestAlterColumnType is the ALTER COLUMN TYPE part of alter_constraint.sql and data_alter_constraint.sql.
func TestAlterColumnType(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE TABLE ddl_acn_p (id integer, name text, code varchar(10))`)
	e.run(`CREATE TABLE ddl_acn_c (pid integer, note text, qty smallint)`)
	e.run(`ALTER TABLE ddl_acn_p ADD PRIMARY KEY (id), ADD CONSTRAINT ddl_acn_name_uq UNIQUE (name)`)
	e.run(`CREATE INDEX ddl_acn_p_lower ON ddl_acn_p (lower(name))`)
	e.run(`ALTER TABLE ddl_acn_c ADD CONSTRAINT ddl_acn_nv CHECK (qty < 100) NOT VALID`)
	e.run(`ALTER TABLE ddl_acn_p ALTER COLUMN id TYPE bigint`)
	e.run(`ALTER TABLE ddl_acn_p ALTER code TYPE varchar(20), ALTER name SET DATA TYPE varchar(50)`)
	e.run(`ALTER TABLE ddl_acn_c ALTER COLUMN qty TYPE integer USING qty::integer`)
	e.run(`ALTER TABLE ddl_acn_c ALTER COLUMN note TYPE integer USING length(note)`)
	var got []string
	for _, r := range e.rows(`SELECT c.relname, a.attname, t.typname, a.atttypmod FROM pg_attribute a JOIN pg_class c ON c.oid = a.attrelid JOIN pg_type t ON t.oid = a.atttypid WHERE c.relname IN ('ddl_acn_p', 'ddl_acn_c') AND a.attnum > 0 AND NOT a.attisdropped ORDER BY 1, a.attnum`) {
		got = append(got, strings.Join(r, "/"))
	}
	if want := "[ddl_acn_c/pid/int4/-1 ddl_acn_c/note/int4/-1 ddl_acn_c/qty/int4/-1 ddl_acn_p/id/int8/-1 ddl_acn_p/name/varchar/54 ddl_acn_p/code/varchar/24]"; fmt.Sprint(got) != want {
		t.Errorf("columns\n got  %v\n want %s", got, want)
	}
	if got := e.rows(`SELECT ci.relname, i.indisprimary, i.indisunique FROM pg_index i JOIN pg_class ci ON ci.oid = i.indexrelid WHERE i.indrelid = ? ORDER BY 1`, int64(e.class("ddl_acn_p").OID)); fmt.Sprint(got) != "[[ddl_acn_name_uq 0 1] [ddl_acn_p_lower 0 0] [ddl_acn_p_pkey 1 1]]" {
		t.Errorf("indexes %v", got)
	}
	// The indexes are in SQLite again, and CheckPhys has compared them with the catalog.
	if got := e.scalar(`SELECT count(*) FROM sqlite_schema WHERE type = 'index' AND tbl_name = ?`, e.phys("ddl_acn_p")); got != "3" {
		t.Errorf("indexes in SQLite: %s", got)
	}

	pe := e.fails(`ALTER TABLE ddl_acn_p ALTER COLUMN name TYPE integer`, "42804", `column "name" cannot be cast automatically to type integer`)
	if pe.Hint != `You might need to specify "USING name::integer".` {
		t.Errorf("hint %q", pe.Hint)
	}
	pe = e.fails(`ALTER TABLE ddl_acn_p ALTER COLUMN name TYPE ddl_acn_nosuch_type`, "42704", `type "ddl_acn_nosuch_type" does not exist`)
	if pe.Position != 46 {
		t.Errorf("position %d, want 46", pe.Position)
	}
	e.fails(`ALTER TABLE ddl_acn_p ALTER COLUMN nosuch TYPE integer`, "42703", `column "nosuch" of relation "ddl_acn_p" does not exist`)
	pe = e.fails(`ALTER TABLE ddl_acn_p ALTER COLUMN ctid TYPE integer`, "0A000", `cannot alter system column "ctid"`)
	if pe.Position != 36 {
		t.Errorf("position %d, want 36", pe.Position)
	}
	pe = e.fails(`ALTER TABLE ddl_acn_c ALTER COLUMN qty TYPE integer USING nosuch`, "42703", `column "nosuch" does not exist`)
	if pe.Position != 59 {
		t.Errorf("position %d, want 59", pe.Position)
	}
	e.fails(`ALTER TABLE ddl_acn_p ALTER COLUMN name TYPE text, ALTER COLUMN name TYPE varchar`, "0A000", `cannot alter type of column "name" twice`)
	// Twice is refused only if the first has changed the type or its modifier (tablecmds.c:15431): a change to the type that the
	// column has is none.
	e.fails(`ALTER TABLE ddl_acn_p ALTER COLUMN name TYPE text, ALTER COLUMN name TYPE text`, "0A000", `cannot alter type of column "name" twice`)
	e.run(`CREATE TABLE ddl_acn_tw (a integer, b varchar(5), c integer)`)
	e.insertRows("ddl_acn_tw", "c1, c2, c3", "(1, 'ab', 3)", "(2, 'cd', 4)")
	e.run(`ALTER TABLE ddl_acn_tw ALTER a TYPE integer, ALTER a TYPE bigint`)
	e.run(`ALTER TABLE ddl_acn_tw ALTER b TYPE varchar(5), ALTER b TYPE text`)
	e.fails(`ALTER TABLE ddl_acn_tw ALTER c TYPE bigint, ALTER c TYPE integer`, "0A000", `cannot alter type of column "c" twice`)
	e.fails(`ALTER TABLE ddl_acn_tw ALTER c TYPE bigint, ALTER c TYPE bigint`, "0A000", `cannot alter type of column "c" twice`)
	e.fails(`ALTER TABLE ddl_acn_tw ALTER b TYPE varchar(6), ALTER b TYPE varchar(7)`, "0A000", `cannot alter type of column "b" twice`)
	if got := fmt.Sprint(e.rows(`SELECT c1, c2, c3 FROM ` + e.phys("ddl_acn_tw") + ` ORDER BY c1`)); got != "[[1 ab 3] [2 cd 4]]" {
		t.Errorf("rows %s", got)
	}
	if got := e.scalar(`SELECT group_concat(atttypid) FROM pg_attribute WHERE attrelid = ? AND attnum > 0`, int64(e.class("ddl_acn_tw").OID)); got != "20,25,23" {
		t.Errorf("types %s", got)
	}
	e.run(`DROP TABLE ddl_acn_tw`)
	// A CHECK is analyzed again over the new type, which has no operator for the constant.
	e.fails(`ALTER TABLE ddl_acn_c ALTER COLUMN qty TYPE text USING qty::text`, "42883", `operator does not exist: text < integer`)

	e.run(`CREATE VIEW ddl_acn_v AS SELECT id, name FROM ddl_acn_p`)
	pe = e.fails(`ALTER TABLE ddl_acn_p ALTER COLUMN name TYPE text`, "0A000", `cannot alter type of a column used by a view or rule`)
	if pe.Detail != `rule _RETURN on view ddl_acn_v depends on column "name"` {
		t.Errorf("detail %q", pe.Detail)
	}
	e.run(`DROP VIEW ddl_acn_v`)
	e.run(`ALTER TABLE ddl_acn_p ALTER COLUMN name TYPE text`)

	// A default goes with the column.
	e.run(`ALTER TABLE ddl_acn_c ALTER COLUMN qty SET DEFAULT 5`)
	e.run(`ALTER TABLE ddl_acn_c ALTER COLUMN qty TYPE bigint`)
	if got := e.rows(`SELECT atthasdef FROM pg_attribute WHERE attrelid = ? AND attname = 'qty'`, int64(e.class("ddl_acn_c").OID)); got[0][0] != "1" {
		t.Errorf("atthasdef %v", got)
	}
	if got := e.scalar(`SELECT count(*) FROM pg_attrdef WHERE adrelid = ?`, int64(e.class("ddl_acn_c").OID)); got != "1" {
		t.Errorf("pg_attrdef rows %s", got)
	}
	e.fails(`ALTER TABLE ddl_acn_c ALTER COLUMN qty TYPE integer USING qty::text`, "42804", `result of USING clause for column "qty" cannot be cast automatically to type integer`)
}

// TestAlterColumnTypeRows is the second half of data_alter_constraint.sql: the rows are converted, and the
// unique index and the foreign key work on them.
func TestAlterColumnTypeRows(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE TABLE ddl_dac_p (id integer, name text, n text)`)
	e.insertRows("ddl_dac_p", "c1, c2, c3", "(1, 'a', '10')", "(2, 'b', '20')", "(3, 'b', NULL)")
	e.run(`ALTER TABLE ddl_dac_p ADD PRIMARY KEY (id)`)
	e.run(`CREATE TABLE ddl_dac_c (pid integer REFERENCES ddl_dac_p, q integer)`)
	e.insertRows("ddl_dac_c", "c1, c2", "(1, 5)")

	e.fails(`ALTER TABLE ddl_dac_p ALTER COLUMN n TYPE integer`, "42804", `column "n" cannot be cast automatically to type integer`)
	e.run(`ALTER TABLE ddl_dac_p ALTER COLUMN n TYPE integer USING n::integer`)
	if got := e.rows(`SELECT c1, c3, typeof(c3) FROM ` + e.phys("ddl_dac_p") + ` ORDER BY c1`); fmt.Sprint(got) != "[[1 10 integer] [2 20 integer] [3 <nil> null]]" {
		t.Errorf("rows %v", got)
	}
	// A cast that fails stops the statement.
	e.run(`ALTER TABLE ddl_dac_p ALTER COLUMN name TYPE varchar(1) USING substr(name, 1, 1)`)
	if got := e.rows(`SELECT c2 FROM ` + e.phys("ddl_dac_p") + ` ORDER BY c1`); fmt.Sprint(got) != "[[a] [b] [b]]" {
		t.Errorf("rows %v", got)
	}
	e.fails(`ALTER TABLE ddl_dac_p ALTER COLUMN n TYPE integer USING n / 0`, "22012", `division by zero`)
	e.fails(`ALTER TABLE ddl_dac_p ALTER COLUMN name TYPE varchar(1) USING name || 'xx'`, "22001", `value too long for type character varying(1)`)

	// The column of a foreign key cannot change its type yet, so the key goes first (D9).
	e.fails(`ALTER TABLE ddl_dac_p ALTER COLUMN id TYPE bigint`, "0A000", `ALTER COLUMN TYPE of a column of a foreign key is not supported in pqlite yet`)
	e.fails(`ALTER TABLE ddl_dac_c ALTER COLUMN pid TYPE bigint`, "0A000", `ALTER COLUMN TYPE of a column of a foreign key is not supported in pqlite yet`)
	e.run(`ALTER TABLE ddl_dac_c DROP CONSTRAINT ddl_dac_c_pid_fkey`)
	e.run(`ALTER TABLE ddl_dac_p ALTER COLUMN id TYPE bigint`)
	if got := e.rows(`SELECT c1, typeof(c1) FROM ` + e.phys("ddl_dac_p") + ` ORDER BY c1`); fmt.Sprint(got) != "[[1 integer] [2 integer] [3 integer]]" {
		t.Errorf("rows %v", got)
	}
	if _, err := e.x.Conn.Exec(context.Background(), `INSERT INTO `+e.phys("ddl_dac_p")+` (c1, c2, c3) VALUES (1, 'z', 0)`); err == nil {
		t.Errorf("duplicate key after ALTER COLUMN TYPE worked")
	} else {
		wantCode(t, err, "23505")
	}
	e.insertRows("ddl_dac_p", "c1, c2, c3", "(4, 'd', 4)")
}

// TestAlterColumnTypeExpressions: a CHECK constraint or index expression keeps the expression it has, over
// the old type, if the new type gives the same answers: the same type with another typmod, a type that is
// binary coercible both ways, or any type if the column is only an operand of a comparison that SQLite makes
// on the stored values and the types compare alike. Otherwise it is analyzed again over the new type, which
// may fail as PostgreSQL does.
func TestAlterColumnTypeExpressions(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE TABLE ddl_ex1 (a int CHECK (a + 1 > 0))`)
	e.run(`ALTER TABLE ddl_ex1 ALTER COLUMN a TYPE bigint`)
	e.run(`CREATE TABLE ddl_ex2 (a int CHECK (abs(a) < 100))`)
	e.run(`ALTER TABLE ddl_ex2 ALTER COLUMN a TYPE bigint`)
	e.run(`CREATE TABLE ddl_ex3 (a int CHECK (a % 2 = 0))`)
	e.fails(`ALTER TABLE ddl_ex3 ALTER COLUMN a TYPE float8`, "42883", `operator does not exist: double precision % integer`)
	e.run(`CREATE TABLE ddl_ex4 (a int)`)
	e.run(`CREATE INDEX ddl_ex4_i ON ddl_ex4 ((a + 1))`)
	e.run(`ALTER TABLE ddl_ex4 ALTER COLUMN a TYPE bigint`)
	e.run(`CREATE TABLE ddl_ex5 (b char(3) CHECK (b = 'ab'))`)
	e.run(`ALTER TABLE ddl_ex5 ALTER COLUMN b TYPE text`)
	e.run(`CREATE TABLE ddl_ex6 (a int)`)
	e.run(`CREATE INDEX ddl_ex6_i ON ddl_ex6 (a) WHERE a % 2 = 0`)
	e.run(`ALTER TABLE ddl_ex6 ALTER COLUMN a TYPE bigint`)

	// What may change: a comparison of stored values, a typmod, and text with varchar.
	e.run(`CREATE TABLE ddl_ex7 (a int CHECK (a > 0), b varchar(5) CHECK (length(b) > 1), c text, d int2)`)
	e.run(`CREATE INDEX ddl_ex7_i ON ddl_ex7 (lower(c))`)
	e.run(`CREATE INDEX ddl_ex7_j ON ddl_ex7 (a) WHERE a > 5`)
	e.run(`ALTER TABLE ddl_ex7 ALTER COLUMN a TYPE bigint, ALTER COLUMN b TYPE varchar(9), ALTER COLUMN c TYPE varchar(4), ALTER COLUMN d TYPE int`)
	e.run(`ALTER TABLE ddl_ex7 ALTER COLUMN b TYPE text`)
	e.run(`ALTER TABLE ddl_ex7 ALTER COLUMN a TYPE float8`)
}

// TestAlterColumnTypeErrors: the rows are converted with PostgreSQL's errors, a NOT VALID CHECK does not
// stop the conversion, and the other order of the checks of the statement.
func TestAlterColumnTypeErrors(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE TABLE ddl_ae (a int NOT NULL, b int CHECK (b > 0), c text)`)
	e.insertRows("ddl_ae", "c1, c2, c3", "(1, 5, 'x')", "(2, 6, 'y')")
	e.fails(`ALTER TABLE ddl_ae ALTER COLUMN a TYPE int USING NULL`, "23502", `column "a" of relation "ddl_ae" contains null values`)
	e.fails(`ALTER TABLE ddl_ae ALTER COLUMN b TYPE smallint USING b - 5`, "23514", `check constraint "ddl_ae_b_check" of relation "ddl_ae" is violated by some row`)
	e.run(`ALTER TABLE ddl_ae ALTER COLUMN b TYPE smallint USING b - 4`)
	if got := e.rows(`SELECT c2 FROM ` + e.phys("ddl_ae") + ` ORDER BY c1`); fmt.Sprint(got) != "[[1] [2]]" {
		t.Errorf("rows %v", got)
	}

	// A NOT VALID CHECK is not run again by the conversion, as in PostgreSQL.
	e.run(`CREATE TABLE ddl_nv (a int, b int)`)
	e.insertRows("ddl_nv", "c1, c2", "(-1, 1)", "(5, 2)")
	e.settle()
	if _, err := e.exec(`ALTER TABLE ddl_nv ADD CONSTRAINT ddl_nv_k CHECK (a > 0) NOT VALID`); err != nil {
		t.Fatal(err)
	}
	e.settle()
	if _, err := e.exec(`ALTER TABLE ddl_nv ALTER COLUMN a TYPE bigint USING a * 2`); err != nil {
		t.Fatal(err)
	}
	e.settle()
	if got := e.rows(`SELECT c1 FROM ` + e.phys("ddl_nv") + ` ORDER BY c2`); fmt.Sprint(got) != "[[-2] [10]]" {
		t.Errorf("rows %v", got)
	}
	if _, err := e.x.Conn.Exec(context.Background(), `DELETE FROM `+e.phys("ddl_nv")+` WHERE c1 < 0`); err != nil { // CheckPhys has no row that the CHECK refuses
		t.Fatal(err)
	}
	e.insertRows("ddl_nv", "c2", "(3)")

	// The checks come in the order of ATExecAlterColumnType: USING before any column, the default before
	// what depends on the column.
	e.run(`CREATE TABLE ddl_od (b text DEFAULT 'x')`)
	e.run(`CREATE VIEW ddl_od_v AS SELECT b FROM ddl_od`)
	e.fails(`ALTER TABLE ddl_od ALTER COLUMN b TYPE integer USING 1`, "42804", `default for column "b" cannot be cast automatically to type integer`)
	e.fails(`ALTER TABLE ddl_od ALTER COLUMN nosuch TYPE integer USING nosuch2`, "42703", `column "nosuch2" does not exist`)

	// A column that another subcommand dropped is gone.
	e.run(`CREATE TABLE ddl_da (a int, b int)`)
	e.fails(`ALTER TABLE ddl_da DROP COLUMN a, ALTER COLUMN a TYPE bigint`, "42703", `column "a" of relation "ddl_da" does not exist`)

	// COLLATE on a type that has none is placed at the clause.
	sql := `ALTER TABLE ddl_da ALTER COLUMN b TYPE integer COLLATE "C"`
	if pe := e.fails(sql, "42804", `collations are not supported by type integer`); pe.Position != strings.Index(sql, "COLLATE")+1 {
		t.Errorf("position %d, want %d", pe.Position, strings.Index(sql, "COLLATE")+1)
	}
}

// TestAlterAddNotNullExisting is AdjustNotNullInheritance (pg_constraint.c:745) for ADD CONSTRAINT: a column
// that has a not-null constraint keeps it if the new one agrees with it, and the other cases are errors.
func TestAlterAddNotNullExisting(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE TABLE ddl_nn (a int NOT NULL, b int, c int NOT NULL NO INHERIT)`)
	pe := e.fails(`ALTER TABLE ddl_nn ADD CONSTRAINT foo NOT NULL a`, "55000", `cannot create not-null constraint "foo" on column "a" of table "ddl_nn"`)
	if pe.Detail != `A not-null constraint named "ddl_nn_a_not_null" already exists for this column.` {
		t.Errorf("detail %q", pe.Detail)
	}
	pe = e.fails(`ALTER TABLE ddl_nn ADD CONSTRAINT ddl_nn_a_not_null NOT NULL a NO INHERIT`, "55000", `cannot change NO INHERIT status of NOT NULL constraint "ddl_nn_a_not_null" on relation "ddl_nn"`)
	if pe.Hint != "You might need to make the existing constraint inheritable using ALTER TABLE ... ALTER CONSTRAINT ... INHERIT." {
		t.Errorf("hint %q", pe.Hint)
	}
	e.fails(`ALTER TABLE ddl_nn ADD NOT NULL c`, "55000", `cannot change NO INHERIT status of NOT NULL constraint "ddl_nn_c_not_null" on relation "ddl_nn"`)
	e.run(`ALTER TABLE ddl_nn ADD CONSTRAINT ddl_nn_a_not_null NOT NULL a`)
	e.run(`ALTER TABLE ddl_nn ADD NOT NULL a`)
	if got := e.scalar(`SELECT count(*) FROM pg_constraint WHERE conrelid = ? AND contype = 'n'`, int64(e.class("ddl_nn").OID)); got != "2" {
		t.Errorf("not-null constraints %s, want 2", got)
	}
	e.fails(`ALTER TABLE ddl_nn ADD CONSTRAINT nn NOT NULL ctid`, "0A000", `cannot add not-null constraint on system column "ctid"`)
	e.fails(`ALTER TABLE ddl_nn ADD CONSTRAINT nn NOT NULL nosuch`, "42703", `column "nosuch" of relation "ddl_nn" does not exist`)
}

// TestAlterConstraintRollback: every form leaves nothing behind after ROLLBACK, inside the transaction
// of the golden file.
func TestAlterConstraintRollback(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE TABLE ddl_acr_p (id integer PRIMARY KEY, name text, code varchar(10))`)
	e.run(`CREATE TABLE ddl_acr_c (pid integer REFERENCES ddl_acr_p ON DELETE CASCADE, qty smallint DEFAULT 3)`)
	e.settle()
	want := e.conList("ddl_acr_c")
	typ := e.scalar(`SELECT atttypid FROM pg_attribute WHERE attrelid = ? AND attname = 'qty'`, int64(e.class("ddl_acr_c").OID))
	ddlBefore := e.scalar(`SELECT sql FROM sqlite_schema WHERE name = ?`, e.phys("ddl_acr_c"))
	e.run(`ALTER TABLE ddl_acr_c ADD CONSTRAINT ddl_acr_tx CHECK (qty > 0)`)
	e.run(`ALTER TABLE ddl_acr_c ALTER COLUMN qty TYPE integer`)
	e.run(`ALTER TABLE ddl_acr_p DROP CONSTRAINT ddl_acr_p_pkey CASCADE`)
	e.run(`ALTER TABLE ddl_acr_p ADD UNIQUE (name)`)
	e.end("ROLLBACK")
	e.begin()
	if got := e.conList("ddl_acr_c"); !slices.Equal(got, want) {
		t.Errorf("constraints %v, want %v", got, want)
	}
	if got := e.scalar(`SELECT atttypid FROM pg_attribute WHERE attrelid = ? AND attname = 'qty'`, int64(e.class("ddl_acr_c").OID)); got != typ {
		t.Errorf("type %s, want %s", got, typ)
	}
	if got := e.scalar(`SELECT sql FROM sqlite_schema WHERE name = ?`, e.phys("ddl_acr_c")); got != ddlBefore {
		t.Errorf("SQLite table\n got  %s\n want %s", got, ddlBefore)
	}
	if got := e.scalar(`SELECT count(*) FROM pg_class WHERE relname = 'ddl_acr_p_name_key'`); got != "0" {
		t.Errorf("the unique index is still there")
	}
	e.checkPhys()
}

// wantCode is wantErr for an error from SQLite, whose message is not the one of PostgreSQL.
func wantCode(t *testing.T, err error, code string) {
	t.Helper()
	var pe *pgerr.Error
	if !errors.As(err, &pe) || pe.Code != code {
		t.Fatalf("error %v, want %s", err, code)
	}
}

// cancelSession cancels the statement's context when a row calls nextval, as statement_timeout does in
// the middle of the UPDATE of ALTER COLUMN TYPE.
type cancelSession struct {
	seqSession
	cancel context.CancelFunc
}

func (s *cancelSession) NextVal(oid uint32) (int64, error) {
	s.cancel()
	return s.seqSession.NextVal(oid)
}

// TestAlterColumnTypeCancel: a statement that is cancelled while ALTER COLUMN TYPE rewrites the rows does
// not leave PRAGMA ignore_check_constraints on the writer, which every session shares.
func TestAlterColumnTypeCancel(t *testing.T) {
	e := newEnv(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	e.x.Fn.Session = &cancelSession{seqSession{next: map[uint32]int64{}}, cancel}
	e.run(`CREATE TABLE ddl_atc (a int CHECK (a > 0), v int)`)
	e.run(`CREATE SEQUENCE ddl_atc_s`)
	e.insertRows("ddl_atc", "c1, c2", "(1, 1)", "(2, 2)")
	e.settle()
	e.x.SQL = `ALTER TABLE ddl_atc ALTER v TYPE bigint USING nextval('ddl_atc_s')`
	if _, err := Exec(ctx, e.x, parseOne(t, e.x.SQL)); err == nil {
		t.Fatal("the cancelled ALTER succeeded")
	}
	if got := e.scalar(`PRAGMA ignore_check_constraints`); got != "0" {
		t.Errorf("ignore_check_constraints = %s after the cancelled ALTER, want 0", got)
	}
}

// TestAlterColumnTypeDateTime: date, time, timetz, timestamp and timestamptz are one category that
// compares alike but stores days, microseconds of the day, a blob, local and UTC microseconds, so a CHECK
// or index predicate over the old type, with its constant, is analyzed again over the new one, as
// ATPostAlterTypeCleanup does with its text.
func TestAlterColumnTypeDateTime(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE TABLE ddl_adt_d (id int, d date CHECK (d > '2020-01-01'), t time CHECK (t > '10:00'), s timestamp CHECK (s >= '2020-01-01 00:00'))`)
	e.run(`CREATE UNIQUE INDEX ddl_adt_d_i ON ddl_adt_d (id) WHERE d < '2030-01-01'`)
	e.run(`ALTER TABLE ddl_adt_d ALTER d TYPE timestamp, ALTER t TYPE timetz, ALTER s TYPE timestamptz`)
	oid := e.class("ddl_adt_d").OID
	for name, want := range map[string]string{
		"ddl_adt_d_d_check": `CHECK ((d > '2020-01-01'::date))`,
		"ddl_adt_d_t_check": `CHECK ((t > ('10:00:00'::time without time zone)::time with time zone))`,
		"ddl_adt_d_s_check": `CHECK ((s >= '2020-01-01 00:00:00'::timestamp without time zone))`,
	} {
		got, _, err := e.deparser().ConstraintDef(ctxb, e.constraints(oid)[name].OID, 0)
		if err != nil || got != want {
			t.Errorf("%s: %q, %v; want %q", name, got, err, want)
		}
	}
	ixc, _ := e.indexRow("ddl_adt_d_i")
	if got, _, err := e.deparser().IndexDef(ctxb, ixc.OID, 0, 0); err != nil || !strings.HasSuffix(got, `WHERE (d < '2030-01-01'::date)`) {
		t.Errorf("index %q, %v", got, err)
	}
	// Timestamps are microseconds from 2000-01-01: 7305 days is 2020-01-01.
	const day = 86400000000
	e.x.Conn.Data = e.x.Fn
	defer func() { e.x.Conn.Data = nil }()
	ins := func(id, d int64) error {
		_, err := e.x.Conn.Exec(ctxb, fmt.Sprintf(`INSERT INTO %s (c1, c2, c4) VALUES (%d, %d, %d)`, e.phys("ddl_adt_d"), id, d, 8000*day))
		return err
	}
	wantCode(t, ins(2, 7000*day), "23514")
	if err := ins(3, 7306*day); err != nil {
		t.Fatal(err)
	}
	if err := ins(3, 7306*day); err == nil {
		t.Fatal("a second row of the unique index with a predicate was accepted")
	} else {
		wantCode(t, err, "23505")
	}

	// The other way: the CHECK over timestamp keeps rows that are after 2020-01-01 as dates.
	e.run(`CREATE TABLE ddl_adt_s (id int, s timestamp CHECK (s > '2020-01-01'))`)
	e.insertRows("ddl_adt_s", "c1, c2", fmt.Sprintf("(1, %d)", 7306*day+5))
	e.run(`ALTER TABLE ddl_adt_s ALTER s TYPE date`)
	e.run(`ALTER TABLE ddl_adt_s ALTER s TYPE timestamptz`)

	// The check is run again over the rows, and the new predicate must be immutable.
	e.run(`CREATE TABLE ddl_adt_v (id int, s timestamp CHECK (s > '2020-01-01'))`)
	e.insertRows("ddl_adt_v", "c1, c2", fmt.Sprintf("(1, %d)", 7306*day))
	e.fails(`ALTER TABLE ddl_adt_v ALTER s TYPE date USING '2019-12-31'::date`, "23514", `check constraint "ddl_adt_v_s_check" of relation "ddl_adt_v" is violated by some row`)
	e.run(`CREATE TABLE ddl_adt_p (id int, d date)`)
	e.run(`CREATE INDEX ddl_adt_p_i ON ddl_adt_p (id) WHERE d < '2030-01-01'`)
	e.fails(`ALTER TABLE ddl_adt_p ALTER d TYPE timestamptz`, "42P17", `functions in index predicate must be marked IMMUTABLE`)
	e.run(`CREATE TABLE ddl_adt_x (id int, d date)`)
	e.run(`CREATE INDEX ddl_adt_x_i ON ddl_adt_x ((d + 1))`)
	e.fails(`ALTER TABLE ddl_adt_x ALTER d TYPE timestamp`, "42883", `operator does not exist: timestamp without time zone + integer`)
}

// TestAlterColumnTypeIndexExprType: an index expression is analyzed again over the new type, and when the type of
// the expression changes the key column of the index gets the type, the default operator class and the collation of
// the new one, as the index that ATPostAlterTypeCleanup makes again has.
func TestAlterColumnTypeIndexExprType(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE TABLE ddl_aix (id int, d date, a int, n numeric(8,2))`)
	e.run(`CREATE INDEX ddl_aix_1 ON ddl_aix ((d - date '2020-01-01'))`)
	e.run(`CREATE INDEX ddl_aix_2 ON ddl_aix ((a + 1), id)`)
	e.run(`CREATE INDEX ddl_aix_3 ON ddl_aix USING hash ((a + 1))`)
	e.run(`CREATE UNIQUE INDEX ddl_aix_4 ON ddl_aix ((a * 2)) WHERE a > 0`)
	e.run(`CREATE INDEX ddl_aix_5 ON ddl_aix ((n * 2))`)
	e.run(`ALTER TABLE ddl_aix ALTER d TYPE timestamp, ALTER a TYPE bigint, ALTER n TYPE numeric(10,3)`)
	var got []string
	for _, r := range e.rows(`SELECT c.relname, a.attnum, a.attname, t.typname, a.atttypmod, a.attlen, a.attbyval, a.attalign, a.attstorage, a.attcollation FROM pg_attribute a JOIN pg_class c ON c.oid = a.attrelid JOIN pg_type t ON t.oid = a.atttypid WHERE c.relname LIKE 'ddl_aix_%' ORDER BY 1, 2`) {
		got = append(got, strings.Join(r, "/"))
	}
	want := "[ddl_aix_1/1/expr/interval/-1/16/0/d/p/0 ddl_aix_2/1/expr/int8/-1/8/1/d/p/0 ddl_aix_2/2/id/int4/-1/4/1/i/p/0 " +
		"ddl_aix_3/1/expr/int4/-1/4/1/i/p/0 ddl_aix_4/1/expr/int8/-1/8/1/d/p/0 ddl_aix_5/1/expr/numeric/-1/-1/0/i/m/0]"
	if fmt.Sprint(got) != want {
		t.Errorf("index columns\n got  %v\n want %s", got, want)
	}
	for name, want := range map[string][]uint32{
		"ddl_aix_1": {10022}, "ddl_aix_2": {3124, 1978}, "ddl_aix_3": {10021}, "ddl_aix_4": {3124}, "ddl_aix_5": {3125},
	} {
		_, ix := e.indexRow(name)
		if !slices.Equal(ix.Class, want) {
			t.Errorf("%s: operator classes %v, want %v", name, ix.Class, want)
		}
	}
	ixc, _ := e.indexRow("ddl_aix_1")
	if def, _, err := e.deparser().IndexDef(ctxb, ixc.OID, 0, 0); err != nil || !strings.HasSuffix(def, `(((d - ('2020-01-01'::date)::timestamp without time zone)))`) {
		t.Errorf("index %q, %v", def, err)
	}
	// The index is usable: its unique expression refuses a second row.
	e.x.Conn.Data = e.x.Fn
	defer func() { e.x.Conn.Data = nil }()
	ins := func(id, a int64) error {
		_, err := e.x.Conn.Exec(ctxb, fmt.Sprintf(`INSERT INTO %s (c1, c3) VALUES (%d, %d)`, e.phys("ddl_aix"), id, a))
		return err
	}
	if err := ins(1, 5); err != nil {
		t.Fatal(err)
	}
	wantCode(t, ins(2, 5), "23505")
	// An expression over a type that has no operator for it fails, as PostgreSQL does.
	e.fails(`ALTER TABLE ddl_aix ALTER a TYPE text`, "42883", `operator does not exist: text + integer`)
}

// TestAlterRowErrorFields: the errors of a row that an ALTER TABLE finds in the way name the schema, table and
// column or constraint, as errtablecol and errtableconstraint do.
func TestAlterRowErrorFields(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE TABLE ddl_ref_p (id integer PRIMARY KEY)`)
	e.run(`CREATE TABLE ddl_ref_c (id integer, v integer, p integer, w integer NOT NULL)`)
	e.insertRows("ddl_ref_c", "c1, c2, c3, c4", "(1, NULL, 9, 1)")
	e.settle()
	for _, c := range []struct {
		sql, code, msg, column, constraint string
	}{
		{`ALTER TABLE ddl_ref_c ALTER v SET NOT NULL`, "23502", `column "v" of relation "ddl_ref_c" contains null values`, "v", ""},
		{`ALTER TABLE ddl_ref_c ALTER w TYPE bigint USING nullif(w, 1)`, "23502", `column "w" of relation "ddl_ref_c" contains null values`, "w", ""},
		{`ALTER TABLE ddl_ref_c ADD CONSTRAINT ddl_ref_ck2 CHECK (id > 5)`, "23514", `check constraint "ddl_ref_ck2" of relation "ddl_ref_c" is violated by some row`, "", "ddl_ref_ck2"},
		{`ALTER TABLE ddl_ref_c ADD CONSTRAINT ddl_ref_fk FOREIGN KEY (p) REFERENCES ddl_ref_p`, "23503", `insert or update on table "ddl_ref_c" violates foreign key constraint "ddl_ref_fk"`, "", "ddl_ref_fk"},
	} {
		pe := e.fails(c.sql, c.code, c.msg)
		if pe.Schema != "public" || pe.Table != "ddl_ref_c" || pe.Column != c.column || pe.Constraint != c.constraint {
			t.Errorf("%s: schema %q table %q column %q constraint %q", c.sql, pe.Schema, pe.Table, pe.Column, pe.Constraint)
		}
	}
}

// TestAlterColumnTypeUsingOnce: the USING expression runs once for each row, also for a NOT NULL column, whose
// null check ATRewriteTable makes on the new value.
func TestAlterColumnTypeUsingOnce(t *testing.T) {
	e := newEnv(t)
	e.x.Fn.Session = &seqSession{next: map[uint32]int64{}}
	e.run(`CREATE TABLE ddl_auo (a integer NOT NULL)`)
	e.run(`CREATE SEQUENCE ddl_auo_s`)
	e.insertRows("ddl_auo", "c1", "(0)", "(0)", "(0)")
	e.run(`ALTER TABLE ddl_auo ALTER a TYPE bigint USING nextval('ddl_auo_s')`)
	if got := fmt.Sprint(e.rows(`SELECT c1 FROM ` + e.phys("ddl_auo") + ` ORDER BY rowid`)); got != "[[1] [2] [3]]" {
		t.Errorf("rows %s, want [[1] [2] [3]]", got)
	}
}
