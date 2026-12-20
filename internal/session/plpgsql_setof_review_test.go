package session

import (
	"fmt"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// TestPLReturnQueryRollback: rows that RETURN QUERY gave inside a block that rolls back stay in the set (PostgreSQL
// 1, 2: the rows are in the tuplestore of the function, which a subtransaction does not undo).
func TestPLReturnQueryRollback(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE FUNCTION rqr_f() RETURNS SETOF int LANGUAGE plpgsql AS $$
		BEGIN
			BEGIN
				RETURN QUERY SELECT 1;
				RAISE EXCEPTION 'x';
			EXCEPTION WHEN OTHERS THEN NULL;
			END;
			RETURN QUERY SELECT 2;
		END $$;
	`)
	assertRows(t, rowsText(t, s, `SELECT * FROM rqr_f()`), [][]string{{"1"}, {"2"}})
}

// TestPLSetofMem: the rows of a set-returning function, SQL or PL/pgSQL, count against pqlite.statement_mem, and so do
// the rows of an INSERT ... RETURNING that a SQL function or a loop of a function reads.
func TestPLSetofMem(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE TABLE psm_t (s text);
		INSERT INTO psm_t VALUES (repeat('x', 100));
		CREATE FUNCTION psm_sql() RETURNS SETOF text LANGUAGE sql AS $$ SELECT s FROM psm_t $$;
		CREATE FUNCTION psm_ins() RETURNS SETOF text LANGUAGE sql AS $$ INSERT INTO psm_t SELECT s FROM psm_t RETURNING s $$;
		CREATE FUNCTION psm_pl() RETURNS SETOF text LANGUAGE plpgsql AS $$ BEGIN RETURN QUERY SELECT s FROM psm_t; END $$;
		CREATE FUNCTION psm_loop() RETURNS int LANGUAGE plpgsql AS $$
		DECLARE r record; n int := 0;
		BEGIN FOR r IN INSERT INTO psm_t SELECT s FROM psm_t RETURNING s LOOP n := n + 1; END LOOP; RETURN n; END $$;
	`)
	for range 10 {
		mustRun(t, s, "INSERT INTO psm_t SELECT s FROM psm_t")
	}
	assertRows(t, rowsText(t, s, `SELECT count(*) FROM psm_sql()`), [][]string{{"1024"}})
	mustRun(t, s, "SET pqlite.statement_mem = '64kB'")
	for _, q := range []string{`SELECT count(*) FROM psm_sql()`, `SELECT count(*) FROM psm_ins()`, `SELECT count(*) FROM psm_pl()`, `SELECT psm_loop()`} {
		_, err := run(s, q)
		wantErr(t, err, pgerr.OutOfMemory, "out of memory")
	}
	mustRun(t, s, "RESET pqlite.statement_mem")
	assertRows(t, rowsText(t, s, `SELECT count(*) FROM psm_sql()`), [][]string{{"1024"}})
}

// TestPLRecordWhole: a record variable as a whole, in a statement or a RAISE: NULL while it has no row, else its row.
func TestPLRecordWhole(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE FUNCTION prw_null() RETURNS text LANGUAGE plpgsql AS $$
		DECLARE r record;
		BEGIN RETURN (r IS NULL)::text || ',' || coalesce(to_jsonb(r)::text, 'null'); END $$;
		CREATE FUNCTION prw_notice() RETURNS int LANGUAGE plpgsql AS $$
		DECLARE r record;
		BEGIN
			SELECT 1 AS a, 'x'::text AS b INTO r;
			RAISE NOTICE '%', r;
			RAISE NOTICE '% %', r IS NULL, to_jsonb(r);
			RETURN 1;
		END $$;
	`)
	assertRows(t, rowsText(t, s, `SELECT prw_null()`), [][]string{{"true,null"}})
	c := mustRun(t, s, `SELECT prw_notice()`)
	var got []string
	for _, n := range c.notices {
		got = append(got, n.Message)
	}
	if want := `[(1,x) f {"a": 1, "b": "x"}]`; fmt.Sprint(got) != want {
		t.Errorf("notices %v, want %s", got, want)
	}
}

// TestPLOutFields: a field of the result of a function with more than one OUT parameter, by name or by star.
func TestPLOutFields(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE FUNCTION pof_o(a int, OUT b int, OUT c text) LANGUAGE plpgsql AS $$ BEGIN b := a; c := 'c' || a; END $$;
	`)
	assertRows(t, rowsText(t, s, `SELECT (pof_o(4)).c, (pof_o(5)).b`), [][]string{{"c4", "5"}})
	assertRows(t, rowsText(t, s, `SELECT (pof_o(4)).*`), [][]string{{"4", "c4"}})
	wantSQLErr(t, s, `SELECT (pof_o(4)).d`, "42703", `could not identify column "d" in record data type`)
}

