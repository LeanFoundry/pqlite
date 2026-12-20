package session

import (
	"slices"
	"testing"
)

// TestTriggerCTE: a data-modifying WITH item on a table with triggers fires them as the item's own statement does: the
// BEFORE triggers when the item runs, the AFTER triggers when the whole statement is done. The expected notices are what
// PostgreSQL 18.7 prints for the same script.
func TestTriggerCTE(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE TABLE tc_t (id int PRIMARY KEY, v text);
		CREATE TABLE tc_o (id int, v text);
		CREATE FUNCTION tc_s() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE NOTICE 'S % % %', TG_NAME, TG_WHEN, TG_OP; RETURN NULL; END $$;
		CREATE FUNCTION tc_r() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE NOTICE 'R % % % new=% old=%', TG_NAME, TG_WHEN, TG_OP, NEW.v, OLD.v; IF TG_WHEN = 'BEFORE' AND TG_OP <> 'DELETE' THEN NEW.v := NEW.v || '!'; END IF; IF TG_OP = 'DELETE' THEN RETURN OLD; END IF; RETURN NEW; END $$;
		CREATE TRIGGER a_bis BEFORE INSERT ON tc_t FOR EACH STATEMENT EXECUTE FUNCTION tc_s();
		CREATE TRIGGER b_bir BEFORE INSERT ON tc_t FOR EACH ROW EXECUTE FUNCTION tc_r();
		CREATE TRIGGER c_air AFTER INSERT ON tc_t FOR EACH ROW EXECUTE FUNCTION tc_r();
		CREATE TRIGGER d_ais AFTER INSERT ON tc_t FOR EACH STATEMENT EXECUTE FUNCTION tc_s();
		CREATE TRIGGER e_bds BEFORE DELETE ON tc_t FOR EACH STATEMENT EXECUTE FUNCTION tc_s();
		CREATE TRIGGER f_adr AFTER DELETE ON tc_t FOR EACH ROW EXECUTE FUNCTION tc_r();
		CREATE TRIGGER g_aus AFTER UPDATE ON tc_t FOR EACH STATEMENT EXECUTE FUNCTION tc_s();
		CREATE TRIGGER h_bur BEFORE UPDATE ON tc_t FOR EACH ROW EXECUTE FUNCTION tc_r();
	`)
	const none = "old=<NULL>"
	check := func(name, sql string, want []string, rows [][]string) {
		t.Helper()
		c, err := run(s, sql)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got := noticeMsgs(c); !slices.Equal(got, want) {
			t.Errorf("%s: notices\n got %q\nwant %q", name, got, want)
		}
		if rows != nil {
			if len(c.sets) != 1 {
				t.Errorf("%s: %d result sets", name, len(c.sets))
				return
			}
			assertRows(t, c.sets[0].rows, rows)
		}
	}
	bi := func(v string) string { return "R b_bir BEFORE INSERT new=" + v + " " + none }
	ai := func(v string) string { return "R c_air AFTER INSERT new=" + v + " " + none }

	check("select", `WITH ins AS (INSERT INTO tc_t VALUES (1, 'a'), (2, 'b') RETURNING id, v) SELECT id, v FROM ins ORDER BY id`, []string{
		"S a_bis BEFORE INSERT", bi("a"), bi("b"), ai("a!"), ai("b!"), "S d_ais AFTER INSERT",
	}, [][]string{{"1", "a!"}, {"2", "b!"}})
	check("insert", `WITH ins AS (INSERT INTO tc_t VALUES (3, 'c') RETURNING id, v) INSERT INTO tc_o SELECT id, v FROM ins`, []string{
		"S a_bis BEFORE INSERT", bi("c"), ai("c!"), "S d_ais AFTER INSERT",
	}, nil)
	// An item that the main statement does not read runs when the main statement is done: the same triggers.
	check("post", `WITH ins AS (INSERT INTO tc_t VALUES (4, 'd') RETURNING id) SELECT 1 AS one`, []string{
		"S a_bis BEFORE INSERT", bi("d"), ai("d!"), "S d_ais AFTER INSERT",
	}, [][]string{{"1"}})
	check("delete", `WITH d AS (DELETE FROM tc_t WHERE id IN (1, 2) RETURNING id, v) SELECT id, v FROM d ORDER BY id`, []string{
		"S e_bds BEFORE DELETE", "R f_adr AFTER DELETE new=<NULL> old=a!", "R f_adr AFTER DELETE new=<NULL> old=b!",
	}, [][]string{{"1", "a!"}, {"2", "b!"}})
	check("update", `WITH u AS (UPDATE tc_t SET v = v || '?' WHERE id = 3 RETURNING id, v) SELECT id, v FROM u`, []string{
		"R h_bur BEFORE UPDATE new=c!? old=c!", "S g_aus AFTER UPDATE",
	}, [][]string{{"3", "c!?!"}})
	check("no returning", `WITH ins AS (INSERT INTO tc_t VALUES (5, 'e')) SELECT count(*) FROM tc_o`, []string{
		"S a_bis BEFORE INSERT", bi("e"), ai("e!"), "S d_ais AFTER INSERT",
	}, [][]string{{"1"}})

	// A failing row stops the statement: the BEFORE triggers that ran have run, the AFTER triggers do not.
	c, err := run(s, `WITH ins AS (INSERT INTO tc_t VALUES (5, 'e') RETURNING id) SELECT * FROM ins`)
	wantErr(t, err, "23505", `duplicate key value violates unique constraint "tc_t_pkey"`)
	if c != nil {
		if got, want := noticeMsgs(c), []string{"S a_bis BEFORE INSERT", bi("e")}; !slices.Equal(got, want) {
			t.Errorf("duplicate: notices\n got %q\nwant %q", got, want)
		}
	}

	// The main statement reads the table as the statement found it.
	check("snapshot", `WITH ins AS (INSERT INTO tc_t VALUES (6, 'f') RETURNING id) SELECT count(*) FROM tc_t`, []string{
		"S a_bis BEFORE INSERT", bi("f"), ai("f!"), "S d_ais AFTER INSERT",
	}, [][]string{{"3"}})
	assertRows(t, rowsText(t, s, `SELECT id, v FROM tc_t ORDER BY id`), [][]string{{"3", "c!?!"}, {"4", "d!"}, {"5", "e!"}, {"6", "f!"}})
	assertRows(t, rowsText(t, s, `SELECT id, v FROM tc_o ORDER BY id`), [][]string{{"3", "c!"}})
}

// TestTriggerCTEUpsert: an ON CONFLICT DO UPDATE item fires the triggers of the INSERT and of the UPDATE, with the AFTER
// ones when the statement is done.
func TestTriggerCTEUpsert(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE TABLE tu_t (id int PRIMARY KEY, v text);
		CREATE FUNCTION tu_s() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE NOTICE 'S % % %', TG_NAME, TG_WHEN, TG_OP; RETURN NULL; END $$;
		CREATE FUNCTION tu_r() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE NOTICE 'R % % % new=% old=%', TG_NAME, TG_WHEN, TG_OP, NEW.v, OLD.v; RETURN NEW; END $$;
		CREATE TRIGGER a_bis BEFORE INSERT ON tu_t FOR EACH STATEMENT EXECUTE FUNCTION tu_s();
		CREATE TRIGGER b_bir BEFORE INSERT ON tu_t FOR EACH ROW EXECUTE FUNCTION tu_r();
		CREATE TRIGGER c_aur AFTER UPDATE ON tu_t FOR EACH ROW EXECUTE FUNCTION tu_r();
		CREATE TRIGGER d_aus AFTER UPDATE ON tu_t FOR EACH STATEMENT EXECUTE FUNCTION tu_s();
		CREATE TRIGGER e_ais AFTER INSERT ON tu_t FOR EACH STATEMENT EXECUTE FUNCTION tu_s();
		INSERT INTO tu_t VALUES (1, 'one');
	`)
	c, err := run(s, `WITH u AS (INSERT INTO tu_t VALUES (1, 'x'), (2, 'y') ON CONFLICT (id) DO UPDATE SET v = EXCLUDED.v RETURNING id, v) SELECT id, v FROM u ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"S a_bis BEFORE INSERT", "R b_bir BEFORE INSERT new=x old=<NULL>", "R b_bir BEFORE INSERT new=y old=<NULL>",
		"R c_aur AFTER UPDATE new=x old=one", "S d_aus AFTER UPDATE", "S e_ais AFTER INSERT",
	}
	if got := noticeMsgs(c); !slices.Equal(got, want) {
		t.Errorf("notices\n got %q\nwant %q", got, want)
	}
	assertRows(t, c.sets[0].rows, [][]string{{"1", "x"}, {"2", "y"}})
}

// TestTriggerCTEFailedAfter: a WITH item whose AFTER trigger fails leaves the client no row of the main statement, which
// PostgreSQL completes, with the AFTER triggers, before it sends one (S4-3).
func TestTriggerCTEFailedAfter(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE TABLE tcf_t (id int, v int);
		INSERT INTO tcf_t VALUES (1, 1), (2, 2);
		CREATE FUNCTION tcf_x() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'after trigger failed'; END $$;
		CREATE TRIGGER tcf_a AFTER UPDATE ON tcf_t FOR EACH ROW EXECUTE FUNCTION tcf_x();
	`)
	c, err := run(s, `WITH x AS (UPDATE tcf_t SET v = v + 1 RETURNING *) SELECT * FROM x`)
	wantErr(t, err, "P0001", "after trigger failed")
	if len(c.sets) != 0 {
		t.Errorf("%d result sets sent, want none: %+v", len(c.sets), c.sets)
	}
	assertRows(t, rowsText(t, s, `SELECT id, v FROM tcf_t ORDER BY id`), [][]string{{"1", "1"}, {"2", "2"}})
}

