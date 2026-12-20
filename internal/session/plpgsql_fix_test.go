package session

import "testing"

// TestPLSpoolInsertConstraint: an INSERT whose source calls a PL/pgSQL function fails with the error that PostgreSQL
// gives, with the constraint, and a PL/pgSQL EXCEPTION block can catch it, whether the statement is the INSERT, or a
// modifying WITH inside the function.
func TestPLSpoolInsertConstraint(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE TABLE plx_t (id int PRIMARY KEY, note text);
		CREATE TABLE plx_src (n int);
		INSERT INTO plx_src VALUES (5), (1), (7);
		INSERT INTO plx_t VALUES (1, 'x');
		CREATE FUNCTION plx_id(x int) RETURNS int LANGUAGE plpgsql AS $$ BEGIN RETURN x; END $$;
	`)
	_, err := run(s, `INSERT INTO plx_t SELECT plx_id(n), 'y' FROM plx_src`)
	pe := wantErr(t, err, "23505", `duplicate key value violates unique constraint "plx_t_pkey"`)
	if pe.Detail != "Key (id)=(1) already exists." || pe.Constraint != "plx_t_pkey" || pe.Table != "plx_t" {
		t.Errorf("detail %q, constraint %q, table %q", pe.Detail, pe.Constraint, pe.Table)
	}
	assertRows(t, rowsText(t, s, `SELECT id FROM plx_t ORDER BY id`), [][]string{{"1"}})

	for _, body := range []string{
		`INSERT INTO plx_t SELECT plx_id(1), 'z'`,
		`WITH i AS (INSERT INTO plx_t VALUES (1, 'w') RETURNING id) SELECT id INTO v FROM i`,
	} {
		c := mustRun(t, s, `DO $$ DECLARE v int; BEGIN `+body+`; EXCEPTION WHEN unique_violation THEN RAISE NOTICE 'caught'; END $$`)
		if len(c.notices) != 1 || c.notices[0].Message != "caught" {
			t.Errorf("%s: notices %v", body, c.notices)
		}
	}
}

// TestPLScope: the parameters are a namespace of their own, labelled with the function name; a block has a namespace
// of its own; a default sees only the declarations before it. The expected values are PostgreSQL 18's.
func TestPLScope(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE FUNCTION pls_a(x int) RETURNS int LANGUAGE plpgsql AS $$ DECLARE x int := x * 10; BEGIN RETURN x + pls_a.x; END $$;
		CREATE FUNCTION pls_b(x int) RETURNS int LANGUAGE plpgsql AS $$ DECLARE y int := x; x int := 5; BEGIN RETURN y*100 + x; END $$;
		CREATE FUNCTION pls_c(x int) RETURNS int LANGUAGE plpgsql AS $$ <<b>> DECLARE x int := 3; BEGIN RETURN b.x * 100 + pls_c.x; END $$;
		CREATE FUNCTION pls_d(x int) RETURNS int LANGUAGE plpgsql AS $$ BEGIN IF x > 0 THEN EXIT pls_d; END IF; RETURN 7; END $$;
		CREATE FUNCTION pls_e(x int) RETURNS int LANGUAGE plpgsql AS $$ <<b>> BEGIN RETURN b.x; END $$;
	`)
	for q, want := range map[string]string{"pls_a(2)": "22", "pls_b(2)": "205", "pls_c(9)": "309", "pls_d(0)": "7"} {
		assertRows(t, rowsText(t, s, `SELECT `+q), [][]string{{want}})
	}
	_, err := run(s, `SELECT pls_d(1)`)
	wantErr(t, err, "2F005", "control reached end of function without RETURN")
	_, err = run(s, `SELECT pls_e(1)`)
	wantErr(t, err, "42P01", `missing FROM-clause entry for table "b"`)
	c := mustRun(t, s, `DO $$ DECLARE x int := 1; BEGIN DECLARE x int := x + 1; BEGIN RAISE NOTICE '%', x; END; END $$`)
	if len(c.notices) != 1 || c.notices[0].Message != "2" {
		t.Errorf("notices %v", c.notices)
	}
}

// TestPLConditionAllCodes: a handler for a condition name that two SQLSTATEs share catches both.
func TestPLConditionAllCodes(t *testing.T) {
	s := open(t, nil)
	for _, raise := range []string{"'22001'", "'01004'"} {
		c := mustRun(t, s, `DO $$ BEGIN RAISE EXCEPTION 'x' USING ERRCODE = `+raise+`; EXCEPTION WHEN string_data_right_truncation THEN RAISE NOTICE 'caught'; END $$`)
		if len(c.notices) != 1 || c.notices[0].Message != "caught" {
			t.Errorf("%s: notices %v", raise, c.notices)
		}
	}
	c := mustRun(t, s, `DO $$ DECLARE v varchar(2); BEGIN v := 'abc'; EXCEPTION WHEN string_data_right_truncation THEN RAISE NOTICE '%', SQLSTATE; END $$`)
	if len(c.notices) != 1 || c.notices[0].Message != "22001" {
		t.Errorf("notices %v", c.notices)
	}
}
