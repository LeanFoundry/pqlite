package session

import "testing"

// TestExecuteDynamic: EXECUTE types its USING values by their expressions, takes the first row for INTO without STRICT
// even from DML with RETURNING, leaves FOUND as it was, and refuses INTO for a command that returns no rows.
func TestExecuteDynamic(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE TABLE dx_t (id int, a text);
		CREATE FUNCTION dx_f() RETURNS text LANGUAGE plpgsql AS $$
		DECLARE n int; a1 text; f1 boolean; f2 boolean;
		BEGIN
			PERFORM 1;
			EXECUTE 'INSERT INTO dx_t VALUES ($1, $2), ($1 + 1, $3) RETURNING id, a' INTO n, a1 USING 10 + 5, 'p', NULL;
			f1 := FOUND;
			PERFORM 1 WHERE false;
			EXECUTE 'SELECT 1' INTO n;
			f2 := FOUND;
			EXECUTE 'SELECT $1::text || $2' INTO a1 USING 'a'::varchar, 1;
			RETURN n || ':' || a1 || ':' || f1 || ':' || f2;
		END $$;
		CREATE FUNCTION dx_utility() RETURNS void LANGUAGE plpgsql AS $$
		DECLARE n int;
		BEGIN EXECUTE 'CREATE TABLE dx_new (id int)' INTO n; END $$;
	`)
	assertRows(t, rowsText(t, s, `SELECT dx_f()`), [][]string{{"1:a1:true:false"}})
	assertRows(t, rowsText(t, s, `SELECT id, a FROM dx_t ORDER BY id`), [][]string{{"15", "p"}, {"16", "<NULL>"}})
	_, err := run(s, `SELECT dx_utility()`)
	wantErr(t, err, "42601", "INTO used with a command that cannot return data")
}

// TestFoundStartsFalse: FOUND is false, not NULL, until a statement sets it.
func TestFoundStartsFalse(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `CREATE FUNCTION fs_f() RETURNS text LANGUAGE plpgsql AS $$ BEGIN RETURN coalesce(FOUND::text, 'null'); END $$`)
	assertRows(t, rowsText(t, s, `SELECT fs_f()`), [][]string{{"false"}})
}

// TestExecuteDynamicInto:EXECUTE ... INTO runs the whole query and keeps its first row, a string that is not a command is
// a syntax error whether or not INTO is there, and TABLE is a query.
func TestExecuteDynamicInto(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE TABLE di_t (id int);
		INSERT INTO di_t VALUES (7), (8), (9);
		CREATE SEQUENCE di_q;
		CREATE FUNCTION di_f() RETURNS text LANGUAGE plpgsql AS $$
		DECLARE n int; c bigint;
		BEGIN
			EXECUTE 'SELECT nextval(''di_q'') FROM di_t' INTO n;
			c := currval('di_q');
			EXECUTE 'TABLE di_t' INTO n;
			RETURN c || ':' || n;
		END $$;
		CREATE FUNCTION di_syntax() RETURNS void LANGUAGE plpgsql AS $$
		DECLARE r record;
		BEGIN EXECUTE 'SELEC 1' INTO r; END $$;
		CREATE FUNCTION di_strict() RETURNS text LANGUAGE plpgsql AS $$
		DECLARE n int;
		BEGIN EXECUTE 'SELECT id FROM di_t' INTO STRICT n; RETURN n::text; END $$;
	`)
	assertRows(t, rowsText(t, s, `SELECT di_f()`), [][]string{{"3:7"}})
	_, err := run(s, `SELECT di_syntax()`)
	pe := wantErr(t, err, "42601", `syntax error at or near "SELEC"`)
	if pe.InternalQuery != "SELEC 1" || pe.InternalPosition != 1 {
		t.Errorf("QUERY %q at %d, want \"SELEC 1\" at 1", pe.InternalQuery, pe.InternalPosition)
	}
	_, err = run(s, `SELECT di_strict()`)
	wantErr(t, err, "P0003", "query returned more than one row")
}
