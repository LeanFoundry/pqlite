package session

import (
	"slices"
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// sortedCells is cells with the rows in order of their text: the order of the rows that MERGE RETURNING gives is the
// order of SQLite's join.
func sortedCells(t *testing.T, s *Session, query string) string {
	t.Helper()
	rows := strings.Split(cells(t, s, query), ";")
	slices.Sort(rows)
	return strings.Join(rows, ";")
}

func mergeReturningTables(t *testing.T, s *Session) {
	t.Helper()
	mustRun(t, s, "CREATE TABLE mq_t (id integer PRIMARY KEY, v text, n integer DEFAULT 7)")
	mustRun(t, s, "CREATE TABLE mq_s (id integer, v text)")
	mustRun(t, s, "INSERT INTO mq_s VALUES (2, 'B'), (3, 'C'), (4, 'D')")
	mustRun(t, s, "INSERT INTO mq_t VALUES (2, 'b', 2), (3, 'c', 3), (1, 'a', 1)")
}

// RETURNING of a MERGE gives a row for each action that changed a row, with merge_action() and the plain columns of
// the target as the new row (the deleted row for DELETE), and the tag counts those rows.
func TestMergeReturningActions(t *testing.T) {
	s := open(t, nil)
	mergeReturningTables(t, s)
	for _, c := range []struct{ name, sql, want string }{
		{"plain columns",
			"MERGE INTO mq_t t USING mq_s s ON t.id = s.id WHEN MATCHED AND s.id = 2 THEN DELETE WHEN MATCHED THEN UPDATE SET v = s.v, n = t.n + 10 WHEN NOT MATCHED THEN INSERT VALUES (s.id, s.v) RETURNING merge_action() AS act, t.*",
			"DELETE|2|b|2;INSERT|4|D|7;UPDATE|3|C|13"},
		{"old and new",
			"MERGE INTO mq_t t USING mq_s s ON t.id = s.id WHEN MATCHED AND s.id = 2 THEN DELETE WHEN MATCHED THEN UPDATE SET v = s.v, n = t.n + 10 WHEN NOT MATCHED THEN INSERT VALUES (s.id, s.v) RETURNING merge_action() AS act, old.*, new.*",
			"DELETE|2|b|2|~|~|~;INSERT|~|~|~|4|D|7;UPDATE|3|c|3|3|C|13"},
		{"aliases and expressions",
			"MERGE INTO mq_t t USING mq_s s ON t.id = s.id WHEN MATCHED THEN UPDATE SET n = t.n * 100 WHEN NOT MATCHED BY SOURCE THEN DELETE RETURNING WITH (OLD AS o, NEW AS n) merge_action() AS act, o.id, o.n AS old_n, n.n AS new_n, n.n - o.n AS diff, t.n AS plain_n, o.v IS NULL AS old_null",
			"DELETE|1|1|~|~|1|f;UPDATE|2|2|200|198|200|f;UPDATE|3|3|300|297|300|f"},
		{"the source is NULL for a target row that matched none",
			"MERGE INTO mq_t t USING mq_s s ON t.id = s.id WHEN MATCHED THEN UPDATE SET v = t.v || s.v WHEN NOT MATCHED BY SOURCE THEN UPDATE SET v = 'gone' WHEN NOT MATCHED THEN INSERT (id, v) VALUES (s.id, s.v) RETURNING merge_action(), s.id AS sid, s.v AS sv, t.id, t.v",
			"INSERT|4|D|4|D;UPDATE|2|B|2|bB;UPDATE|3|C|3|cC;UPDATE|~|~|1|gone"},
		{"DO NOTHING gives no row",
			"MERGE INTO mq_t t USING mq_s s ON t.id = s.id WHEN MATCHED AND s.id = 2 THEN DO NOTHING WHEN MATCHED THEN DELETE WHEN NOT MATCHED THEN DO NOTHING RETURNING merge_action(), t.id",
			"DELETE|3"},
		{"a FULL join",
			"MERGE INTO mq_t t USING mq_s s ON t.id = s.id WHEN NOT MATCHED BY SOURCE THEN DELETE WHEN NOT MATCHED BY TARGET THEN INSERT VALUES (s.id, s.v) RETURNING merge_action(), old.id AS old_id, new.id AS new_id, s.id AS sid",
			"DELETE|1|~|~;INSERT|~|4|4"},
		{"a join as the source and a target without an alias",
			"MERGE INTO mq_t USING (mq_s s JOIN (VALUES (2, 'x'), (5, 'y')) AS a (id, v) ON s.id = a.id) ON mq_t.id = s.id WHEN MATCHED THEN UPDATE SET v = a.v RETURNING merge_action(), a.v, mq_t.*, s.v AS sv",
			"UPDATE|x|2|x|2|B"},
		{"the star is the source and then the target",
			"MERGE INTO mq_t t USING mq_s s ON t.id = s.id WHEN MATCHED THEN UPDATE SET v = s.v WHEN NOT MATCHED THEN INSERT VALUES (s.id, s.v) RETURNING *",
			"2|B|2|B|2;3|C|3|C|3;4|D|4|D|7"},
		{"a constant and a sub-select over OLD",
			"MERGE INTO mq_t t USING mq_s s ON t.id = s.id WHEN MATCHED THEN DELETE RETURNING 1 AS one, (SELECT count(*) FROM mq_s x WHERE x.id = old.id) AS c, t.v || '!' AS bang",
			"1|1|b!;1|1|c!"},
		{"no source row",
			"MERGE INTO mq_t t USING (SELECT 1 AS id WHERE false) s ON t.id = s.id WHEN MATCHED THEN DELETE RETURNING merge_action(), t.*",
			""},
		{"merge_action() in a sub-select and a CASE",
			"MERGE INTO mq_t t USING mq_s s ON t.id = s.id WHEN MATCHED AND s.id = 2 THEN DELETE WHEN MATCHED THEN UPDATE SET v = s.v WHEN NOT MATCHED THEN INSERT VALUES (s.id, s.v) RETURNING (SELECT x FROM (VALUES ('INSERT', 'ins'), ('UPDATE', 'upd'), ('DELETE', 'del')) AS m (a, x) WHERE a = merge_action()), CASE merge_action() WHEN 'INSERT' THEN 'new ' || new.id WHEN 'UPDATE' THEN 'changed ' || t.id ELSE 'gone ' || old.id END",
			"del|gone 2;ins|new 4;upd|changed 3"},
	} {
		mustRun(t, s, "DELETE FROM mq_t")
		mustRun(t, s, "INSERT INTO mq_t VALUES (2, 'b', 2), (3, 'c', 3), (1, 'a', 1)")
		got, err := run(s, c.sql)
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		var rows []string
		for i, r := range got.sets[0].rows {
			f := make([]string, len(r))
			for j, v := range r {
				f[j] = v
				if got.sets[0].nils[i][j] {
					f[j] = "~"
				}
			}
			rows = append(rows, strings.Join(f, "|"))
		}
		slices.Sort(rows)
		if g := strings.Join(rows, ";"); g != c.want {
			t.Errorf("%s: rows %s, want %s", c.name, g, c.want)
		}
		if want := "MERGE " + string(rune('0'+len(rows))); got.tags[len(got.tags)-1] != want {
			t.Errorf("%s: tag %v, want %s", c.name, got.tags, want)
		}
	}
}

// A MERGE that returns rows writes them as the statement without RETURNING does: the rows RETURNING gave are in the table,
// and one that fails rolls the whole statement back with PostgreSQL's error.
func TestMergeReturningWrites(t *testing.T) {
	s := open(t, nil)
	mergeReturningTables(t, s)
	mustRun(t, s, "MERGE INTO mq_t t USING mq_s s ON t.id = s.id WHEN MATCHED AND s.id = 2 THEN DELETE WHEN MATCHED THEN UPDATE SET v = s.v, n = t.n + 10 WHEN NOT MATCHED THEN INSERT VALUES (s.id, s.v) RETURNING t.id")
	if rows := cells(t, s, "SELECT id, v, n FROM mq_t ORDER BY id"); rows != "1|a|1;3|C|13;4|D|7" {
		t.Errorf("rows %s", rows)
	}
	_, err := run(s, "MERGE INTO mq_t t USING mq_s s ON t.id = s.id + 1 WHEN NOT MATCHED THEN INSERT VALUES (s.id, 'dup') RETURNING t.id")
	pe := wantErr(t, err, pgerr.UniqueViolation, `duplicate key value violates unique constraint "mq_t_pkey"`)
	if pe.Detail != "Key (id)=(4) already exists." {
		t.Errorf("detail %q", pe.Detail)
	}
	if rows := cells(t, s, "SELECT id FROM mq_t ORDER BY id"); rows != "1;3;4" {
		t.Errorf("rows after the failure: %s", rows)
	}
}

// Generated and defaulted columns, and an identity column, are in OLD and NEW as the table holds them.
func TestMergeReturningGenerated(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE mq_g (id integer GENERATED ALWAYS AS IDENTITY PRIMARY KEY, a integer, b integer GENERATED ALWAYS AS (a * 2) STORED, c text DEFAULT 'dflt')")
	mustRun(t, s, "INSERT INTO mq_g (a) VALUES (1), (2)")
	got := sortedCells(t, s, "MERGE INTO mq_g t USING (VALUES (2, 20), (9, 90)) AS s (a, x) ON t.a = s.a WHEN MATCHED THEN UPDATE SET a = s.x WHEN NOT MATCHED THEN INSERT (a) VALUES (s.a) RETURNING merge_action(), old.*, new.*")
	if want := "INSERT|~|~|~|~|3|9|18|dflt;UPDATE|2|2|4|dflt|2|20|40|dflt"; got != want {
		t.Errorf("rows %s, want %s", got, want)
	}
}

// merge_action() belongs to the RETURNING list of MERGE (the analyzer says so), and RETURNING of a MERGE is described by
// Parse and Describe, with the parameters bound at Execute.
func TestMergeReturningExtended(t *testing.T) {
	s := open(t, nil)
	mergeReturningTables(t, s)
	mustParse(t, s, "mq_stmt", "MERGE INTO mq_t t USING (SELECT $1::integer AS id) s ON t.id = s.id WHEN MATCHED THEN UPDATE SET v = $2 WHEN NOT MATCHED THEN INSERT VALUES (s.id, $2) RETURNING merge_action(), t.id, old.v, new.v, s.id, $3::integer + t.id")
	d := describe(t, s, "mq_stmt")
	want := []string{"merge_action:25:-1:0", "id:23:-1:1", "v:25:-1:2", "v:25:-1:2", "id:23:-1:0", "?column?:23:-1:0"}
	if !slices.Equal(d.cols, want) || !d.rows {
		t.Errorf("Describe %+v, want %v", d, want)
	}
	for _, c := range []struct{ id, v, row string }{{"1", "x", "UPDATE|1|a|x|1|101"}, {"9", "y", "INSERT|9|~|y|9|109"}} {
		mustBind(t, s, "", "mq_stmt", c.id, c.v, "100")
		got := mustExec(t, s, "")
		if len(got.sets) != 1 || len(got.sets[0].rows) != 1 || got.tags[len(got.tags)-1] != "MERGE 1" {
			t.Fatalf("%v: sets %+v tags %v", c, got.sets, got.tags)
		}
		var f []string
		for j, v := range got.sets[0].rows[0] {
			if got.sets[0].nils[0][j] {
				v = "~"
			}
			f = append(f, v)
		}
		if g := strings.Join(f, "|"); g != c.row {
			t.Errorf("row %s, want %s", g, c.row)
		}
	}
	mustSync(t, s)
}

// COPY (MERGE ... RETURNING) TO STDOUT sends the rows, and without RETURNING is refused, as is a WITH item that is a MERGE
// without RETURNING.
func TestMergeReturningCopyAndWith(t *testing.T) {
	s := open(t, nil)
	mergeReturningTables(t, s)
	_, err := run(s, "COPY (MERGE INTO mq_t t USING mq_s s ON t.id = s.id WHEN MATCHED THEN DELETE) TO stdout")
	wantErr(t, err, pgerr.FeatureNotSupported, "COPY query must have a RETURNING clause")
	_, err = run(s, "WITH foo AS (MERGE INTO mq_t t USING mq_s s ON t.id = s.id WHEN MATCHED THEN DELETE) SELECT * FROM foo")
	wantErr(t, err, pgerr.FeatureNotSupported, `WITH query "foo" does not have a RETURNING clause`)
	if rows := cells(t, s, "SELECT count(*) FROM mq_t"); rows != "3" {
		t.Errorf("a refused statement changed the table: %s rows", rows)
	}
}

// What the statement does besides returning: FOUND of PL/pgSQL sees the rows that RETURNING gave.
func TestMergeReturningPL(t *testing.T) {
	s := open(t, nil)
	mergeReturningTables(t, s)
	got := mustRun(t, s, `DO $$ DECLARE r record; BEGIN
		MERGE INTO mq_t t USING mq_s s ON t.id = s.id WHEN MATCHED AND s.id = 2 THEN UPDATE SET n = 0 WHEN MATCHED THEN DO NOTHING RETURNING merge_action() AS a, t.id INTO STRICT r;
		RAISE NOTICE '% % %', r.a, r.id, FOUND;
	END $$`)
	if len(got.notices) != 1 || got.notices[0].Message != "UPDATE 2 t" {
		t.Errorf("notices %v", got.notices)
	}
}

// RETURNING also works for a table whose foreign keys are put off for the rows and tested after the last, and for a
// statement that is prepared by name; a key that is broken fails the statement after its rows were produced.
func TestMergeReturningKeysAndPrepare(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE mq_p (id integer PRIMARY KEY)")
	mustRun(t, s, "CREATE TABLE mq_c (id integer PRIMARY KEY, p integer REFERENCES mq_p)")
	mustRun(t, s, "INSERT INTO mq_p VALUES (1), (2)")
	mustRun(t, s, "INSERT INTO mq_c VALUES (1, 1)")
	mustRun(t, s, "PREPARE mq_m (integer, integer) AS MERGE INTO mq_c t USING (SELECT $1 AS id, $2 AS p) s ON t.id = s.id WHEN MATCHED THEN UPDATE SET p = s.p WHEN NOT MATCHED THEN INSERT VALUES (s.id, s.p) RETURNING merge_action(), old.p, new.p")
	if got := cells(t, s, "EXECUTE mq_m (1, 2)"); got != "UPDATE|1|2" {
		t.Errorf("EXECUTE: %s", got)
	}
	if got := cells(t, s, "EXECUTE mq_m (5, 1)"); got != "INSERT|~|1" {
		t.Errorf("EXECUTE: %s", got)
	}
	_, err := run(s, "EXECUTE mq_m (6, 7)")
	wantErr(t, err, pgerr.ForeignKeyViolation, `insert or update on table "mq_c" violates foreign key constraint "mq_c_p_fkey"`)
	if rows := cells(t, s, "SELECT id, p FROM mq_c ORDER BY id"); rows != "1|2;5|1" {
		t.Errorf("rows %s", rows)
	}
}
