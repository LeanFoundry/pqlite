package session

import (
	"strings"
	"testing"
)

// TestDomainInsertUpdate: a value that becomes a value of a domain is tested by the NOT NULL and the CHECKs of the domain and of
// the domains under it, as domain_check_input does, and only then: an UPDATE of other columns does not test the rest.
func TestDomainInsertUpdate(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE DOMAIN de_pos AS integer CHECK (VALUE > 0) CHECK (VALUE < 100)")
	mustRun(t, s, "CREATE DOMAIN de_big AS de_pos NOT NULL CHECK (VALUE > 50)")
	mustRun(t, s, "CREATE DOMAIN de_txt AS text COLLATE \"C\" CHECK (length(VALUE) < 5)")
	mustRun(t, s, "CREATE TABLE de_t (a de_pos, b de_big DEFAULT 60, c de_txt)")
	mustRun(t, s, "INSERT INTO de_t VALUES (1, 70, 'abc')")
	mustRun(t, s, "INSERT INTO de_t (a) VALUES (2)")
	if got := strings.Join(rowsOf(t, s, "SELECT * FROM de_t ORDER BY a"), ";"); got != "1|70|abc;2|60|<null>" {
		t.Errorf("rows %s", got)
	}
	for _, c := range []struct{ sql, code, msg, con string }{
		{"INSERT INTO de_t VALUES (0, 70, 'a')", "23514", `value for domain de_pos violates check constraint "de_pos_check"`, "de_pos_check"},
		{"INSERT INTO de_t VALUES (100, 70, 'a')", "23514", `value for domain de_pos violates check constraint "de_pos_check1"`, "de_pos_check1"},
		{"INSERT INTO de_t VALUES (1, 70, 'abcde')", "23514", `value for domain de_txt violates check constraint "de_txt_check"`, "de_txt_check"},
		{"INSERT INTO de_t VALUES (1, 40, 'a')", "23514", `value for domain de_big violates check constraint "de_big_check"`, "de_big_check"},
		{"INSERT INTO de_t VALUES (1, 200, 'a')", "23514", `value for domain de_big violates check constraint "de_pos_check1"`, "de_pos_check1"},
		{"INSERT INTO de_t VALUES (1, NULL, 'a')", "23502", "domain de_big does not allow null values", ""},
		{"UPDATE de_t SET a = -1", "23514", `value for domain de_pos violates check constraint "de_pos_check"`, "de_pos_check"},
		{"UPDATE de_t SET b = DEFAULT, a = 0 WHERE a = 1", "23514", `value for domain de_pos violates check constraint "de_pos_check"`, "de_pos_check"},
		{"UPDATE de_t SET b = NULL", "23502", "domain de_big does not allow null values", ""},
	} {
		_, err := run(s, c.sql)
		pe := wantErr(t, err, c.code, c.msg)
		if pe != nil && (pe.Constraint != c.con || pe.DataType == "") {
			t.Errorf("%s: constraint %q, datatype %q", c.sql, pe.Constraint, pe.DataType)
		}
	}
	// A column of a NOT NULL domain that no INSERT gives and that has no default is refused: coerce_null_to_domain.
	mustRun(t, s, "CREATE TABLE de_nn (x de_big)")
	_, err := run(s, "INSERT INTO de_nn DEFAULT VALUES")
	wantErr(t, err, "23502", "domain de_big does not allow null values")
	// An UPDATE that does not touch the column does not test it.
	mustRun(t, s, "UPDATE de_t SET c = 'z' WHERE a = 1")
	if got := strings.Join(rowsOf(t, s, "SELECT c FROM de_t WHERE a = 1"), ";"); got != "z" {
		t.Errorf("c %s", got)
	}
}