// TestPLCompositeStar: v.* of a variable of a composite type is its fields, in a query of the function.
func TestPLCompositeStar(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE TYPE pcs_c AS (a int, b text);
		CREATE FUNCTION pcs_f() RETURNS SETOF pcs_c LANGUAGE plpgsql AS $$
		DECLARE r pcs_c;
		BEGIN r.a := 1; r.b := 'x'; RETURN QUERY SELECT r.*; END $$;
	`)
	assertRows(t, rowsText(t, s, `SELECT * FROM pcs_f()`), [][]string{{"1", "x"}})
}

// TestPLElementTypmod: an element assigned to an array variable takes the type modifier of the array.
func TestPLElementTypmod(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE FUNCTION pet_f(x text) RETURNS text LANGUAGE plpgsql AS $$
		DECLARE v varchar(3)[] := '{}';
		BEGIN v[2] := x; RETURN v::text; END $$;
	`)
	assertRows(t, rowsText(t, s, `SELECT pet_f('abc')`), [][]string{{"[2:2]={abc}"}})
	wantSQLErr(t, s, `SELECT pet_f('abcdef')`, "22001", "value too long for type character varying(3)")
}

// TestPLVoidFrom: a void PL/pgSQL function in FROM gives the empty string, a void SQL function NULL (PostgreSQL).
func TestPLVoidFrom(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE FUNCTION pvf_pl() RETURNS void LANGUAGE plpgsql AS $$ BEGIN NULL; END $$;
		CREATE FUNCTION pvf_sql() RETURNS void LANGUAGE sql AS $$ SELECT 1 $$;
	`)
	assertRows(t, rowsText(t, s, `SELECT f IS NULL, pvf_pl() IS NULL FROM pvf_pl() f`), [][]string{{"f", "f"}})
	assertRows(t, rowsText(t, s, `SELECT f IS NULL FROM pvf_sql() f`), [][]string{{"t"}})
}

// TestPLReadOnlyTransaction: in a READ ONLY transaction a volatile function that only reads runs, as in PostgreSQL;
// one that writes is 25006 where it writes.
func TestPLReadOnlyTransaction(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE TABLE pro_t (a int);
		INSERT INTO pro_t VALUES (1), (2);
		CREATE FUNCTION pro_sql() RETURNS bigint LANGUAGE sql VOLATILE AS $$ SELECT count(*) FROM pro_t $$;
		CREATE FUNCTION pro_pl() RETURNS bigint LANGUAGE plpgsql VOLATILE AS $$ BEGIN RETURN (SELECT count(*) FROM pro_t); END $$;
		CREATE FUNCTION pro_set() RETURNS SETOF int LANGUAGE plpgsql VOLATILE AS $$ BEGIN RETURN QUERY SELECT a FROM pro_t; END $$;
		CREATE FUNCTION pro_w() RETURNS int LANGUAGE plpgsql VOLATILE AS $$ BEGIN INSERT INTO pro_t VALUES (3); RETURN 1; END $$;
		CREATE FUNCTION pro_ws() RETURNS int LANGUAGE sql VOLATILE AS $$ INSERT INTO pro_t VALUES (3) RETURNING a $$;
		CREATE FUNCTION pro_outer() RETURNS bigint LANGUAGE plpgsql VOLATILE AS $$ BEGIN RETURN pro_pl() + pro_sql(); END $$;
		CREATE FUNCTION pro_outer_sql() RETURNS bigint LANGUAGE sql VOLATILE AS $$ SELECT pro_pl() + pro_sql() $$;
		CREATE SEQUENCE pro_s;
		CREATE FUNCTION pro_seq() RETURNS bigint LANGUAGE plpgsql VOLATILE AS $$ BEGIN RETURN pro_ns(); END $$;
		CREATE FUNCTION pro_ns() RETURNS bigint LANGUAGE sql VOLATILE AS $$ SELECT nextval('pro_s') $$;
		CREATE FUNCTION pro_outer_w() RETURNS bigint LANGUAGE plpgsql VOLATILE AS $$ BEGIN RETURN pro_w(); END $$;
	`)
	mustRun(t, s, `BEGIN READ ONLY`)
	assertRows(t, rowsText(t, s, `SELECT pro_sql(), pro_pl()`), [][]string{{"2", "2"}})
	assertRows(t, rowsText(t, s, `SELECT pro_outer(), pro_outer_sql()`), [][]string{{"4", "4"}})
	assertRows(t, rowsText(t, s, `SELECT count(*) FROM pro_set()`), [][]string{{"2"}})
	wantSQLErr(t, s, `SELECT pro_w()`, "25006", "cannot execute INSERT in a read-only transaction")
	mustRun(t, s, `ROLLBACK`)
	for _, q := range []string{`SELECT pro_outer_w()`, `SELECT pro_ws()`} {
		mustRun(t, s, `BEGIN READ ONLY`)
		wantSQLErr(t, s, q, "25006", "cannot execute INSERT in a read-only transaction")
		mustRun(t, s, `ROLLBACK`)
	}
	mustRun(t, s, `BEGIN READ ONLY`)
	wantSQLErr(t, s, `SELECT pro_seq()`, "25006", "cannot execute nextval() in a read-only transaction")
	mustRun(t, s, `ROLLBACK`)
	assertRows(t, rowsText(t, s, `SELECT count(*) FROM pro_t`), [][]string{{"2"}})
}

