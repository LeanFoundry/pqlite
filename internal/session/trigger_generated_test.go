package session

import (
	"reflect"
	"testing"
)

// A table with a STORED generated column: the BEFORE ROW triggers see NULL for it in NEW, the RETURNING row and the AFTER
// ROW triggers see the computed value, and the write of a row that a trigger changed leaves the column to SQLite. The
// notices and rows are those of PostgreSQL 18.7.
func TestTriggerGeneratedColumn(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE TABLE tg_t (id int PRIMARY KEY, a int, gg int GENERATED ALWAYS AS (a*2) STORED);
		CREATE FUNCTION tg_bi() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
			RAISE NOTICE '% % NEW id=% a=% gg=% OLD gg=%', TG_WHEN, TG_OP, NEW.id, NEW.a, NEW.gg, OLD.gg; NEW.a := NEW.a + 1; RETURN NEW; END $$;
		CREATE FUNCTION tg_ai() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
			RAISE NOTICE '% % NEW id=% a=% gg=% OLD gg=%', TG_WHEN, TG_OP, NEW.id, NEW.a, NEW.gg, OLD.gg; RETURN NULL; END $$;
		CREATE TRIGGER t1 BEFORE INSERT OR UPDATE ON tg_t FOR EACH ROW EXECUTE FUNCTION tg_bi();
		CREATE TRIGGER t2 AFTER INSERT OR UPDATE ON tg_t FOR EACH ROW EXECUTE FUNCTION tg_ai();
	`)
	for _, c := range []struct {
		sql     string
		rows    [][]string
		notices []string
	}{
		{`INSERT INTO tg_t(id, a) VALUES (1, 1) RETURNING *`, [][]string{{"1", "2", "4"}},
			[]string{"BEFORE INSERT NEW id=1 a=1 gg=<NULL> OLD gg=<NULL>", "AFTER INSERT NEW id=1 a=2 gg=4 OLD gg=<NULL>"}},
		{`UPDATE tg_t SET a = 10 RETURNING *`, [][]string{{"1", "11", "22"}},
			[]string{"BEFORE UPDATE NEW id=1 a=10 gg=<NULL> OLD gg=4", "AFTER UPDATE NEW id=1 a=11 gg=22 OLD gg=4"}},
		{`INSERT INTO tg_t(id, a) VALUES (1, 5) ON CONFLICT (id) DO UPDATE SET a = excluded.a RETURNING *`, [][]string{{"1", "7", "14"}},
			[]string{"BEFORE INSERT NEW id=1 a=5 gg=<NULL> OLD gg=<NULL>", "BEFORE UPDATE NEW id=1 a=6 gg=<NULL> OLD gg=22", "AFTER UPDATE NEW id=1 a=7 gg=14 OLD gg=22"}},
		{`INSERT INTO tg_t(id, a) VALUES (2, 5) ON CONFLICT (id) DO UPDATE SET a = excluded.a RETURNING *`, [][]string{{"2", "6", "12"}},
			[]string{"BEFORE INSERT NEW id=2 a=5 gg=<NULL> OLD gg=<NULL>", "AFTER INSERT NEW id=2 a=6 gg=12 OLD gg=<NULL>"}},
	} {
		res, err := run(s, c.sql)
		if err != nil {
			t.Fatalf("%s: %v", c.sql, err)
		}
		var got []string
		for _, n := range res.notices {
			got = append(got, n.Message)
		}
		if !reflect.DeepEqual(got, c.notices) {
			t.Errorf("%s: notices %q, want %q", c.sql, got, c.notices)
		}
		if len(res.sets) != 1 {
			t.Fatalf("%s: %d result sets", c.sql, len(res.sets))
		}
		assertRows(t, res.sets[0].rows, c.rows)
	}
	assertRows(t, rowsText(t, s, `SELECT * FROM tg_t ORDER BY id`), [][]string{{"1", "7", "14"}, {"2", "6", "12"}})
}

// The first column of the table is generated, which the probe of an upsert must not update.
func TestTriggerGeneratedFirstColumn(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE TABLE tgf_t (g int GENERATED ALWAYS AS (a + 1) STORED, a int PRIMARY KEY, b int);
		CREATE FUNCTION tgf_f() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RETURN NEW; END $$;
		CREATE TRIGGER t1 BEFORE INSERT OR UPDATE ON tgf_t FOR EACH ROW EXECUTE FUNCTION tgf_f();
		INSERT INTO tgf_t(a, b) VALUES (1, 1);
	`)
	assertRows(t, rowsText(t, s, `INSERT INTO tgf_t(a, b) VALUES (1, 5), (2, 6) ON CONFLICT (a) DO UPDATE SET b = excluded.b RETURNING *`),
		[][]string{{"2", "1", "5"}, {"3", "2", "6"}})
}
