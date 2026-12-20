package session

import (
	"context"
	"database/sql/driver"
	"testing"
)

// TestTriggerFunctionDML: a function whose body is an INSERT, UPDATE or DELETE on a table with triggers runs for each row of
// the statement that calls it, where the first call left its scratch tables, which SQLite could not drop while that statement
// was reading, and the second call panicked on them (SQL function) or failed with "table pqlite_n1_x already exists". The
// results are those of PostgreSQL 18.7 (tests/golden/trigger/function_dml.sql).
func TestTriggerFunctionDML(t *testing.T) {
	for _, tc := range []struct {
		name, trigger, fn, call string
		want                    [][]string
		table                   [][]string
	}{
		{"update before row", "BEFORE UPDATE ON t FOR EACH ROW", `LANGUAGE sql AS $$ UPDATE t SET v = v + 1 WHERE k = $1 RETURNING v $$`,
			"SELECT f(1) FROM generate_series(1, 2)", [][]string{{"11"}, {"12"}}, [][]string{{"1", "12"}, {"2", "20"}}},
		{"update after row", "AFTER UPDATE ON t FOR EACH ROW", `LANGUAGE sql AS $$ UPDATE t SET v = v + 1 WHERE k = $1 RETURNING v $$`,
			"SELECT f(k) FROM generate_series(1, 2) AS k", [][]string{{"11"}, {"21"}}, [][]string{{"1", "11"}, {"2", "21"}}},
		{"update before statement", "BEFORE UPDATE ON t FOR EACH STATEMENT", `LANGUAGE sql AS $$ UPDATE t SET v = v + 1 WHERE k = $1 RETURNING v $$`,
			"SELECT f(1) FROM generate_series(1, 2)", [][]string{{"11"}, {"12"}}, [][]string{{"1", "12"}, {"2", "20"}}},
		{"insert before row", "BEFORE INSERT ON t FOR EACH ROW", `LANGUAGE sql AS $$ INSERT INTO t VALUES ($1 + 10, $1) RETURNING v $$`,
			"SELECT f(k) FROM generate_series(1, 2) AS k", [][]string{{"1"}, {"2"}}, [][]string{{"1", "10"}, {"2", "20"}, {"11", "1"}, {"12", "2"}}},
		{"insert after row", "AFTER INSERT ON t FOR EACH ROW", `LANGUAGE sql AS $$ INSERT INTO t VALUES ($1 + 10, $1) RETURNING v $$`,
			"SELECT f(k) FROM generate_series(1, 2) AS k", [][]string{{"1"}, {"2"}}, [][]string{{"1", "10"}, {"2", "20"}, {"11", "1"}, {"12", "2"}}},
		{"delete before row", "BEFORE DELETE ON t FOR EACH ROW", `LANGUAGE sql AS $$ DELETE FROM t WHERE k = $1 RETURNING v $$`,
			"SELECT f(k) FROM generate_series(1, 2) AS k", [][]string{{"10"}, {"20"}}, nil},
		{"delete after row", "AFTER DELETE ON t FOR EACH ROW", `LANGUAGE sql AS $$ DELETE FROM t WHERE k = $1 RETURNING v $$`,
			"SELECT f(k) FROM generate_series(1, 2) AS k", [][]string{{"10"}, {"20"}}, nil},
		{"plpgsql update before row", "BEFORE UPDATE ON t FOR EACH ROW", `LANGUAGE plpgsql AS $$ DECLARE r int; BEGIN UPDATE t SET v = v + 1 WHERE k = $1 RETURNING v INTO r; RETURN r; END $$`,
			"SELECT f(1) FROM generate_series(1, 2)", [][]string{{"11"}, {"12"}}, [][]string{{"1", "12"}, {"2", "20"}}},
		{"plpgsql update after row", "AFTER UPDATE ON t FOR EACH ROW", `LANGUAGE plpgsql AS $$ DECLARE r int; BEGIN UPDATE t SET v = v + 1 WHERE k = $1 RETURNING v INTO r; RETURN r; END $$`,
			"SELECT f(1) FROM generate_series(1, 2)", [][]string{{"11"}, {"12"}}, [][]string{{"1", "12"}, {"2", "20"}}},
		{"plpgsql delete before row", "BEFORE DELETE ON t FOR EACH ROW", `LANGUAGE plpgsql AS $$ DECLARE r int; BEGIN DELETE FROM t WHERE k = $1 RETURNING v INTO r; RETURN r; END $$`,
			"SELECT f(k) FROM generate_series(1, 2) AS k", [][]string{{"10"}, {"20"}}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := open(t, nil)
			mustRun(t, s, `
				CREATE TABLE t (k int PRIMARY KEY, v int);
				CREATE TABLE lg (line text);
				INSERT INTO t VALUES (1, 10), (2, 20);
				CREATE FUNCTION trg() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN INSERT INTO lg VALUES (TG_WHEN || TG_OP); IF TG_OP = 'DELETE' THEN RETURN OLD; END IF; RETURN NEW; END $$;
				CREATE TRIGGER t_x `+tc.trigger+` EXECUTE FUNCTION trg();
				CREATE FUNCTION f(int) RETURNS int `+tc.fn)
			mustRun(t, s, `BEGIN`)
			c := mustRun(t, s, tc.call)
			assertRows(t, c.sets[0].rows, tc.want)
			// The tables that SQLite could not drop while the call was reading are gone when the statement is over.
			rows, err := s.write.Conn.Query(context.Background(), `SELECT name FROM temp.sqlite_master WHERE name LIKE 'pqlite%'`)
			if err != nil {
				t.Fatal(err)
			}
			if rows.Next(make([]driver.Value, 1)) == nil {
				t.Errorf("a scratch table is left")
			}
			rows.Close()
			mustRun(t, s, `COMMIT`)
			assertRows(t, rowsText(t, s, `SELECT k, v FROM t ORDER BY k`), tc.table)
			// The names of the scratch tables are free for the next statement.
			mustRun(t, s, `UPDATE t SET v = v + 100`)
		})
	}
}