// TestDomainDefault: the default of a domain is the default of a column of it that has none, over the default that the domain
// inherits; a column's own default wins.
func TestDomainDefault(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE DOMAIN dd_a AS integer DEFAULT 3")
	mustRun(t, s, "CREATE DOMAIN dd_b AS dd_a")
	mustRun(t, s, "CREATE DOMAIN dd_c AS dd_a DEFAULT 9")
	mustRun(t, s, "CREATE TABLE dd_t (a dd_a, b dd_b, c dd_c, d dd_c DEFAULT 1)")
	mustRun(t, s, "INSERT INTO dd_t DEFAULT VALUES")
	mustRun(t, s, "INSERT INTO dd_t VALUES (DEFAULT, DEFAULT, 4, DEFAULT)")
	if got := strings.Join(rowsOf(t, s, "SELECT * FROM dd_t ORDER BY c"), ";"); got != "3|3|4|1;3|3|9|1" {
		t.Errorf("rows %s", got)
	}
	mustRun(t, s, "UPDATE dd_t SET a = DEFAULT, c = DEFAULT")
	if got := strings.Join(rowsOf(t, s, "SELECT a, c FROM dd_t"), ";"); got != "3|9;3|9" {
		t.Errorf("rows %s", got)
	}
	// ADD COLUMN gives the rows that are there the default of the domain, and a NOT NULL domain without one refuses them.
	mustRun(t, s, "ALTER TABLE dd_t ADD COLUMN e dd_c")
	if got := strings.Join(rowsOf(t, s, "SELECT DISTINCT e FROM dd_t"), ";"); got != "9" {
		t.Errorf("e %s", got)
	}
	mustRun(t, s, "CREATE DOMAIN dd_nn AS integer NOT NULL")
	_, err := run(s, "ALTER TABLE dd_t ADD COLUMN f dd_nn")
	wantErr(t, err, "23502", "domain dd_nn does not allow null values")
	// A table without rows has no value to refuse.
	mustRun(t, s, "DELETE FROM dd_t")
	mustRun(t, s, "ALTER TABLE dd_t ADD COLUMN f dd_nn")
}

// TestDomainExpressions: a cast to a domain tests the value, whatever the value is: a literal, a parameter, a function argument
// or result, a variable of PL/pgSQL.
func TestDomainExpressions(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE DOMAIN dx_pos AS integer CHECK (VALUE > 0)")
	mustRun(t, s, "CREATE DOMAIN dx_nn AS integer NOT NULL")
	mustRun(t, s, "CREATE FUNCTION dx_f(x dx_pos) RETURNS dx_pos LANGUAGE sql AS 'SELECT x + 1'")
	mustRun(t, s, "CREATE FUNCTION dx_g(x integer) RETURNS dx_pos LANGUAGE sql AS 'SELECT x'")
	mustRun(t, s, "CREATE FUNCTION dx_h(x integer) RETURNS dx_pos LANGUAGE plpgsql AS $$ DECLARE v dx_pos := 1; BEGIN v := x; RETURN v; END $$")
	mustRun(t, s, "CREATE FUNCTION dx_n() RETURNS void LANGUAGE plpgsql AS $$ DECLARE v dx_nn; BEGIN NULL; END $$")
	for _, c := range []struct{ q, want string }{
		{"SELECT 5::dx_pos", "5"}, {"SELECT '7'::dx_pos", "7"}, {"SELECT CAST(NULL AS dx_pos)", "<null>"},
		{"SELECT dx_f(5)", "6"}, {"SELECT dx_g(3)", "3"}, {"SELECT dx_h(5)", "5"},
		{"SELECT 3::dx_pos + 4::dx_pos", "7"}, {"SELECT COALESCE(NULL::dx_pos, 3)", "3"},
	} {
		if got := strings.Join(rowsOf(t, s, c.q), ";"); got != c.want {
			t.Errorf("%s: %s, want %s", c.q, got, c.want)
		}
	}
	for _, c := range []struct{ sql, code, msg string }{
		{"SELECT 0::dx_pos", "23514", `value for domain dx_pos violates check constraint "dx_pos_check"`},
		{"SELECT '-1'::dx_pos", "23514", `value for domain dx_pos violates check constraint "dx_pos_check"`},
		{"SELECT 'x'::dx_pos", "22P02", `invalid input syntax for type integer: "x"`},
		{"SELECT NULL::dx_nn", "23502", "domain dx_nn does not allow null values"},
		{"SELECT dx_f(0)", "23514", `value for domain dx_pos violates check constraint "dx_pos_check"`},
		{"SELECT dx_g(-1)", "23514", `value for domain dx_pos violates check constraint "dx_pos_check"`},
		{"SELECT dx_h(0)", "23514", `value for domain dx_pos violates check constraint "dx_pos_check"`},
		{"SELECT dx_n()", "23502", "domain dx_nn does not allow null values"},
	} {
		_, err := run(s, c.sql)
		wantErr(t, err, c.code, c.msg)
	}
	// The error of a variable that starts as a NULL that its domain refuses names the line of its declaration (err_var).
	mustRun(t, s, "CREATE FUNCTION dx_k() RETURNS int LANGUAGE plpgsql AS $$\nDECLARE a int;\n  v dx_nn;\nBEGIN\nRETURN 1;\nEND $$")
	_, err := run(s, "SELECT dx_k()")
	if pe := wantErr(t, err, "23502", "domain dx_nn does not allow null values"); pe.Where != "PL/pgSQL function dx_k() line 3 during statement block local variable initialization" {
		t.Errorf("context %q", pe.Where)
	}
	// What the client is told of a domain column is its base type: 23 for integer, 1700 and typmod for numeric(10,2).
	mustRun(t, s, "CREATE DOMAIN dx_num AS numeric(10,2)")
	mustRun(t, s, "CREATE TABLE dx_t (a dx_pos, n dx_num)")
	c := mustRun(t, s, "SELECT a, n FROM dx_t")
	if got := c.sets[0].oids; len(got) != 2 || got[0] != 23 || got[1] != 1700 {
		t.Errorf("type OIDs %v, want [23 1700]", got)
	}
	// pg_input_is_valid cannot run the constraints of a domain: it says so, and answers for a domain without any.
	_, err = run(s, "SELECT pg_input_is_valid('0', 'dx_pos')")
	wantErr(t, err, "0A000", "pg_input_is_valid for a domain with constraints is not supported in pqlite yet")
	if got := strings.Join(rowsOf(t, s, "SELECT pg_input_is_valid('x', 'dx_num'), pg_input_is_valid('1.5', 'dx_num')"), ";"); got != "f|t" {
		t.Errorf("pg_input_is_valid %s", got)
	}
}