// TestPLUpdateFromFunction: an UPDATE or DELETE that reads a user function in FROM calls it once, and a constraint that
// the statement breaks is named as for any other statement.
func TestPLUpdateFromFunction(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE TABLE puf_t (a int PRIMARY KEY, b int CHECK (b < 10));
		INSERT INTO puf_t VALUES (1, 1), (2, 2);
		CREATE FUNCTION puf_f(n int) RETURNS SETOF int LANGUAGE plpgsql AS $$
		BEGIN RAISE NOTICE 'called %', n; RETURN QUERY SELECT n; END $$;
	`)
	c := mustRun(t, s, `UPDATE puf_t SET b = b + r FROM puf_f(1) r WHERE a = r`)
	if len(c.notices) != 1 {
		t.Errorf("UPDATE called the function %d times, want 1", len(c.notices))
	}
	c = mustRun(t, s, `DELETE FROM puf_t USING puf_f(2) r WHERE a = r`)
	if len(c.notices) != 1 {
		t.Errorf("DELETE called the function %d times, want 1", len(c.notices))
	}
	mustRun(t, s, `INSERT INTO puf_t VALUES (2, 2)`)
	_, err := run(s, `UPDATE puf_t SET a = a + 1 FROM puf_f(1) r WHERE a = r`)
	if pe := wantErr(t, err, "23505", `duplicate key value violates unique constraint "puf_t_pkey"`); pe.Detail != "Key (a)=(2) already exists." {
		t.Errorf("detail %q", pe.Detail)
	}
	_, err = run(s, `UPDATE puf_t SET b = 11 FROM puf_f(1) r WHERE a = r`)
	if pe := wantErr(t, err, "23514", `new row for relation "puf_t" violates check constraint "puf_t_b_check"`); pe.Detail != "Failing row contains (1, 11)." {
		t.Errorf("detail %q", pe.Detail)
	}
}

// TestPLFieldAssignFails: a field that an assignment fails to convert a value for keeps its value.
func TestPLFieldAssignFails(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE FUNCTION pfa_f() RETURNS text LANGUAGE plpgsql AS $$
		DECLARE r record;
		BEGIN
			SELECT 1 AS a INTO r;
			BEGIN r.a := 'abc'; EXCEPTION WHEN invalid_text_representation THEN NULL; END;
			RETURN r.a::text;
		END $$;
	`)
	assertRows(t, rowsText(t, s, `SELECT pfa_f()`), [][]string{{"1"}})
}

