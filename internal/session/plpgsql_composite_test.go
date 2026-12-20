package session

import "testing"

// TestPLComposite: variables of a composite type and of a table row type, their fields, and array elements as targets of
// an assignment or of INTO. The results are those of PostgreSQL 18.7.
func TestPLComposite(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE TYPE plc_p AS (a int, b text);
		CREATE TABLE plc_t (id int, name text);
		INSERT INTO plc_t VALUES (1, 'x');
		CREATE FUNCTION plc_null() RETURNS text LANGUAGE plpgsql AS $$
		DECLARE c plc_p; s text;
		BEGIN
		  s := coalesce(c.a::text, 'n') || ',' || (c IS NULL)::text;
		  c.b := 'q';
		  RETURN s || ',' || c::text || ',' || (c IS NULL)::text;
		END $$;
		CREATE FUNCTION plc_arr() RETURNS text LANGUAGE plpgsql AS $$
		DECLARE a int[]; s text;
		BEGIN
		  a[3] := 5;
		  s := a::text;
		  a[0] := 1;
		  s := s || ' ' || a::text;
		  a[3] := 7;
		  a[6] := 8;
		  RETURN s || ' ' || a::text;
		END $$;
		CREATE FUNCTION plc_fl() RETURNS text LANGUAGE plpgsql AS $$
		DECLARE a float8[]; BEGIN a[2] := 3; a[1] := 1.5; RETURN a::text; END $$;
		CREATE FUNCTION plc_nest() RETURNS text LANGUAGE plpgsql AS $$
		DECLARE a plc_p[]; s text;
		BEGIN
		  a[2].b := 'x';
		  s := a::text;
		  a[1] := ROW(1, 'o');
		  a[1].a := 9;
		  RETURN s || ' ' || a::text || ' ' || a[1].a || a[2].b;
		END $$;
		CREATE FUNCTION plc_into() RETURNS text LANGUAGE plpgsql AS $$
		DECLARE c plc_p; d plc_p; r plc_t%ROWTYPE; s text := '';
		BEGIN
		  SELECT 5, 'five' INTO c;
		  s := c::text;
		  SELECT name, id INTO c.b, c.a FROM plc_t;
		  s := s || ' ' || c::text;
		  SELECT * INTO r FROM plc_t;
		  s := s || ' ' || r::text;
		  SELECT 1 WHERE false INTO d;
		  s := s || ' ' || (d IS NULL)::text;
		  FOR c IN SELECT id, name FROM plc_t LOOP s := s || ' ' || c.a || c.b; END LOOP;
		  c := ROW(7, 'seven');
		  s := s || ' ' || c::text;
		  c := (8, 'eight')::plc_p;
		  RETURN s || ' ' || c::text;
		END $$;
		CREATE FUNCTION plc_rec() RETURNS text LANGUAGE plpgsql AS $$
		DECLARE r record; s text;
		BEGIN
		  SELECT * INTO r FROM plc_t;
		  r.name := 'z';
		  s := r.name || r.id;
		  RETURN s || ' ' || to_jsonb(r)::text || ' ' || r::text;
		END $$;
		CREATE FUNCTION plc_arg(c plc_p) RETURNS text LANGUAGE plpgsql AS $$
		BEGIN c.a := c.a + 1; RETURN c::text || c.b; END $$;
	`)
	for _, c := range []struct{ sql, want string }{
		{`SELECT plc_null()`, "n,true,(,q),false"},
		{`SELECT plc_arr()`, "[3:3]={5} [0:3]={1,NULL,NULL,5} [0:6]={1,NULL,NULL,7,NULL,NULL,8}"},
		{`SELECT plc_fl()`, "{1.5,3}"},
		{`SELECT plc_nest()`, `[2:2]={"(,x)"} {"(9,o)","(,x)"} 9x`},
		{`SELECT plc_into()`, "(5,five) (1,x) (1,x) true 1x (7,seven) (8,eight)"},
		{`SELECT plc_rec()`, `z1 {"id": 1, "name": "z"} (1,z)`},
		{`SELECT plc_arg(ROW(1, 'u')::plc_p)`, "(2,u)u"},
	} {
		assertRows(t, rowsText(t, s, c.sql), [][]string{{c.want}})
	}
}

// TestPLCompositeErrors: a target or a field that is not there.
func TestPLCompositeErrors(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE TYPE plce_p AS (a int, b text);
		CREATE FUNCTION plce_null() RETURNS text LANGUAGE plpgsql AS $$
		DECLARE a int[]; i int;
		BEGIN a[i] := 1; RETURN 'x'; END $$;
		CREATE FUNCTION plce_scalar() RETURNS int LANGUAGE plpgsql AS $$ DECLARE x int; BEGIN x[1] := 1; RETURN 1; END $$;
		CREATE FUNCTION plce_field() RETURNS int LANGUAGE plpgsql AS $$ DECLARE c plce_p; BEGIN RETURN c.nope; END $$;
		CREATE FUNCTION plce_cast() RETURNS int LANGUAGE plpgsql AS $$ DECLARE c plce_p; BEGIN c.a := 'abc'; RETURN 1; END $$;
	`)
	wantSQLErr(t, s, `SELECT plce_null()`, "2202E", "array subscript in assignment must not be null")
	wantSQLErr(t, s, `SELECT plce_scalar()`, "42804", "cannot subscript type integer because it does not support subscripting")
	wantSQLErr(t, s, `SELECT plce_field()`, "42703", `record "c" has no field "nope"`)
	wantSQLErr(t, s, `SELECT plce_cast()`, "22P02", `invalid input syntax for type integer: "abc"`)
	mustRun(t, s, `CREATE FUNCTION plce_rt() RETURNS int LANGUAGE plpgsql AS $$ DECLARE r plce_nonesuch%ROWTYPE; BEGIN RETURN 1; END $$`)
	wantSQLErr(t, s, `SELECT plce_rt()`, "42P01", `relation "plce_nonesuch" does not exist`)
}
