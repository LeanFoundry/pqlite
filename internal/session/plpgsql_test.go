package session

import "testing"

// TestPLPlanCache: the statements of a PL/pgSQL function are planned once; a second call, from the same session or
// another, finds them in the plan cache.
func TestPLPlanCache(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE TABLE plc_t (id int, val text);
		INSERT INTO plc_t VALUES (1, 'a'), (2, 'b');
		CREATE FUNCTION plc_f(k int) RETURNS text LANGUAGE plpgsql AS $$
		DECLARE r text;
		BEGIN
			SELECT val INTO r FROM plc_t WHERE id = k;
			RETURN coalesce(r, '?') || k::text;
		END $$;
	`)
	assertRows(t, rowsText(t, s, `SELECT plc_f(1)`), [][]string{{"a1"}})
	len1, hits1 := s.plans.Len(), s.plans.Hits()
	assertRows(t, rowsText(t, s, `SELECT plc_f(2)`), [][]string{{"b2"}})
	if s.plans.Len() != len1+1 { // only the plan of the call SELECT plc_f(2) itself is new
		t.Fatalf("plan cache holds %d plans after the second call, want %d", s.plans.Len(), len1+1)
	}
	if hits := s.plans.Hits() - hits1; hits < 3 {
		t.Fatalf("second call had %d plan cache hits, want the 3 plans of the function (SELECT INTO, RETURN, cast)", hits)
	}
}

// TestPLBasics: variables, FOUND, INTO, records, IF, and the errors of a statement with its CONTEXT.
func TestPLBasics(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE TABLE plb_t (id serial PRIMARY KEY, val text);
		INSERT INTO plb_t (val) VALUES ('one'), ('two');
		CREATE FUNCTION plb_upsert(k int, v text) RETURNS int LANGUAGE plpgsql AS $$
		DECLARE new_id int; r record; n numeric(5,2) := 1.234;
		BEGIN
			UPDATE plb_t SET val = v WHERE id = k;
			IF NOT FOUND THEN
				INSERT INTO plb_t (val) VALUES (v) RETURNING id INTO new_id;
				RETURN new_id;
			END IF;
			SELECT id, val INTO r FROM plb_t WHERE id = k;
			IF r.val <> v OR n <> 1.23 THEN RETURN -1; END IF;
			RETURN k;
		END $$;
	`)
	assertRows(t, rowsText(t, s, `SELECT plb_upsert(2, 'TWO'), plb_upsert(9, 'three')`), [][]string{{"2", "3"}})
	assertRows(t, rowsText(t, s, `SELECT id, val FROM plb_t ORDER BY id`), [][]string{{"1", "one"}, {"2", "TWO"}, {"3", "three"}})

	mustRun(t, s, `CREATE FUNCTION plb_div(x int) RETURNS int LANGUAGE plpgsql AS $$
		DECLARE y int;
		BEGIN
			y := 'abc';
			RETURN 1 / x;
		END $$`)
	_, err := run(s, `SELECT plb_div(0)`)
	e := wantErr(t, err, "22P02", `invalid input syntax for type integer: "abc"`)
	if e.InternalQuery != "" || e.Where != "PL/pgSQL function plb_div(integer) line 4 at assignment" {
		t.Errorf("query %q, context %q", e.InternalQuery, e.Where)
	}
}

// TestPLInsertCalls: a PL/pgSQL function in the VALUES and in the SELECT of an INSERT.
func TestPLInsertCalls(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE TABLE pli_log (n int);
		CREATE TABLE pli_dst (id int, tag text);
		CREATE FUNCTION pli_f(x int) RETURNS text LANGUAGE plpgsql AS $$
		BEGIN
			INSERT INTO pli_log VALUES (x);
			RETURN 'v' || x::text;
		END $$;
		INSERT INTO pli_dst VALUES (1, pli_f(1));
		CREATE TABLE pli_src (g int); INSERT INTO pli_src VALUES (2), (3);
		INSERT INTO pli_dst SELECT g, pli_f(g) FROM pli_src;
	`)
	assertRows(t, rowsText(t, s, `SELECT id, tag FROM pli_dst ORDER BY id`), [][]string{{"1", "v1"}, {"2", "v2"}, {"3", "v3"}})
	assertRows(t, rowsText(t, s, `SELECT n FROM pli_log ORDER BY n`), [][]string{{"1"}, {"2"}, {"3"}})

	_, err := run(s, `UPDATE pli_dst SET tag = pli_f(id)`)
	wantErr(t, err, "0A000", "calling a PL/pgSQL function in UPDATE or DELETE is not supported in pqlite yet")
}

// TestPLDo: DO runs on the writer, sees DDL that it ran, and an error undoes its statement in the block.
func TestPLDo(t *testing.T) {
	s := open(t, nil)
	c := mustRun(t, s, `
		CREATE TABLE pld_t (id int);
		DO $$
		BEGIN
			INSERT INTO pld_t VALUES (1), (2);
			CREATE TABLE pld_u (a int);
			INSERT INTO pld_u SELECT id FROM pld_t;
		END $$;
	`)
	if c.tags[len(c.tags)-1] != "DO" {
		t.Errorf("tag %q, want DO", c.tags[len(c.tags)-1])
	}
	assertRows(t, rowsText(t, s, `SELECT a FROM pld_u ORDER BY a`), [][]string{{"1"}, {"2"}})

	mustRun(t, s, `BEGIN`)
	_, err := run(s, `DO $$ BEGIN INSERT INTO pld_t VALUES (3); INSERT INTO pld_t VALUES (1/0); END $$`)
	e := wantErr(t, err, "22012", "division by zero")
	if e.Where != "SQL statement \"INSERT INTO pld_t VALUES (1/0)\"\nPL/pgSQL function inline_code_block line 1 at SQL statement" {
		t.Errorf("query %q at %d, context %q", e.InternalQuery, e.InternalPosition, e.Where)
	}
	mustRun(t, s, `ROLLBACK`)
	assertRows(t, rowsText(t, s, `SELECT count(*) FROM pld_t`), [][]string{{"2"}})
}