// TestPLParamNumbers: $n in a statement of a function is its n-th argument, OUT parameters counted.
func TestPLParamNumbers(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE FUNCTION ppn_o(OUT a int, b int) LANGUAGE plpgsql AS $$
		BEGIN a := $2 * 10; RAISE NOTICE '% %', $2, (SELECT $2 + 1); END $$;
		CREATE FUNCTION ppn_m(a int, OUT b int, c int, INOUT d int) LANGUAGE plpgsql AS $$
		BEGIN b := (SELECT $1 + $3 + $4); d := (SELECT $4 * 2); END $$;
	`)
	assertRows(t, rowsText(t, s, `SELECT ppn_o(4)`), [][]string{{"40"}})
	assertRows(t, rowsText(t, s, `SELECT * FROM ppn_m(1, 3, 5)`), [][]string{{"9", "10"}})
}

// TestPLWideFunction: the columns of a user function, OUT parameters or RETURNS TABLE, are not places of
// temp.srf_unnest, which limits the other functions in FROM.
func TestPLWideFunction(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE FUNCTION pwf_out(OUT a int, OUT b int, OUT c int, OUT d int, OUT e int) LANGUAGE plpgsql AS $$
		BEGIN a := 1; b := 2; c := 3; d := 4; e := 5; END $$;
		CREATE FUNCTION pwf_tab() RETURNS TABLE (a int, b int, c int, d int, e int) LANGUAGE plpgsql AS $$
		BEGIN RETURN QUERY SELECT 1, 2, 3, 4, 5; END $$;
	`)
	assertRows(t, rowsText(t, s, `SELECT * FROM pwf_out()`), [][]string{{"1", "2", "3", "4", "5"}})
	assertRows(t, rowsText(t, s, `SELECT e, a FROM pwf_tab()`), [][]string{{"5", "1"}})
}

// TestPLFromWrites: PostgreSQL runs the function in FROM before the statement takes its snapshot of the tables, so
// the statement does not see what the function wrote. pqlite runs it first and the statement reads the tables as they
// are after it, so a function that writes, in a statement that reads a table, is 0A000; one that does not write, or a
// statement that reads no table, is not.
func TestPLFromWrites(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE TABLE pfw_t (a int);
		INSERT INTO pfw_t VALUES (1);
		CREATE FUNCTION pfw_w() RETURNS SETOF int LANGUAGE plpgsql AS $$
		BEGIN INSERT INTO pfw_t VALUES (2); RETURN QUERY SELECT 1; END $$;
		CREATE FUNCTION pfw_r() RETURNS SETOF int LANGUAGE plpgsql AS $$
		DECLARE r record;
		BEGIN FOR r IN SELECT a FROM pfw_t LOOP RETURN QUERY SELECT r.a; END LOOP; END $$;
	`)
	wantSQLErr(t, s, `SELECT * FROM pfw_t, pfw_w()`, "0A000", "a user function in FROM that writes, in a statement that reads a table, is not supported in pqlite yet")
	assertRows(t, rowsText(t, s, `SELECT count(*) FROM pfw_t`), [][]string{{"1"}})
	assertRows(t, rowsText(t, s, `SELECT * FROM pfw_t, pfw_r()`), [][]string{{"1", "1"}})
	assertRows(t, rowsText(t, s, `SELECT * FROM pfw_w()`), [][]string{{"1"}})
	assertRows(t, rowsText(t, s, `SELECT count(*) FROM pfw_t`), [][]string{{"2"}})
}