// TestTriggerCTEStatementOnly: a WITH item, or a top-level statement, on a table that has statement triggers only gives
// the rows of its RETURNING list, for BEFORE and AFTER triggers of each command, and fires the triggers once.
func TestTriggerCTEStatementOnly(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE TABLE ts_t (k int PRIMARY KEY, v int);
		CREATE FUNCTION ts_f() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE NOTICE 'S % % %', TG_NAME, TG_WHEN, TG_OP; RETURN NULL; END $$;
		CREATE TRIGGER a_bis BEFORE INSERT ON ts_t FOR EACH STATEMENT EXECUTE FUNCTION ts_f();
		CREATE TRIGGER b_aus AFTER UPDATE ON ts_t FOR EACH STATEMENT EXECUTE FUNCTION ts_f();
		CREATE TRIGGER c_bds BEFORE DELETE ON ts_t FOR EACH STATEMENT EXECUTE FUNCTION ts_f();
		CREATE TRIGGER d_bus BEFORE UPDATE ON ts_t FOR EACH STATEMENT EXECUTE FUNCTION ts_f();
	`)
	check := func(name, sql string, want []string, rows [][]string) {
		t.Helper()
		t.Run(name, func(t *testing.T) {
			c, err := run(s, sql)
			if err != nil {
				t.Fatal(err)
			}
			if got := noticeMsgs(c); !slices.Equal(got, want) {
				t.Errorf("notices\n got %q\nwant %q", got, want)
			}
			if len(c.sets) != 1 {
				t.Fatalf("%d result sets", len(c.sets))
			}
			assertRows(t, c.sets[0].rows, rows)
		})
	}
	check("with insert", `WITH i AS (INSERT INTO ts_t VALUES (1, 10), (2, 20) RETURNING k, v) SELECT k, v FROM i ORDER BY k`,
		[]string{"S a_bis BEFORE INSERT"}, [][]string{{"1", "10"}, {"2", "20"}})
	check("with update", `WITH d AS (UPDATE ts_t SET v = v + 1 WHERE k = 1 RETURNING k) SELECT k FROM d`,
		[]string{"S d_bus BEFORE UPDATE", "S b_aus AFTER UPDATE"}, [][]string{{"1"}})
	check("with update count", `WITH d AS (UPDATE ts_t SET v = v + 1 RETURNING k) SELECT count(*) FROM d`,
		[]string{"S d_bus BEFORE UPDATE", "S b_aus AFTER UPDATE"}, [][]string{{"2"}})
	check("with delete", `WITH d AS (DELETE FROM ts_t WHERE k = 2 RETURNING k, v) SELECT k, v FROM d`,
		[]string{"S c_bds BEFORE DELETE"}, [][]string{{"2", "21"}})
	check("update", `UPDATE ts_t SET v = v + 1 RETURNING k, v`,
		[]string{"S d_bus BEFORE UPDATE", "S b_aus AFTER UPDATE"}, [][]string{{"1", "13"}})
	check("insert", `INSERT INTO ts_t VALUES (3, 30) RETURNING k, v`,
		[]string{"S a_bis BEFORE INSERT"}, [][]string{{"3", "30"}})
	check("delete", `DELETE FROM ts_t WHERE k = 3 RETURNING k, v`,
		[]string{"S c_bds BEFORE DELETE"}, [][]string{{"3", "30"}})
}

// TestTriggerCTEStatementOnlyFrom: the RETURNING list of a WITH item with a FROM list on a table with statement triggers
// is refused, as it is for a row trigger, and not left empty.
func TestTriggerCTEStatementOnlyFrom(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE TABLE tsf_t (k int PRIMARY KEY, v int);
		CREATE TABLE tsf_o (k int);
		INSERT INTO tsf_t VALUES (1, 10);
		INSERT INTO tsf_o VALUES (1);
		CREATE FUNCTION tsf_f() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RETURN NULL; END $$;
		CREATE TRIGGER tsf_a AFTER UPDATE ON tsf_t FOR EACH STATEMENT EXECUTE FUNCTION tsf_f();
	`)
	_, err := run(s, `WITH u AS (UPDATE tsf_t SET v = 0 FROM tsf_o WHERE tsf_t.k = tsf_o.k RETURNING tsf_t.k) SELECT k FROM u`)
	wantErr(t, err, "0A000", "RETURNING of a statement with a FROM or USING list on a table that has a statement trigger is not supported in pqlite yet")
}
