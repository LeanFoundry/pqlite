package session

import "testing"

// TestTriggerCTESnapshot: the main statement and the later items of a WITH statement with an item that fires triggers read
// every table as the statement found it, also the table that the code of a trigger writes. The results are those of
// PostgreSQL 18.7 (tests/golden/trigger/with_snapshot.sql).
func TestTriggerCTESnapshot(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE TABLE t (k int PRIMARY KEY, v int);
		CREATE TABLE u (k int PRIMARY KEY, v int);
		CREATE TABLE lg (k int);
		CREATE TABLE o (n int);
		INSERT INTO t VALUES (1, 10), (2, 20);
		INSERT INTO u VALUES (1, 100), (2, 200);
		CREATE FUNCTION trg() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN INSERT INTO lg VALUES (coalesce(NEW.k, OLD.k)); IF TG_OP = 'DELETE' THEN RETURN OLD; END IF; RETURN NEW; END $$;
		CREATE TRIGGER t_bur BEFORE UPDATE ON t FOR EACH ROW EXECUTE FUNCTION trg();
	`)
	const all = `(SELECT sum(v) FROM u), (SELECT sum(v) FROM t), (SELECT count(*) FROM lg)`
	for _, tc := range []struct {
		name, setup, sql string
		want             [][]string
	}{
		{"unread item", "", `WITH b AS (UPDATE t SET v = v + 1 RETURNING k), a AS (UPDATE u SET v = v + 1 RETURNING k, v) SELECT ` + all + ` FROM a LIMIT 1`, [][]string{{"300", "30", "0"}}},
		{"read item", "", `WITH b AS (UPDATE t SET v = v + 1 RETURNING k) SELECT ` + all + ` FROM b LIMIT 1`, [][]string{{"302", "32", "2"}}},
		{"correlated", "", `WITH b AS (UPDATE t SET v = v + 1 RETURNING k) SELECT b.k, (SELECT count(*) FROM lg WHERE lg.k = b.k), (SELECT v FROM t WHERE t.k = b.k) FROM b ORDER BY b.k`,
			[][]string{{"1", "2", "12"}, {"2", "2", "22"}}},
		{"later item and INSERT", "", `WITH b AS (UPDATE t SET v = v + 1 RETURNING k), c AS (INSERT INTO o SELECT count(*) FROM lg RETURNING n) INSERT INTO o SELECT (SELECT count(*) FROM lg) FROM b`, nil},
		{"after", "", `SELECT n FROM o ORDER BY n`, [][]string{{"6"}, {"6"}, {"6"}}},
		{"delete", `CREATE TRIGGER u_bdr BEFORE DELETE ON u FOR EACH ROW EXECUTE FUNCTION trg()`, `WITH d AS (DELETE FROM u WHERE k = 1 RETURNING k) SELECT (SELECT count(*) FROM u), (SELECT count(*) FROM lg) FROM d`, [][]string{{"2", "8"}}},
		{"merge", `CREATE TRIGGER u_bur BEFORE UPDATE ON u FOR EACH ROW EXECUTE FUNCTION trg()`, `WITH m AS (MERGE INTO u x USING t s ON x.k = s.k WHEN MATCHED THEN UPDATE SET v = x.v + 1 RETURNING x.k) SELECT ` + all + ` FROM m LIMIT 1`, [][]string{{"201", "38", "9"}}},
	} {
		if tc.setup != "" {
			mustRun(t, s, tc.setup)
		}
		c, err := run(s, tc.sql)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if tc.want != nil {
			assertRows(t, c.sets[0].rows, tc.want)
		}
	}
}
