package session

import (
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// TestDomainOfAggregate: the value that is coerced to a domain is computed where it is written, so an aggregate or a window
// function in it sees the rows of the query and not a one-row sub-select of its own.
func TestDomainOfAggregate(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE DOMAIN dv_pos AS integer CHECK (VALUE > 0)")
	mustRun(t, s, "CREATE DOMAIN dv_nn AS integer NOT NULL")
	mustRun(t, s, "CREATE TABLE dv_src (x integer, g integer)")
	mustRun(t, s, "INSERT INTO dv_src VALUES (1, 1), (2, 1), (3, 2)")
	mustRun(t, s, "CREATE FUNCTION dv_f() RETURNS dv_pos LANGUAGE sql AS 'SELECT count(*)::dv_pos FROM dv_src'")
	mustRun(t, s, "CREATE VIEW dv_v AS SELECT count(*)::dv_pos AS n FROM dv_src")
	for _, c := range []struct{ sql, want string }{
		{"SELECT count(*)::dv_pos FROM dv_src", "3"},
		{"SELECT sum(1)::dv_pos, count(*)::dv_nn FROM dv_src", "3|3"},
		{"SELECT (row_number() OVER (ORDER BY x))::dv_pos FROM dv_src ORDER BY x", "1;2;3"},
		{"SELECT (sum(x) OVER ())::dv_pos FROM dv_src ORDER BY x", "6;6;6"},
		{"SELECT g, count(*)::dv_pos FROM dv_src GROUP BY g ORDER BY g", "1|2;2|1"},
		{"SELECT dv_f()", "3"},
		{"SELECT n FROM dv_v", "3"},
		{"SELECT CASE WHEN false THEN '-1'::dv_pos ELSE 1 END", "1"},
		{"SELECT x::dv_pos FROM dv_src WHERE x > 1 ORDER BY x", "2;3"},
	} {
		if got := strings.Join(rowsOf(t, s, c.sql), ";"); got != c.want {
			t.Errorf("%s: %s, want %s", c.sql, got, c.want)
		}
	}
	mustRun(t, s, "PREPARE dv_p AS SELECT count(*)::dv_pos FROM dv_src")
	if got := strings.Join(rowsOf(t, s, "EXECUTE dv_p"), ";"); got != "3" {
		t.Errorf("EXECUTE: %s, want 3", got)
	}
	// The test still runs on the aggregate: no row, no positive count.
	_, err := run(s, "SELECT count(*)::dv_pos FROM dv_src WHERE false")
	wantErr(t, err, "23514", `value for domain dv_pos violates check constraint "dv_pos_check"`)
	// A volatile value is computed once, even with the checks of a domain.
	mustRun(t, s, "CREATE SEQUENCE dv_seq")
	if got := strings.Join(rowsOf(t, s, "SELECT nextval('dv_seq')::dv_pos, nextval('dv_seq')::dv_pos"), ";"); got != "1|2" {
		t.Errorf("nextval: %s, want 1|2", got)
	}
	// An aggregate or a window function in a value that has to be computed once is refused, not computed wrongly.
	_, err = run(s, "SELECT (count(*) + nextval('dv_seq'))::dv_pos FROM dv_src")
	wantErr(t, err, "0A000", "an aggregate or a window function in a volatile value that becomes a value of a domain is not supported in pqlite yet")
}

// TestDomainInTableExpressions: a cast to a domain works in a CHECK constraint, a generated column and an index expression, where
// no sub-select may be, and a generated column of a domain type is tested when it is written.
func TestDomainInTableExpressions(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE DOMAIN dt_pos AS integer CHECK (VALUE > 0)")
	mustRun(t, s, "CREATE TABLE dt_c (a integer, CHECK (a::dt_pos > 5))")
	mustRun(t, s, "INSERT INTO dt_c VALUES (6)")
	_, err := run(s, "INSERT INTO dt_c VALUES (5)")
	wantErr(t, err, "23514", `new row for relation "dt_c" violates check constraint "dt_c_a_check"`)
	_, err = run(s, "INSERT INTO dt_c VALUES (-5)")
	wantErr(t, err, "23514", `value for domain dt_pos violates check constraint "dt_pos_check"`)

	mustRun(t, s, "CREATE TABLE dt_g (a integer, b integer GENERATED ALWAYS AS ((a::dt_pos) * 2) STORED, g dt_pos GENERATED ALWAYS AS (a * 2) STORED)")
	mustRun(t, s, "INSERT INTO dt_g (a) VALUES (4)")
	if got := strings.Join(rowsOf(t, s, "SELECT a, b, g FROM dt_g"), ";"); got != "4|8|8" {
		t.Errorf("generated %s", got)
	}
	_, err = run(s, "INSERT INTO dt_g (a) VALUES (0)")
	wantErr(t, err, "23514", `value for domain dt_pos violates check constraint "dt_pos_check"`)

	mustRun(t, s, "CREATE TABLE dt_i (id integer, a integer)")
	mustRun(t, s, "CREATE INDEX dt_i_a ON dt_i ((a::dt_pos))")
	mustRun(t, s, "CREATE INDEX dt_i_p ON dt_i (id) WHERE id::dt_pos > 0")
	mustRun(t, s, "INSERT INTO dt_i VALUES (1, 2)")
	_, err = run(s, "INSERT INTO dt_i VALUES (2, -2)")
	wantErr(t, err, "23514", `value for domain dt_pos violates check constraint "dt_pos_check"`)
	_, err = run(s, "INSERT INTO dt_i VALUES (-2, 2)")
	wantErr(t, err, "23514", `value for domain dt_pos violates check constraint "dt_pos_check"`)
	if got := strings.Join(rowsOf(t, s, "SELECT id, a FROM dt_i"), ";"); got != "1|2" {
		t.Errorf("rows %s", got)
	}
}

// TestDomainForeignKeyActions: SQLite carries out ON UPDATE CASCADE and SET NULL and ON DELETE SET NULL itself, without the tests of
// a domain, so a foreign key whose column is of a domain that has constraints cannot have them, and a domain that a column of such
// a key has cannot get a constraint.
func TestDomainForeignKeyActions(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE DOMAIN dk_pos AS integer CHECK (VALUE > 0)")
	mustRun(t, s, "CREATE DOMAIN dk_nn AS integer NOT NULL")
	mustRun(t, s, "CREATE DOMAIN dk_plain AS integer")
	mustRun(t, s, "CREATE TABLE dk_p (id integer PRIMARY KEY)")
	for _, c := range []struct{ sql, msg string }{
		{"CREATE TABLE dk_c (r dk_pos REFERENCES dk_p ON UPDATE CASCADE)", "a foreign key action that writes a column of a domain that has constraints"},
		{"CREATE TABLE dk_c (r dk_nn REFERENCES dk_p ON DELETE SET NULL)", "a foreign key action that writes a column of a domain that has constraints"},
		{"CREATE TABLE dk_c (r dk_pos REFERENCES dk_p ON UPDATE SET NULL)", "a foreign key action that writes a column of a domain that has constraints"},
	} {
		_, err := run(s, c.sql)
		wantErr(t, err, "0A000", c.msg+" is not supported in pqlite yet")
	}
	// The actions that write nothing, and a domain without constraints, are as for a plain type.
	mustRun(t, s, "CREATE TABLE dk_c1 (r dk_pos REFERENCES dk_p ON DELETE CASCADE ON UPDATE RESTRICT)")
	mustRun(t, s, "CREATE TABLE dk_c2 (r dk_nn REFERENCES dk_p ON DELETE RESTRICT ON UPDATE NO ACTION)")
	mustRun(t, s, "CREATE TABLE dk_c3 (r dk_plain REFERENCES dk_p ON DELETE SET NULL ON UPDATE CASCADE)")
	mustRun(t, s, "CREATE TABLE dk_c4 (r integer, FOREIGN KEY (r) REFERENCES dk_p ON UPDATE CASCADE)")
	_, err := run(s, "ALTER TABLE dk_c4 ALTER COLUMN r TYPE dk_pos")
	wantErr(t, err, "0A000", "ALTER COLUMN TYPE of a column of a foreign key is not supported in pqlite yet")
	_, err = run(s, "ALTER TABLE dk_c1 ADD COLUMN q dk_pos REFERENCES dk_p ON DELETE SET NULL")
	wantErr(t, err, "0A000", "a foreign key action that writes a column of a domain that has constraints is not supported in pqlite yet")
	// A domain that gets a constraint cannot have a column of such a key.
	_, err = run(s, "ALTER DOMAIN dk_plain ADD CHECK (VALUE > 0)")
	wantErr(t, err, "0A000", "a foreign key action that writes a column of a domain that has constraints is not supported in pqlite yet")
	_, err = run(s, "ALTER DOMAIN dk_plain SET NOT NULL")
	wantErr(t, err, "0A000", "a foreign key action that writes a column of a domain that has constraints is not supported in pqlite yet")
	mustRun(t, s, "DROP TABLE dk_c3")
	mustRun(t, s, "ALTER DOMAIN dk_plain ADD CHECK (VALUE > 0)")
}

// TestDomainColumnType: a result column of a domain type is the domain for what uses the columns of a query (CREATE TABLE AS, the
// types of a PL/pgSQL assignment), and only the client is told the base type.
func TestDomainColumnType(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE DOMAIN dc_pos AS integer CHECK (VALUE > 0)")
	mustRun(t, s, "CREATE DOMAIN dc_nn AS integer NOT NULL")
	mustRun(t, s, "CREATE TABLE dc_t (a dc_pos, b dc_nn)")
	mustRun(t, s, "INSERT INTO dc_t VALUES (1, 2)")
	mustRun(t, s, "CREATE TABLE dc_ctas AS SELECT a, b FROM dc_t")
	mustRun(t, s, "SELECT a, b INTO dc_into FROM dc_t")
	for _, tbl := range []string{"dc_ctas", "dc_into"} {
		if got := strings.Join(rowsOf(t, s, "SELECT attname, atttypid::regtype FROM pg_attribute WHERE attrelid = '"+tbl+"'::regclass AND attnum > 0 ORDER BY attnum"), ";"); got != "a|dc_pos;b|dc_nn" {
			t.Errorf("%s columns %s", tbl, got)
		}
	}
	_, err := run(s, "INSERT INTO dc_ctas VALUES (-1, 1)")
	wantErr(t, err, "23514", `value for domain dc_pos violates check constraint "dc_pos_check"`)
	// A value of the domain assigned to a variable of the domain is not tested again, so that a NULL from a query with no row is kept.
	mustRun(t, s, "CREATE FUNCTION dc_f() RETURNS void LANGUAGE plpgsql AS $$ DECLARE v dc_nn := 1; BEGIN v := (SELECT b FROM dc_t WHERE false); RAISE NOTICE 'v=%', v; END $$")
	c := mustRun(t, s, "SELECT dc_f()")
	if len(c.notices) != 1 || c.notices[0].Message != "v=<NULL>" {
		t.Errorf("notices %v", c.notices)
	}
	// The client is told the base type.
	c = mustRun(t, s, "SELECT a FROM dc_t")
	if got := c.sets[0].oids; len(got) != 1 || got[0] != 23 {
		t.Errorf("type OIDs %v, want [23]", got)
	}
}

// TestDomainFieldTextInput: the text of a composite type that has a field of a domain with constraints is not read, as the domain would
// have to test the field (record_in, rowtypes.c:75, calls domain_in): it is 0A000 and not a value that breaks the domain.
func TestDomainFieldTextInput(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE DOMAIN df_pos AS integer CHECK (VALUE > 0)")
	mustRun(t, s, "CREATE DOMAIN df_plain AS integer")
	mustRun(t, s, "CREATE TYPE df_comp AS (x df_pos, y integer)")
	mustRun(t, s, "CREATE TYPE df_ok AS (x df_plain, y integer)")
	mustRun(t, s, "CREATE TABLE df_t (a df_pos, b integer)")
	const msg = "text input of a composite type that has a field of a domain with constraints is not supported in pqlite yet"
	for _, q := range []string{"SELECT '(-1,2)'::df_comp", "SELECT '(1,2)'::df_comp", "SELECT '(-1,1)'::df_t", "SELECT '{\"(-1,2)\"}'::df_comp[]"} {
		_, err := run(s, q)
		wantErr(t, err, "0A000", msg)
	}
	if got := rowsOf(t, s, "SELECT '(1,2)'::df_ok"); len(got) != 1 || got[0] != "(1,2)" {
		t.Errorf("a plain domain: %v", got)
	}
	_, err := run(s, "SELECT row(-1,2)::df_comp")
	wantErr(t, err, "23514", `value for domain df_pos violates check constraint "df_pos_check"`)
}

// TestDomainErrorFields: the SCHEMA NAME and DATATYPE NAME of a domain error are the schema and the name of the domain, as errdatatype
// (domains.c:407) gives them, whatever the search path makes of the name in the message.
func TestDomainErrorFields(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE SCHEMA de_s")
	mustRun(t, s, "CREATE DOMAIN de_s.pos AS integer CHECK (VALUE > 0)")
	mustRun(t, s, "CREATE DOMAIN de_nn AS integer NOT NULL")
	for _, c := range []struct{ sql, code, schema, name, con string }{
		{"SELECT (-1)::de_s.pos", "23514", "de_s", "pos", "pos_check"},
		{"SELECT NULL::de_nn", "23502", "public", "de_nn", ""},
	} {
		_, err := run(s, c.sql)
		pe := errOf(t, err)
		if pe.Code != c.code || pe.Schema != c.schema || pe.DataType != c.name || pe.Constraint != c.con {
			t.Errorf("%s: %s schema %q datatype %q constraint %q", c.sql, pe.Code, pe.Schema, pe.DataType, pe.Constraint)
		}
	}
}

// TestPlpgsqlErrorContext: the CONTEXT of an error in a PL/pgSQL assignment. A domain check of a simple expression is raised where the
// expression runs, outside SPI, so it has the line of the statement only; the same check of an expression that SPI runs, and an error
// of folding, come with the text of the expression (PostgreSQL 18.7).
func TestPlpgsqlErrorContext(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE DOMAIN pc_pos AS integer CHECK (VALUE > 0)")
	const at = "PL/pgSQL function inline_code_block line 4 at assignment"
	for _, c := range []struct{ body, code, where string }{
		{"DECLARE v pc_pos := 1;\nBEGIN\n v := -1; END", "23514", at},
		{"DECLARE v pc_pos := 1;\nBEGIN\n v := 0 - 1; END", "23514", at},
		{"DECLARE v pc_pos := 1;\nBEGIN\n v := (select -1); END", "23514", "PL/pgSQL assignment \"v := (select -1)\"\n" + at},
		{"DECLARE v int := 1;\nBEGIN\n v := 1/0; END", "22012", "PL/pgSQL assignment \"v := 1/0\"\n" + at},
		// A variable whose default fails names the line of its declaration, not that of the BEGIN.
		{"DECLARE\n a int := 1;\n b int := 1/0;\nBEGIN\n NULL; END", "22012", "PL/pgSQL expression \"1/0\"\nPL/pgSQL function inline_code_block line 4 during statement block local variable initialization"},
		{"DECLARE\n a int := 1;\n b int := a/0;\nBEGIN\n NULL; END", "22012", "PL/pgSQL function inline_code_block line 4 during statement block local variable initialization"},
	} {
		_, err := run(s, "DO $$\n"+c.body+" $$")
		pe := errOf(t, err)
		if pe.Code != c.code || pe.Where != c.where {
			t.Errorf("%q: %s context %q, want %s %q", c.body, pe.Code, pe.Where, c.code, c.where)
		}
	}
}

// TestDomainArrayName: an array of a domain, which pqlite does not store, is named as format_type writes it, posint[], and not as its
// type is called in pg_type, _posint, wherever the 0A000 for it is raised.
func TestDomainArrayName(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE DOMAIN da_pos AS integer CHECK (VALUE > 0)")
	mustRun(t, s, "CREATE TABLE da_t (a integer)")
	for _, q := range []string{
		"CREATE TABLE da_n (a da_pos[])",
		"ALTER TABLE da_t ADD COLUMN b da_pos[]",
		"ALTER TABLE da_t ALTER COLUMN a TYPE da_pos[] USING NULL",
		"CREATE TYPE da_c AS (a da_pos[])",
		"SELECT '{1}'::da_pos[]",
	} {
		_, err := run(s, q)
		wantErr(t, err, "0A000", "type da_pos[] is not supported in pqlite yet")
	}
}

// TestDomainAlterOtherTemp: ALTER DOMAIN ADD CONSTRAINT and SET NOT NULL, which scan the tables that have a column of the domain, refuse
// the temp table of another session, empty or not, as PostgreSQL does when the scan reaches it (bufmgr.c:662).
func TestDomainAlterOtherTemp(t *testing.T) {
	a, b := openTwo(t)
	mustRun(t, a, "CREATE DOMAIN dt_o AS integer")
	mustRun(t, a, "CREATE TEMP TABLE dt_tmp (x dt_o)")
	for _, q := range []string{"ALTER DOMAIN dt_o ADD CHECK (VALUE > 0)", "ALTER DOMAIN dt_o SET NOT NULL"} {
		_, err := run(b, q)
		wantErr(t, err, "0A000", "cannot access temporary tables of other sessions")
	}
	// NOT VALID scans nothing, and a session scans its own temp table.
	mustRun(t, b, "ALTER DOMAIN dt_o ADD CONSTRAINT dt_o_pos CHECK (VALUE > 0) NOT VALID")
	mustRun(t, a, "ALTER DOMAIN dt_o ADD CONSTRAINT dt_o_pos2 CHECK (VALUE > -1)")
}

// TestDomainValueEvaluatedOnce: the value that becomes a value of a domain is computed once however many rules the domain has, and a
// value that is a cast of a cast of a cast, to a domain, is not as long as the product of its rules.
func TestDomainValueEvaluatedOnce(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE DOMAIN de1_pos AS integer CHECK (VALUE > 0) CHECK (VALUE < 1000) CHECK (VALUE <> 77)")
	mustRun(t, s, "CREATE FUNCTION de1_noisy(x integer) RETURNS integer LANGUAGE plpgsql IMMUTABLE AS $$ BEGIN RAISE NOTICE 'noisy %', x; RETURN x; END $$")
	mustRun(t, s, "CREATE TABLE de1_t (a integer)")
	mustRun(t, s, "INSERT INTO de1_t VALUES (1), (2), (3)")
	c := mustRun(t, s, "SELECT de1_noisy(a)::de1_pos FROM de1_t")
	if len(c.notices) != 3 {
		t.Errorf("the function ran %d times for 3 rows", len(c.notices))
	}
	c = mustRun(t, s, "SELECT de1_noisy(a)::de1_pos + 1 FROM de1_t WHERE de1_noisy(a)::de1_pos > 0")
	if len(c.notices) != 6 {
		t.Errorf("the function ran %d times, want 6 (a row's value in the list and in WHERE)", len(c.notices))
	}
	// Nested casts: PostgreSQL runs 12 of them with no trouble.
	q := "a"
	for i := 0; i < 12; i++ {
		q = "(" + q + " + 1)::de1_pos"
	}
	if got := rowsOf(t, s, "SELECT "+q+" FROM de1_t ORDER BY 1"); strings.Join(got, ",") != "13,14,15" {
		t.Errorf("nested casts: %v", got)
	}
	_, err := run(s, "SELECT "+strings.Replace(q, "a + 1", "a + 74", 1)+" FROM de1_t WHERE a = 1")
	wantErr(t, err, "23514", `value for domain de1_pos violates check constraint "de1_pos_check2"`)
}

// TestDomainAlterFrozenRules: the rules of a domain are written into the SQLite text of a table's CHECK, generated column and index when
// the table is made, so ALTER DOMAIN, which changes the catalog only, is 0A000 for a domain that such an object has, or a domain over it,
// where PostgreSQL tests the new rules on the next row.
func TestDomainAlterFrozenRules(t *testing.T) {
	const msg = "ALTER DOMAIN of a domain that a CHECK constraint, a generated column or an index of a table uses is not supported in pqlite yet"
	for _, c := range []struct{ name, ddl string }{
		{"check", "CREATE TABLE fz_t (a int CHECK (a::fz_d IS NOT NULL OR a IS NULL))"},
		{"generated", "CREATE TABLE fz_t (a int, g int GENERATED ALWAYS AS ((a::fz_d) * 2) STORED)"},
		{"generated of the domain", "CREATE TABLE fz_t (a int, g fz_d GENERATED ALWAYS AS (a * 2) STORED)"},
		{"generated of a domain over it", "CREATE TABLE fz_t (a int, g fz_e GENERATED ALWAYS AS (a * 2) STORED)"},
		{"cast to a domain over it", "CREATE TABLE fz_t (a int CHECK (a::fz_e IS NOT NULL OR a IS NULL))"},
		{"index expression", "CREATE TABLE fz_t (a int); CREATE INDEX fz_i ON fz_t ((a::fz_d))"},
		{"index predicate", "CREATE TABLE fz_t (a int); CREATE INDEX fz_i ON fz_t (a) WHERE a::fz_d > 0"},
	} {
		s := open(t, nil)
		mustRun(t, s, "CREATE DOMAIN fz_d AS integer CONSTRAINT fz_c CHECK (VALUE < 1000)")
		mustRun(t, s, "CREATE DOMAIN fz_e AS fz_d")
		mustRun(t, s, c.ddl)
		for _, q := range []string{
			"ALTER DOMAIN fz_d ADD CONSTRAINT fz_pos CHECK (VALUE > 0) NOT VALID",
			"ALTER DOMAIN fz_d ADD CONSTRAINT fz_pos CHECK (VALUE > 0)",
			"ALTER DOMAIN fz_d DROP CONSTRAINT fz_c",
			"ALTER DOMAIN fz_d RENAME CONSTRAINT fz_c TO fz_c2",
			"ALTER DOMAIN fz_d SET NOT NULL",
			"ALTER DOMAIN fz_d DROP NOT NULL",
		} {
			_, err := run(s, q)
			if pe, ok := err.(*pgerr.Error); !ok || pe.Code != "0A000" || pe.Message != msg {
				t.Errorf("%s: %s: %v, want 0A000 %q", c.name, q, err, msg)
			}
		}
		// What is not frozen goes on: a default, a comment, a rename of the domain, and a domain that no such object has.
		mustRun(t, s, "COMMENT ON DOMAIN fz_d IS 'x'")
		mustRun(t, s, "ALTER DOMAIN fz_d SET DEFAULT 5")
		mustRun(t, s, "CREATE DOMAIN fz_other AS integer")
		mustRun(t, s, "ALTER DOMAIN fz_other ADD CONSTRAINT fz_pos CHECK (VALUE > 0)")
		mustRun(t, s, "DROP TABLE fz_t")
		mustRun(t, s, "ALTER DOMAIN fz_d ADD CONSTRAINT fz_pos CHECK (VALUE > 0)")
	}
	// A column of the domain and a default with a cast are not frozen: the new rule is tested.
	s := open(t, nil)
	mustRun(t, s, "CREATE DOMAIN fz_d AS integer")
	mustRun(t, s, "CREATE TABLE fz_p (a fz_d, b int DEFAULT (1::fz_d))")
	mustRun(t, s, "CREATE TABLE fz_q (b int DEFAULT (1::fz_d))")
	mustRun(t, s, "ALTER DOMAIN fz_d ADD CONSTRAINT fz_pos CHECK (VALUE > 0)")
	_, err := run(s, "INSERT INTO fz_p (a) VALUES (-1)")
	wantErr(t, err, "23514", `value for domain fz_d violates check constraint "fz_pos"`)
	mustRun(t, s, "ALTER DOMAIN fz_d ADD CONSTRAINT fz_pos2 CHECK (VALUE < 5)")
	_, err = run(s, "INSERT INTO fz_p (a) VALUES (9)")
	wantErr(t, err, "23514", `value for domain fz_d violates check constraint "fz_pos2"`)
	mustRun(t, s, "ALTER DOMAIN fz_d DROP CONSTRAINT fz_pos")
	mustRun(t, s, "INSERT INTO fz_p (a) VALUES (-1)")
	mustRun(t, s, "ALTER DOMAIN fz_d ADD CONSTRAINT fz_neg CHECK (VALUE < 0)")
	_, err = run(s, "INSERT INTO fz_q DEFAULT VALUES")
	wantErr(t, err, "23514", `value for domain fz_d violates check constraint "fz_neg"`)
}