// TestDomainPrepared: a parameter of a domain type is tested when it is bound, as domain_in tests it.
func TestDomainPrepared(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE DOMAIN dp_pos AS integer NOT NULL CHECK (VALUE > 0)")
	mustRun(t, s, "PREPARE dp_p(dp_pos) AS SELECT $1 + 1")
	if got := strings.Join(rowsOf(t, s, "EXECUTE dp_p(5)"), ";"); got != "6" {
		t.Errorf("EXECUTE %s", got)
	}
	_, err := run(s, "EXECUTE dp_p(0)")
	wantErr(t, err, "23514", `value for domain dp_pos violates check constraint "dp_pos_check"`)
	_, err = run(s, "EXECUTE dp_p(NULL)")
	wantErr(t, err, "23502", "domain dp_pos does not allow null values")
}

// TestDomainCompare: a domain over numeric orders, groups and indexes as numeric does, which SQLite does not do by itself.
func TestDomainCompare(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE DOMAIN dc_num AS numeric CHECK (VALUE <> 0)")
	mustRun(t, s, "CREATE TABLE dc_t (n dc_num)")
	mustRun(t, s, "CREATE UNIQUE INDEX dc_u ON dc_t (n)")
	mustRun(t, s, "INSERT INTO dc_t VALUES (10), (9), (1.5), (-2), (100)")
	if got := strings.Join(rowsOf(t, s, "SELECT n FROM dc_t ORDER BY n"), ";"); got != "-2;1.5;9;10;100" {
		t.Errorf("order %s", got)
	}
	if got := strings.Join(rowsOf(t, s, "SELECT n, count(*) FROM dc_t GROUP BY n ORDER BY n DESC LIMIT 2"), ";"); got != "100|1;10|1" {
		t.Errorf("group %s", got)
	}
	_, err := run(s, "INSERT INTO dc_t VALUES (9.0)")
	wantErr(t, err, "23505", `duplicate key value violates unique constraint "dc_u"`)
	if got := strings.Join(rowsOf(t, s, "SELECT count(*) FROM dc_t WHERE n > 9"), ";"); got != "2" {
		t.Errorf("filter %s", got)
	}
}

// TestDomainCopy: COPY FROM tests each value that it reads into a column of a domain.
func TestDomainCopy(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE DOMAIN dcp_pos AS integer CHECK (VALUE > 0)")
	mustRun(t, s, "CREATE TABLE dcp_t (a dcp_pos, b text)")
	mustFrom(t, s, "COPY dcp_t FROM STDIN", "COPY 2", "1\tx\n2\ty\n")
	_, err := runFrom(s, "COPY dcp_t FROM STDIN", "3\tz\n0\tw\n")
	wantErr(t, err, "23514", `value for domain dcp_pos violates check constraint "dcp_pos_check"`)
	if got := strings.Join(rowsOf(t, s, "SELECT count(*) FROM dcp_t"), ";"); got != "2" {
		t.Errorf("count %s", got)
	}
}

// TestDomainArrayUnsupported: an array of a domain has no codec yet.
func TestDomainArrayUnsupported(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE DOMAIN dau_pos AS integer")
	_, err := run(s, "CREATE TABLE dau_t (x dau_pos[])")
	wantErr(t, err, "0A000", "type dau_pos[] is not supported in pqlite yet")
}
