package session

import (
	"slices"
	"testing"
)

// noticeMsgs are the messages of the notices that a statement raised.
func noticeMsgs(c *capture) []string {
	var out []string
	for _, n := range c.notices {
		out = append(out, n.Message)
	}
	return out
}

// TestTriggerUpsert: INSERT ... ON CONFLICT DO UPDATE on a table with triggers fires, in PostgreSQL's order, those of
// the INSERT for each proposed row and those of the UPDATE for each row that conflicts. The expected notices are what
// PostgreSQL 18.7 prints for the same script.
func TestTriggerUpsert(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE TABLE up_t (id int PRIMARY KEY, v text, n int DEFAULT 0);
		CREATE FUNCTION up_s() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE NOTICE 'S % % %', TG_NAME, TG_WHEN, TG_OP; RETURN NULL; END $$;
		CREATE FUNCTION up_r() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE NOTICE 'R % % % new=%/% old=%/%', TG_NAME, TG_WHEN, TG_OP, NEW.v, NEW.n, OLD.v, OLD.n; RETURN NEW; END $$;
		CREATE FUNCTION up_bu() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE NOTICE 'R % new=%/% old=%/%', TG_NAME, NEW.v, NEW.n, OLD.v, OLD.n; NEW.n := OLD.n + 10; NEW.v := NEW.v || '!'; RETURN NEW; END $$;
		CREATE TRIGGER a_bis BEFORE INSERT ON up_t FOR EACH STATEMENT EXECUTE FUNCTION up_s();
		CREATE TRIGGER b_bus BEFORE UPDATE ON up_t FOR EACH STATEMENT EXECUTE FUNCTION up_s();
		CREATE TRIGGER c_bir BEFORE INSERT ON up_t FOR EACH ROW EXECUTE FUNCTION up_r();
		CREATE TRIGGER d_bur BEFORE UPDATE ON up_t FOR EACH ROW EXECUTE FUNCTION up_bu();
		CREATE TRIGGER e_air AFTER INSERT ON up_t FOR EACH ROW WHEN (NEW.n = 0) EXECUTE FUNCTION up_r();
		CREATE TRIGGER f_aur AFTER UPDATE ON up_t FOR EACH ROW EXECUTE FUNCTION up_r();
		CREATE TRIGGER g_aus AFTER UPDATE ON up_t FOR EACH STATEMENT EXECUTE FUNCTION up_s();
		CREATE TRIGGER h_ais AFTER INSERT ON up_t FOR EACH STATEMENT EXECUTE FUNCTION up_s();
		CREATE TRIGGER i_buv BEFORE UPDATE OF v ON up_t FOR EACH STATEMENT EXECUTE FUNCTION up_s();
		CREATE TRIGGER j_aun AFTER UPDATE OF n ON up_t FOR EACH STATEMENT EXECUTE FUNCTION up_s();
		INSERT INTO up_t VALUES (1, 'one', 0);
	`)
	const none = "old=<NULL>/<NULL>"
	table := func(want ...string) {
		t.Helper()
		var rows [][]string
		for i := 0; i+2 < len(want); i += 3 {
			rows = append(rows, want[i:i+3])
		}
		assertRows(t, rowsText(t, s, `SELECT id, v, n FROM up_t ORDER BY id`), rows)
	}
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
				t.Fatalf("%s: %d result sets", name, len(c.sets))
			}
			assertRows(t, c.sets[0].rows, rows)
		}
	}

	// The statement triggers: BEFORE INSERT, BEFORE UPDATE (UPDATE OF v is for the SET list), the rows in the order in
	// which they are proposed with the AFTER triggers of each queued to the end, AFTER UPDATE, AFTER INSERT. The BEFORE
	// UPDATE trigger changes NEW, and the row is written as it gave it.
	check("mixed", `INSERT INTO up_t VALUES (1, 'x', 0), (2, 'y', 0) ON CONFLICT (id) DO UPDATE SET v = EXCLUDED.v RETURNING id, v, n`, []string{
		"S a_bis BEFORE INSERT", "S b_bus BEFORE UPDATE", "S i_buv BEFORE UPDATE",
		"R c_bir BEFORE INSERT new=x/0 " + none, "R d_bur new=x/0 old=one/0",
		"R c_bir BEFORE INSERT new=y/0 " + none,
		"R f_aur AFTER UPDATE new=x!/10 old=one/0", "R e_air AFTER INSERT new=y/0 " + none,
		"S g_aus AFTER UPDATE", "S h_ais AFTER INSERT",
	}, [][]string{{"1", "x!", "10"}, {"2", "y", "0"}})
	table("1", "x!", "10", "2", "y", "0")

	// The statement triggers of the UPDATE fire when no row conflicts.
	check("no conflict", `INSERT INTO up_t VALUES (3, 'z', 0) ON CONFLICT (id) DO UPDATE SET v = EXCLUDED.v`, []string{
		"S a_bis BEFORE INSERT", "S b_bus BEFORE UPDATE", "S i_buv BEFORE UPDATE",
		"R c_bir BEFORE INSERT new=z/0 " + none, "R e_air AFTER INSERT new=z/0 " + none,
		"S g_aus AFTER UPDATE", "S h_ais AFTER INSERT",
	}, nil)

	// A row that the WHERE of DO UPDATE refuses fires its BEFORE INSERT trigger and nothing else.
	check("where", `INSERT INTO up_t VALUES (1, 'w', 0), (4, 'q', 0) ON CONFLICT (id) DO UPDATE SET v = EXCLUDED.v WHERE up_t.id > 5 RETURNING id, v`, []string{
		"S a_bis BEFORE INSERT", "S b_bus BEFORE UPDATE", "S i_buv BEFORE UPDATE",
		"R c_bir BEFORE INSERT new=w/0 " + none, "R c_bir BEFORE INSERT new=q/0 " + none, "R e_air AFTER INSERT new=q/0 " + none,
		"S g_aus AFTER UPDATE", "S h_ais AFTER INSERT",
	}, [][]string{{"4", "q"}})

	// DO NOTHING fires the triggers of the INSERT only, and none of AFTER INSERT for the row that conflicts.
	check("nothing", `INSERT INTO up_t VALUES (1, 'w', 0), (5, 'q', 0) ON CONFLICT (id) DO NOTHING RETURNING id`, []string{
		"S a_bis BEFORE INSERT",
		"R c_bir BEFORE INSERT new=w/0 " + none, "R c_bir BEFORE INSERT new=q/0 " + none, "R e_air AFTER INSERT new=q/0 " + none,
		"S h_ais AFTER INSERT",
	}, [][]string{{"5"}})

	// A second proposed row for a row that the statement has updated is 21000, with the triggers of the first one run.
	c, err := run(s, `INSERT INTO up_t VALUES (1, 'a', 0), (1, 'b', 0) ON CONFLICT (id) DO UPDATE SET v = EXCLUDED.v`)
	pe := wantErr(t, err, "21000", "ON CONFLICT DO UPDATE command cannot affect row a second time")
	if pe.Hint != "Ensure that no rows proposed for insertion within the same command have duplicate constrained values." {
		t.Errorf("HINT %q", pe.Hint)
	}
	if c != nil {
		if got, want := noticeMsgs(c), []string{
			"S a_bis BEFORE INSERT", "S b_bus BEFORE UPDATE", "S i_buv BEFORE UPDATE",
			"R c_bir BEFORE INSERT new=a/0 " + none, "R d_bur new=a/10 old=x!/10", "R c_bir BEFORE INSERT new=b/0 " + none,
		}; !slices.Equal(got, want) {
			t.Errorf("twice: notices\n got %q\nwant %q", got, want)
		}
	}
	table("1", "x!", "10", "2", "y", "0", "3", "z", "0", "4", "q", "0", "5", "q", "0")

	// UPDATE OF n is for a SET list that has n: not UPDATE OF v.
	check("set n", `INSERT INTO up_t VALUES (1, 'a', 0) ON CONFLICT (id) DO UPDATE SET n = 7`, []string{
		"S a_bis BEFORE INSERT", "S b_bus BEFORE UPDATE",
		"R c_bir BEFORE INSERT new=a/0 " + none, "R d_bur new=x!/7 old=x!/10",
		"R f_aur AFTER UPDATE new=x!!/20 old=x!/10",
		"S g_aus AFTER UPDATE", "S j_aun AFTER UPDATE", "S h_ais AFTER INSERT",
	}, nil)
	table("1", "x!!", "20", "2", "y", "0", "3", "z", "0", "4", "q", "0", "5", "q", "0")
}

// TestTriggerUpsertErrors: a row that DO UPDATE makes and the table refuses is diagnosed as an UPDATE of the existing row
// is, a foreign key is tested when the statement is done, and the parameters of the clause are the statement's.
func TestTriggerUpsertErrors(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE TABLE ue_par (id int PRIMARY KEY);
		INSERT INTO ue_par VALUES (1), (2);
		CREATE TABLE ue_t (id int PRIMARY KEY, v text UNIQUE, p int REFERENCES ue_par(id), n int DEFAULT 0);
		CREATE FUNCTION ue_bu() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN NEW.n := NEW.n + 1; RETURN NEW; END $$;
		CREATE TRIGGER ue_bu BEFORE UPDATE ON ue_t FOR EACH ROW EXECUTE FUNCTION ue_bu();
		INSERT INTO ue_t VALUES (1, 'a', 1), (2, 'b', 2);
	`)
	_, err := run(s, `INSERT INTO ue_t VALUES (1, 'x', 1) ON CONFLICT (id) DO UPDATE SET v = 'b'`)
	wantErr(t, err, "23505", `duplicate key value violates unique constraint "ue_t_v_key"`)
	_, err = run(s, `INSERT INTO ue_t VALUES (1, 'x', 1) ON CONFLICT (id) DO UPDATE SET p = 9`)
	wantErr(t, err, "23503", `insert or update on table "ue_t" violates foreign key constraint "ue_t_p_fkey"`)
	_, err = run(s, `INSERT INTO ue_t VALUES (3, 'c', 9) ON CONFLICT (id) DO UPDATE SET p = 1`)
	wantErr(t, err, "23503", `insert or update on table "ue_t" violates foreign key constraint "ue_t_p_fkey"`)
	assertRows(t, rowsText(t, s, `SELECT id, v, p, n FROM ue_t ORDER BY id`), [][]string{{"1", "a", "1", "0"}, {"2", "b", "2", "0"}})

	mustRun(t, s, `PREPARE ue_q(int, text) AS INSERT INTO ue_t VALUES ($1, $2, 1) ON CONFLICT (id) DO UPDATE SET v = $2 || 'z' WHERE ue_t.n < $1 + 5 RETURNING id, v, n`)
	assertRows(t, rowsText(t, s, `EXECUTE ue_q(1, 'k')`), [][]string{{"1", "kz", "1"}})
	assertRows(t, rowsText(t, s, `EXECUTE ue_q(1, 'k')`), [][]string{{"1", "kz", "2"}})
	assertRows(t, rowsText(t, s, `EXECUTE ue_q(4, 'm')`), [][]string{{"4", "m", "0"}})
	// The arbiter is the unique column v: the row that DO UPDATE changes is the one that has it.
	assertRows(t, rowsText(t, s, `INSERT INTO ue_t VALUES (7, 'kz', 1) ON CONFLICT (v) DO UPDATE SET n = EXCLUDED.id RETURNING *`), [][]string{{"1", "kz", "1", "8"}})
}
