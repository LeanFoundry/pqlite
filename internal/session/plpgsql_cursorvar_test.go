package session

import (
	"strings"
	"testing"
)

// TestPLCursorVariables: bound and unbound cursor variables, with the results that PostgreSQL 18.7 gives
// (tests/golden/plpgsql/cursor_vars).
func TestPLCursorVariables(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE TABLE plc_t (id int, a text);
		INSERT INTO plc_t VALUES (1, 'x'), (2, 'y'), (3, 'z'), (4, 'w');
		CREATE FUNCTION plc_bound(lo int) RETURNS text LANGUAGE plpgsql AS $$
		DECLARE
		  c CURSOR (m int) FOR SELECT id, a FROM plc_t WHERE id >= m ORDER BY id;
		  r record; s text := coalesce(c::text, 'null') || ':';
		BEGIN
		  OPEN c(lo);
		  LOOP
		    FETCH c INTO r;
		    EXIT WHEN NOT FOUND;
		    s := s || r.id || r.a || ',';
		  END LOOP;
		  s := s || FOUND || (c IS NOT NULL);
		  CLOSE c;
		  RETURN s;
		END $$;
		CREATE FUNCTION plc_named() RETURNS text LANGUAGE plpgsql AS $$
		DECLARE
		  c CURSOR (lo int, hi int) FOR SELECT id FROM plc_t WHERE id BETWEEN lo AND hi ORDER BY id;
		  r record; s text := '';
		BEGIN
		  FOR r IN c(hi := 3, lo => 2) LOOP s := s || r.id; END LOOP;
		  FOR r IN c(1, 1) LOOP s := s || '/' || r.id; END LOOP;
		  RETURN s;
		END $$;
		CREATE FUNCTION plc_move() RETURNS text LANGUAGE plpgsql AS $$
		DECLARE c refcursor; i int; s text := '';
		BEGIN
		  OPEN c SCROLL FOR SELECT id FROM plc_t ORDER BY id;
		  FETCH LAST FROM c INTO i; s := s || i;
		  FETCH PRIOR FROM c INTO i; s := s || i;
		  FETCH FIRST FROM c INTO i; s := s || i;
		  FETCH ABSOLUTE 3 FROM c INTO i; s := s || i;
		  FETCH RELATIVE -2 FROM c INTO i; s := s || i;
		  FETCH BACKWARD FROM c INTO i; s := s || coalesce(i::text, 'n') || FOUND;
		  MOVE FORWARD 2 IN c; s := s || FOUND;
		  FETCH NEXT FROM c INTO i; s := s || i;
		  MOVE ALL FROM c; s := s || FOUND;
		  FETCH c INTO i; s := s || coalesce(i::text, 'n') || FOUND;
		  CLOSE c;
		  RETURN s;
		END $$;
		CREATE FUNCTION plc_open(name refcursor, q text) RETURNS refcursor LANGUAGE plpgsql AS $$
		BEGIN
		  OPEN name FOR EXECUTE q USING 2;
		  RETURN name;
		END $$;`)
	assertRows(t, rowsText(t, s, `SELECT plc_bound(2)`), [][]string{{"null:2y,3z,4w,falsetrue"}})
	assertRows(t, rowsText(t, s, `SELECT plc_bound(9)`), [][]string{{"null:falsetrue"}})
	assertRows(t, rowsText(t, s, `SELECT plc_named()`), [][]string{{"23/1"}})
	assertRows(t, rowsText(t, s, `SELECT plc_move()`), [][]string{{"43131nfalsetrue3truenfalse"}})

	// A refcursor goes to the client by its name, and SQL FETCH reads the cursor that the function opened.
	mustRun(t, s, `BEGIN`)
	assertRows(t, rowsText(t, s, `SELECT plc_open('plc_c1', 'SELECT id, a FROM plc_t WHERE id > $1 ORDER BY id')`), [][]string{{"plc_c1"}})
	assertRows(t, rowsText(t, s, `FETCH 1 FROM plc_c1`), [][]string{{"3", "z"}})
	assertRows(t, rowsText(t, s, `SELECT plc_open(NULL, 'SELECT $1')::text LIKE '<unnamed portal %>'`), [][]string{{"t"}})
	assertRows(t, rowsText(t, s, `FETCH ALL FROM plc_c1`), [][]string{{"4", "w"}})
	mustRun(t, s, `CLOSE plc_c1`)
	// A cursor goes with the savepoint that opened it, and with the transaction.
	mustRun(t, s, `SELECT plc_open('plc_c2', 'SELECT $1'); SAVEPOINT s1`)
	mustRun(t, s, `SELECT plc_open('plc_c3', 'SELECT $1'); ROLLBACK TO s1`)
	assertRows(t, rowsText(t, s, `FETCH plc_c2`), [][]string{{"2"}})
	_, err := run(s, `FETCH plc_c3`)
	wantErr(t, err, "34000", `cursor "plc_c3" does not exist`)
	mustRun(t, s, `ROLLBACK`)
	_, err = run(s, `FETCH plc_c2`)
	wantErr(t, err, "34000", `cursor "plc_c2" does not exist`)
}

// TestPLCursorErrors: the errors of OPEN, FETCH, MOVE and CLOSE, and those of a cursor declaration and of its arguments.
func TestPLCursorErrors(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `CREATE TABLE plce_t (id int)`)
	for _, tc := range []struct{ body, code, msg string }{
		{`c refcursor; i int; BEGIN FETCH c INTO i;`, "22004", `cursor variable "c" is null`},
		{`c refcursor; BEGIN CLOSE c;`, "22004", `cursor variable "c" is null`},
		{`c refcursor := 'nonesuch'; i int; BEGIN FETCH c INTO i;`, "34000", `cursor "nonesuch" does not exist`},
		{`c refcursor := 'nonesuch'; BEGIN MOVE c;`, "34000", `cursor "nonesuch" does not exist`},
		{`c refcursor; i int; BEGIN OPEN c FOR SELECT 1; FETCH ABSOLUTE NULL FROM c INTO i;`, "22004", `relative or absolute cursor position is null`},
		{`c refcursor; i int; BEGIN OPEN c NO SCROLL FOR SELECT 1; FETCH BACKWARD FROM c INTO i;`, "55000", `cursor can only scan forward`},
		{`c refcursor := 'plce_a'; BEGIN OPEN c FOR SELECT 1; OPEN c FOR SELECT 2;`, "42P03", `cursor "plce_a" already in use`},
		{`c refcursor; BEGIN OPEN c FOR INSERT INTO plce_t VALUES (3);`, "42P11", `cannot open INSERT query as cursor`},
		{`c refcursor; BEGIN OPEN c FOR EXECUTE 'SELECT 1; SELECT 2';`, "42P11", `cannot open multi-query plan as cursor`},
		{`c refcursor; BEGIN OPEN c FOR EXECUTE NULL;`, "22004", `query string argument of EXECUTE is null`},
		{`c CURSOR FOR SELECT 1; BEGIN c := 'plce_b'; OPEN c; OPEN c;`, "42P03", `cursor "plce_b" already in use`},
		{`c CURSOR FOR SELECT 1; BEGIN c := 'plce_c'; OPEN c; CLOSE c; CLOSE c;`, "34000", `cursor "plce_c" does not exist`},
		{`c CURSOR FOR SELECT 1; BEGIN OPEN c(1);`, "42601", `cursor "c" has no arguments`},
		{`c CURSOR (a int) FOR SELECT a; BEGIN OPEN c;`, "42601", `cursor "c" has arguments`},
		{`c CURSOR (a int, b int) FOR SELECT a; BEGIN OPEN c(1);`, "42601", `not enough arguments for cursor "c"`},
		{`c CURSOR (a int) FOR SELECT a; BEGIN OPEN c(1, 2);`, "42601", `too many arguments for cursor "c"`},
		{`c CURSOR (a int) FOR SELECT a; BEGIN OPEN c(b := 2);`, "42601", `cursor "c" has no argument named "b"`},
		{`c CURSOR (a int, b int) FOR SELECT a; BEGIN OPEN c(a := 1, a := 2);`, "42601", `value for parameter "a" of cursor "c" specified more than once`},
		{`c CURSOR FOR SELECT 1; r record; BEGIN FOR r IN c(1) LOOP END LOOP;`, "42601", `cursor "c" has no arguments`},
		{`c refcursor; r record; BEGIN FOR r IN c LOOP END LOOP;`, "42601", `cursor FOR loop must use a bound cursor variable`},
		{`c CURSOR FOR SELECT 1; a int; b int; BEGIN FOR a, b IN c LOOP END LOOP;`, "42601", `cursor FOR loop must have only one target variable`},
		{`i int; BEGIN OPEN i FOR SELECT 1;`, "42804", `variable "i" must be of type cursor or refcursor`},
		{`c refcursor; i int; BEGIN OPEN c FOR SELECT 1; FETCH ALL FROM c INTO i;`, "0A000", `FETCH statement cannot return multiple rows`},
	} {
		_, err := run(s, `DO $$ DECLARE `+tc.body+` END $$`)
		if err == nil {
			t.Errorf("%s: no error, want %s %q", tc.body, tc.code, tc.msg)
			continue
		}
		if pe := errOf(t, err); pe.Code != tc.code || pe.Message != tc.msg {
			t.Errorf("%s: error %s %q, want %s %q", tc.body, pe.Code, pe.Message, tc.code, tc.msg)
		}
	}
}

// TestPLCursorValues: the values of the columns of a cursor reach the variables as they are, and a loop over a bound cursor
// shares the cursor with its body.
func TestPLCursorValues(t *testing.T) {
	s := openWith(t, Config{SpoolDir: t.TempDir()}, nil)
	mustRun(t, s, `
		CREATE TABLE plv_t (id int, n numeric(8,2), arr int[], ts timestamp, b bool, tx text);
		INSERT INTO plv_t VALUES (1, 1.50, '{1,2}', '2020-01-02 03:04:05', true, 'a b'), (2, NULL, NULL, NULL, false, NULL);
		CREATE FUNCTION plv_vals() RETURNS text LANGUAGE plpgsql AS $$
		DECLARE c CURSOR FOR SELECT * FROM plv_t ORDER BY id; r plv_t; s text := '';
		BEGIN
		  OPEN c;
		  LOOP
		    FETCH c INTO r;
		    EXIT WHEN NOT FOUND;
		    s := s || coalesce(r.n::text, '-') || '|' || coalesce(r.arr::text, '-') || '|' || coalesce(r.ts::text, '-') || '|' || r.b || '|' || coalesce(r.tx, '-') || ';';
		  END LOOP;
		  RETURN s;
		END $$;
		CREATE FUNCTION plv_share() RETURNS text LANGUAGE plpgsql AS $$
		DECLARE c CURSOR FOR SELECT id FROM plv_t ORDER BY id; r record; i int; s text := '';
		BEGIN
		  FOR r IN c LOOP
		    s := s || r.id;
		    FETCH c INTO i;
		    s := s || coalesce(i::text, 'n');
		  END LOOP;
		  RETURN s || (c IS NULL);
		END $$;
		CREATE FUNCTION plv_returning() RETURNS text LANGUAGE plpgsql AS $$
		DECLARE c refcursor; i int; s text := '';
		BEGIN
		  OPEN c FOR INSERT INTO plv_t (id) VALUES (10), (11) RETURNING id;
		  LOOP FETCH c INTO i; EXIT WHEN NOT FOUND; s := s || i; END LOOP;
		  RETURN s;
		END $$;
		CREATE FUNCTION plv_sql(name refcursor) RETURNS text LANGUAGE plpgsql AS $$
		DECLARE i int; t text;
		BEGIN
		  FETCH LAST FROM name INTO i, t;
		  MOVE BACKWARD ALL IN name;
		  RETURN i || coalesce(t, '-');
		END $$;`)
	assertRows(t, rowsText(t, s, `SELECT plv_vals()`), [][]string{{"1.50|{1,2}|2020-01-02 03:04:05|true|a b;-|-|-|false|-;"}})
	// The body takes the second row, so that the loop sees the first only, and the variable is NULL again after it.
	assertRows(t, rowsText(t, s, `SELECT plv_share()`), [][]string{{"12true"}})
	assertRows(t, rowsText(t, s, `SELECT plv_returning()`), [][]string{{"1011"}})
	assertRows(t, rowsText(t, s, `SELECT count(*) FROM plv_t`), [][]string{{"4"}})
	mustRun(t, s, `BEGIN; DECLARE plv_c SCROLL CURSOR FOR SELECT id, tx FROM plv_t ORDER BY id`)
	assertRows(t, rowsText(t, s, `SELECT plv_sql('plv_c')`), [][]string{{"11-"}})
	assertRows(t, rowsText(t, s, `FETCH plv_c`), [][]string{{"1", "a b"}})
	mustRun(t, s, `COMMIT`)
	// A cursor of 3000 rows is read through the spool.
	mustRun(t, s, `
		CREATE FUNCTION plv_many() RETURNS bigint LANGUAGE plpgsql AS $$
		DECLARE c CURSOR FOR WITH RECURSIVE g(n) AS (SELECT 1 UNION ALL SELECT n + 1 FROM g WHERE n < 3000) SELECT n, repeat('x', 200) FROM g;
		  r record; total bigint := 0;
		BEGIN
		  FOR r IN c LOOP total := total + r.n; END LOOP;
		  RETURN total;
		END $$;`)
	assertRows(t, rowsText(t, s, `SELECT plv_many()`), [][]string{{"4501500"}})
	if got := s.retain.used; got != 0 {
		t.Errorf("%d bytes of the budget are still held", got)
	}
}

// TestPLCursorOnUtility: the query of FOR ... IN EXECUTE and OPEN ... FOR EXECUTE is one statement that returns rows
// (SPI_cursor_open_internal): an empty string is a plan of no statements, a statement that returns no rows is named, and
// one that returns rows that pqlite cannot run as a cursor is 0A000.
func TestPLCursorOnUtility(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `CREATE TABLE plu_t (a int)`)
	for _, tc := range []struct{ q, code, msg string }{
		{``, "42P11", "cannot open multi-query plan as cursor"},
		{`   `, "42P11", "cannot open multi-query plan as cursor"},
		{`-- nothing`, "42P11", "cannot open multi-query plan as cursor"},
		{`SELECT 1; SELECT 2`, "42P11", "cannot open multi-query plan as cursor"},
		{`BEGIN`, "42P11", "cannot open BEGIN query as cursor"},
		{`MOVE NEXT FROM k`, "42P11", "cannot open MOVE query as cursor"},
		{`INSERT INTO plu_t VALUES (1)`, "42P11", "cannot open INSERT query as cursor"},
		{`EXPLAIN SELECT 1`, "0A000", "EXPLAIN is not supported in pqlite yet"},
		{`FETCH 2 FROM k`, "0A000", "a cursor on FETCH is not supported in pqlite yet"},
		{`SELEC 1`, "42601", `syntax error at or near "SELEC"`},
	} {
		for _, form := range []string{
			`FOR r IN EXECUTE q LOOP NULL; END LOOP`,
			`OPEN c FOR EXECUTE q`,
		} {
			mustRun(t, s, `CREATE OR REPLACE FUNCTION plu_f(q text) RETURNS void LANGUAGE plpgsql AS $$
				DECLARE c refcursor := 'plu_c'; r record;
				BEGIN `+form+`; END $$`)
			_, err := run(s, `SELECT plu_f($q$`+tc.q+`$q$)`)
			if err == nil {
				t.Errorf("%s with %q: no error", form, tc.q)
				continue
			}
			if e := errOf(t, err); e.Code != tc.code || !strings.HasPrefix(e.Message, tc.msg) {
				t.Errorf("%s with %q: %s %q, want %s %q", form, tc.q, e.Code, e.Message, tc.code, tc.msg)
			}
		}
	}
}

// An error of the cursor that a FOR loop opens names the loop by its kind (plpgsql_stmt_typename).
func TestPLCursorForContext(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `CREATE FUNCTION plx_f() RETURNS void LANGUAGE plpgsql AS $$
		DECLARE c CURSOR FOR SELECT 1 / 0; r record;
		BEGIN
		  FOR r IN c LOOP NULL; END LOOP;
		END $$`)
	_, err := run(s, `SELECT plx_f()`)
	e := errOf(t, err)
	if want := "PL/pgSQL function plx_f() line 4 at FOR over cursor"; !strings.Contains(e.Where, want) {
		t.Errorf("context %q, want %q", e.Where, want)
	}
}

// A loop that fails leaves the cursor variable with the name that the loop gave it (exec_stmt_forc resets it only after
// the loop ended without an error), so that a loop that follows opens the cursor under that name and leaves it.
func TestPLCursorForErrorKeepsName(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `CREATE FUNCTION plk_f() RETURNS text LANGUAGE plpgsql AS $$
		DECLARE c CURSOR FOR SELECT 1; r record; s text;
		BEGIN
		  BEGIN
		    FOR r IN c LOOP RAISE EXCEPTION 'boom'; END LOOP;
		  EXCEPTION WHEN raise_exception THEN
		    s := coalesce(c::text, 'null');
		  END;
		  FOR r IN c LOOP NULL; END LOOP;
		  RETURN s || '/' || coalesce(c::text, 'null');
		END $$`)
	assertRows(t, rowsText(t, s, `SELECT plk_f()`), [][]string{{"<unnamed portal 1>/<unnamed portal 1>"}})
}

// A function reads the values of a cursor and not their text: a BINARY cursor, a float8 that the setting of
// extra_float_digits would shorten, and a column that is an anonymous record all come through, and FETCH formats the rows with the settings that
// it finds, not those of the DECLARE.
func TestPLCursorValuesAreNotText(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE FUNCTION plr_bin(name refcursor) RETURNS text LANGUAGE plpgsql AS $$
		DECLARE i int; t text;
		BEGIN FETCH name INTO i, t; RETURN i || t; END $$;
		CREATE FUNCTION plr_float() RETURNS boolean LANGUAGE plpgsql AS $$
		DECLARE c refcursor; x float8;
		BEGIN
		  SET LOCAL extra_float_digits = 0;
		  OPEN c FOR SELECT 0.1::float8 + 0.2::float8;
		  FETCH c INTO x;
		  RETURN x = 0.1::float8 + 0.2::float8;
		END $$;
		CREATE FUNCTION plr_record() RETURNS text LANGUAGE plpgsql AS $$
		DECLARE c refcursor; r record;
		BEGIN
		  OPEN c FOR SELECT ROW(1, 'a');
		  FETCH c INTO r;
		  RETURN r::text;
		END $$;
		CREATE FUNCTION plr_open() RETURNS refcursor LANGUAGE plpgsql AS $$
		DECLARE c refcursor := 'plr_c';
		BEGIN OPEN c FOR SELECT d, 0.1::float8 + 0.2::float8 AS f FROM (VALUES ('2020-03-04'::date)) v(d); RETURN c; END $$`)
	mustRun(t, s, `BEGIN; DECLARE plr_b BINARY CURSOR FOR SELECT 7, 'seven'::text`)
	assertRows(t, rowsText(t, s, `SELECT plr_bin('plr_b')`), [][]string{{"7seven"}})
	mustRun(t, s, `COMMIT`)
	assertRows(t, rowsText(t, s, `SELECT plr_float()`), [][]string{{"t"}})
	assertRows(t, rowsText(t, s, `SELECT plr_record()`), [][]string{{`("(1,a)")`}})
	// The rows are formatted at FETCH: the setting that it finds decides.
	mustRun(t, s, `BEGIN; SELECT plr_open(); SET LOCAL DateStyle = 'SQL, DMY'; SET LOCAL extra_float_digits = 0`)
	assertRows(t, rowsText(t, s, `FETCH plr_c`), [][]string{{"04/03/2020", "0.3"}})
	mustRun(t, s, `ROLLBACK`)
}

// A function that reads an enum column of a cursor gets the enum value.
func TestPLCursorEnumColumn(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `CREATE TYPE mood3 AS ENUM ('sad','ok'); CREATE TABLE te3 (m mood3); INSERT INTO te3 VALUES ('ok');
		CREATE FUNCTION pl_enum() RETURNS text LANGUAGE plpgsql AS $$
		DECLARE c CURSOR FOR SELECT m FROM te3; x mood3;
		BEGIN OPEN c; FETCH c INTO x; RETURN x::text || (x = 'ok'); END $$`)
	assertRows(t, rowsText(t, s, `SELECT pl_enum()`), [][]string{{"oktrue"}})
}
