package session

import (
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/dml"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// cells is the rows of query as "a|b;c|d", a NULL as "~".
func cells(t *testing.T, s *Session, query string) string {
	t.Helper()
	c := mustRun(t, s, query)
	var rows []string
	for i, r := range c.sets[0].rows {
		f := make([]string, len(r))
		for j, v := range r {
			f[j] = v
			if c.sets[0].nils[i][j] {
				f[j] = "~"
			}
		}
		rows = append(rows, strings.Join(f, "|"))
	}
	return strings.Join(rows, ";")
}

// MERGE changes the target by the first WHEN clause that holds for each row of the join of the target and the source,
// and answers MERGE n with the number of rows that an INSERT, UPDATE or DELETE action changed.
func TestMergeActions(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE mg_t (id integer PRIMARY KEY, v text)")
	mustRun(t, s, "CREATE TABLE mg_s (id integer, v text)")
	mustRun(t, s, "INSERT INTO mg_s VALUES (2, 'B'), (3, 'C'), (4, 'D')")
	for _, c := range []struct{ name, sql, tag, want string }{
		{"update and insert",
			"MERGE INTO mg_t t USING mg_s s ON t.id = s.id WHEN MATCHED THEN UPDATE SET v = s.v WHEN NOT MATCHED THEN INSERT VALUES (s.id, s.v)",
			"MERGE 3", "1|a;2|B;3|C;4|D"},
		{"by source and a delete",
			"MERGE INTO mg_t t USING mg_s s ON t.id = s.id WHEN MATCHED AND s.id = 2 THEN DELETE WHEN MATCHED THEN UPDATE SET v = t.v || s.v WHEN NOT MATCHED BY SOURCE THEN DELETE",
			"MERGE 3", "3|cC"},
		{"do nothing is not counted",
			"MERGE INTO mg_t t USING mg_s s ON t.id = s.id WHEN MATCHED THEN DO NOTHING WHEN NOT MATCHED THEN INSERT (id, v) VALUES (s.id, s.v)",
			"MERGE 1", "1|a;2|b;3|c;4|D"},
		{"the first clause that holds",
			"MERGE INTO mg_t t USING mg_s s ON t.id = s.id WHEN MATCHED AND s.id = 2 THEN DO NOTHING WHEN MATCHED THEN DELETE",
			"MERGE 1", "1|a;2|b"},
		{"no source row",
			"MERGE INTO mg_t t USING (SELECT 1 AS id, 'x' AS v WHERE false) s ON t.id = s.id WHEN MATCHED THEN DELETE WHEN NOT MATCHED THEN INSERT VALUES (s.id, s.v)",
			"MERGE 0", "1|a;2|b;3|c"},
		{"by source update",
			"MERGE INTO mg_t t USING mg_s s ON t.id = s.id WHEN NOT MATCHED BY SOURCE THEN UPDATE SET v = 'gone'",
			"MERGE 1", "1|gone;2|b;3|c"},
		{"a condition that is null is not true",
			"MERGE INTO mg_t t USING mg_s s ON t.id = s.id WHEN MATCHED AND s.id > NULL THEN DELETE WHEN MATCHED THEN UPDATE SET v = upper(t.v)",
			"MERGE 2", "1|a;2|B;3|C"},
		{"a column of the target in the source condition",
			"MERGE INTO mg_t t USING mg_s s ON t.id = s.id AND t.v <> 'b' WHEN MATCHED THEN DELETE WHEN NOT MATCHED THEN INSERT VALUES (s.id + 10, s.v)",
			"MERGE 3", "1|a;2|b;12|B;14|D"},
		{"no alias, and the target as its own source",
			"MERGE INTO mg_t USING mg_t AS o ON mg_t.id = o.id + 1 WHEN MATCHED THEN UPDATE SET v = o.v || mg_t.v",
			"MERGE 2", "1|a;2|ab;3|bc"},
		{"a correlated sub-select in a condition and a value",
			"MERGE INTO mg_t t USING mg_s s ON t.id = s.id WHEN MATCHED AND EXISTS (SELECT 1 FROM mg_s x WHERE x.id = s.id AND x.v <> 'C') THEN UPDATE SET v = (SELECT lower(x.v) FROM mg_s x WHERE x.id = s.id)",
			"MERGE 1", "1|a;2|b;3|c"},
		{"a sub-select in a clause",
			"MERGE INTO mg_t t USING mg_s s ON t.id = s.id WHEN MATCHED AND EXISTS (SELECT 1 FROM mg_s x WHERE x.id = 3) THEN UPDATE SET v = (SELECT max(v) FROM mg_s)",
			"MERGE 2", "1|a;2|D;3|D"},
	} {
		mustRun(t, s, "DELETE FROM mg_t")
		mustRun(t, s, "INSERT INTO mg_t VALUES (1, 'a'), (2, 'b'), (3, 'c')")
		got, err := run(s, c.sql)
		if err != nil || len(got.tags) != 1 || got.tags[0] != c.tag {
			t.Errorf("%s: tags %v, %v, want %s", c.name, got.tags, err, c.tag)
			continue
		}
		if rows := cells(t, s, "SELECT id, v FROM mg_t ORDER BY id"); rows != c.want {
			t.Errorf("%s: rows %s, want %s", c.name, rows, c.want)
		}
	}
}

// A source row that is all NULL is still a source row: with no match it is NOT MATCHED, and a target row is matched or
// not matched by source by whether a source row joined it, which a source of NULLs does not change.
func TestMergeNullSourceRow(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE mg_n (id integer, v text)")
	mustRun(t, s, "INSERT INTO mg_n VALUES (1, 'a')")
	got, err := run(s, `MERGE INTO mg_n t USING (SELECT NULL::integer AS id, NULL::text AS v) s ON t.id = s.id
		WHEN NOT MATCHED BY SOURCE THEN DELETE WHEN NOT MATCHED THEN INSERT VALUES (s.id, s.v)`)
	if err != nil || got.tags[0] != "MERGE 2" {
		t.Fatalf("tags %v, %v, want MERGE 2", got.tags, err)
	}
	if rows := cells(t, s, "SELECT id, v FROM mg_n"); rows != "~|~" {
		t.Errorf("rows %s, want ~|~", rows)
	}
	mustRun(t, s, "DELETE FROM mg_n")
	mustRun(t, s, "INSERT INTO mg_n VALUES (NULL, 'a')")
	got, err = run(s, `MERGE INTO mg_n t USING (SELECT NULL::integer AS id) s ON t.id IS NOT DISTINCT FROM s.id
		WHEN MATCHED THEN UPDATE SET v = 'matched' WHEN NOT MATCHED BY SOURCE THEN DELETE`)
	if err != nil || got.tags[0] != "MERGE 1" {
		t.Fatalf("tags %v, %v, want MERGE 1", got.tags, err)
	}
	if rows := cells(t, s, "SELECT id, v FROM mg_n"); rows != "~|matched" {
		t.Errorf("rows %s, want ~|matched", rows)
	}
}

// A target row that two source rows match is changed once: a second UPDATE or DELETE of it is 21000, and the statement
// changes nothing. A second match that no clause takes, or that DO NOTHING takes, is no error.
func TestMergeCardinality(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE mg_c (id integer, v text)")
	mustRun(t, s, "CREATE TABLE mg_cs (id integer, v text)")
	mustRun(t, s, "INSERT INTO mg_c VALUES (1, 'a')")
	mustRun(t, s, "INSERT INTO mg_cs VALUES (1, 'x'), (1, 'y')")
	for _, sql := range []string{
		"MERGE INTO mg_c t USING mg_cs s ON t.id = s.id WHEN MATCHED THEN UPDATE SET v = s.v",
		"MERGE INTO mg_c t USING mg_cs s ON t.id = s.id WHEN MATCHED THEN DELETE",
		"MERGE INTO mg_c t USING mg_cs s ON t.id = s.id WHEN MATCHED AND s.v = 'x' THEN UPDATE SET v = 'p' WHEN MATCHED THEN DELETE",
	} {
		_, err := run(s, sql)
		pe := wantErr(t, err, pgerr.CardinalityViolation, "MERGE command cannot affect row a second time")
		if pe.Hint != "Ensure that not more than one source row matches any one target row." {
			t.Errorf("%s: hint %q", sql, pe.Hint)
		}
		if rows := cells(t, s, "SELECT id, v FROM mg_c"); rows != "1|a" {
			t.Errorf("%s: rows %s after the error, want 1|a", sql, rows)
		}
	}
	got, err := run(s, "MERGE INTO mg_c t USING mg_cs s ON t.id = s.id WHEN MATCHED AND s.v = 'y' THEN UPDATE SET v = s.v")
	if err != nil || got.tags[0] != "MERGE 1" {
		t.Fatalf("tags %v, %v, want MERGE 1", got.tags, err)
	}
	got, err = run(s, "MERGE INTO mg_c t USING mg_cs s ON t.id = s.id WHEN MATCHED AND s.v = 'x' THEN DO NOTHING WHEN MATCHED THEN UPDATE SET v = 'z'")
	if err != nil || got.tags[0] != "MERGE 1" {
		t.Fatalf("tags %v, %v, want MERGE 1", got.tags, err)
	}
	if rows := cells(t, s, "SELECT id, v FROM mg_c"); rows != "1|z" {
		t.Errorf("rows %s, want 1|z", rows)
	}
}

// A row that breaks a constraint fails the statement with the error of PostgreSQL, the DETAIL included, and the statement
// leaves nothing behind.
func TestMergeConstraints(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE mg_k (id integer PRIMARY KEY, v text NOT NULL, n integer CHECK (n < 10))")
	mustRun(t, s, "CREATE TABLE mg_ks (id integer, v text, n integer)")
	mustRun(t, s, "INSERT INTO mg_k VALUES (1, 'a', 1), (2, 'b', 2)")
	for _, c := range []struct{ name, src, sql, code, msg, detail string }{
		{"unique on insert", "(7, 'x', 3)", "WHEN NOT MATCHED THEN INSERT VALUES (2, s.v, s.n)",
			pgerr.UniqueViolation, `duplicate key value violates unique constraint "mg_k_pkey"`, "Key (id)=(2) already exists."},
		{"unique on update", "(1, 'x', 3)", "WHEN MATCHED THEN UPDATE SET id = 2",
			pgerr.UniqueViolation, `duplicate key value violates unique constraint "mg_k_pkey"`, "Key (id)=(2) already exists."},
		{"not null on insert", "(5, NULL, 3)", "WHEN NOT MATCHED THEN INSERT VALUES (s.id, s.v, s.n)",
			pgerr.NotNullViolation, `null value in column "v" of relation "mg_k" violates not-null constraint`, "Failing row contains (5, null, 3)."},
		{"check on update", "(1, 'x', 30)", "WHEN MATCHED THEN UPDATE SET n = s.n",
			pgerr.CheckViolation, `new row for relation "mg_k" violates check constraint "mg_k_n_check"`, "Failing row contains (1, a, 30)."},
	} {
		mustRun(t, s, "DELETE FROM mg_ks")
		mustRun(t, s, "INSERT INTO mg_ks VALUES "+c.src)
		_, err := run(s, "MERGE INTO mg_k t USING mg_ks s ON t.id = s.id "+c.sql)
		pe := wantErr(t, err, c.code, c.msg)
		if pe.Detail != c.detail {
			t.Errorf("%s: detail %q, want %q", c.name, pe.Detail, c.detail)
		}
		if rows := cells(t, s, "SELECT id, v, n FROM mg_k ORDER BY id"); rows != "1|a|1;2|b|2" {
			t.Errorf("%s: rows %s after the error", c.name, rows)
		}
	}
}

// The foreign keys of the target are tested after the statement, as PostgreSQL does: a row that another row of the
// statement repairs passes, and one that stays broken is 23503.
func TestMergeForeignKeys(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE mg_p (id integer PRIMARY KEY)")
	mustRun(t, s, "CREATE TABLE mg_ch (id integer PRIMARY KEY, pid integer REFERENCES mg_p)")
	mustRun(t, s, "INSERT INTO mg_p VALUES (1)")
	_, err := run(s, "MERGE INTO mg_ch t USING (VALUES (1, 2)) s (id, pid) ON t.id = s.id WHEN NOT MATCHED THEN INSERT VALUES (s.id, s.pid)")
	pe := wantErr(t, err, pgerr.ForeignKeyViolation, `insert or update on table "mg_ch" violates foreign key constraint "mg_ch_pid_fkey"`)
	if pe.Detail != `Key (pid)=(2) is not present in table "mg_p".` {
		t.Errorf("detail %q", pe.Detail)
	}
	_, err = run(s, "MERGE INTO mg_p t USING (VALUES (1)) s (id) ON t.id = s.id WHEN MATCHED THEN DELETE")
	if err != nil {
		t.Fatalf("a parent without a child: %v", err)
	}
	mustRun(t, s, "INSERT INTO mg_p VALUES (1)")
	mustRun(t, s, "INSERT INTO mg_ch VALUES (1, 1)")
	_, err = run(s, "MERGE INTO mg_p t USING (VALUES (1)) s (id) ON t.id = s.id WHEN MATCHED THEN DELETE")
	pe = wantErr(t, err, pgerr.ForeignKeyViolation, `update or delete on table "mg_p" violates foreign key constraint "mg_ch_pid_fkey" on table "mg_ch"`)
	if pe.Detail != `Key (id)=(1) is still referenced from table "mg_ch".` {
		t.Errorf("detail %q", pe.Detail)
	}
	mustRun(t, s, "CREATE TABLE mg_tree (id integer PRIMARY KEY, parent integer REFERENCES mg_tree)")
	got, err := run(s, "MERGE INTO mg_tree t USING (VALUES (2, 1), (1, NULL)) s (id, parent) ON t.id = s.id WHEN NOT MATCHED THEN INSERT VALUES (s.id, s.parent)")
	if err != nil || got.tags[0] != "MERGE 2" {
		t.Fatalf("a child before its parent: tags %v, %v", got.tags, err)
	}
	mustRun(t, s, "CREATE TABLE mg_cas (id integer PRIMARY KEY, parent integer REFERENCES mg_cas ON DELETE CASCADE)")
	_, err = run(s, "MERGE INTO mg_cas t USING (VALUES (1)) s (id) ON t.id = s.id WHEN MATCHED THEN DELETE")
	wantErr(t, err, pgerr.FeatureNotSupported, "MERGE on a table with a foreign key to itself that cascades is not supported in pqlite yet")
}

// MERGE takes parameters, runs from PREPARE, and in a function sets FOUND.
func TestMergeParamsAndFunction(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE mg_f (id integer, v integer)")
	mustRun(t, s, "INSERT INTO mg_f VALUES (1, 10), (2, 20)")
	mustRun(t, s, "PREPARE mg_p (integer, integer) AS MERGE INTO mg_f t USING (SELECT $1 AS id) s ON t.id = s.id WHEN MATCHED THEN UPDATE SET v = t.v + $2 WHEN NOT MATCHED THEN INSERT VALUES (s.id, $2)")
	for _, c := range []struct{ args, tag string }{{"(1, 5)", "MERGE 1"}, {"(3, 7)", "MERGE 1"}} {
		got, err := run(s, "EXECUTE mg_p "+c.args)
		if err != nil || got.tags[0] != c.tag {
			t.Fatalf("EXECUTE mg_p %s: tags %v, %v", c.args, got.tags, err)
		}
	}
	if rows := cells(t, s, "SELECT id, v FROM mg_f ORDER BY id"); rows != "1|15;2|20;3|7" {
		t.Errorf("rows %s", rows)
	}
	mustRun(t, s, `CREATE FUNCTION mg_fn(k integer) RETURNS boolean LANGUAGE plpgsql AS $$
		BEGIN
			MERGE INTO mg_f t USING (SELECT k AS id) s ON t.id = s.id WHEN MATCHED THEN DELETE;
			RETURN FOUND;
		END $$`)
	if got := cells(t, s, "SELECT mg_fn(2), mg_fn(9)"); got != "t|f" {
		t.Errorf("mg_fn: %s, want t|f", got)
	}
}

// A volatile source is read once: the sequence is drawn once for each source row.
func TestMergeVolatileSource(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE SEQUENCE mg_seq")
	mustRun(t, s, "CREATE TABLE mg_v (id integer, v text)")
	mustRun(t, s, "INSERT INTO mg_v VALUES (1, 'a')")
	got, err := run(s, "MERGE INTO mg_v t USING (SELECT nextval('mg_seq') AS n, g FROM (VALUES (1), (2), (3)) v (g)) s ON t.id = s.g WHEN MATCHED THEN UPDATE SET v = s.n::text WHEN NOT MATCHED THEN INSERT VALUES (s.g, s.n::text)")
	if err != nil || got.tags[0] != "MERGE 3" {
		t.Fatalf("tags %v, %v", got.tags, err)
	}
	if rows := cells(t, s, "SELECT id, v FROM mg_v ORDER BY id"); rows != "1|1;2|2;3|3" {
		t.Errorf("rows %s", rows)
	}
	if v := cells(t, s, "SELECT last_value FROM mg_seq"); v != "3" {
		t.Errorf("sequence at %s, want 3", v)
	}
}

// A source that is a join has columns of the same name in both of its items.
func TestMergeJoinSource(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE mg_j (id integer, v text)")
	mustRun(t, s, "CREATE TABLE mg_ja (id integer, v text)")
	mustRun(t, s, "CREATE TABLE mg_jb (id integer, v text)")
	mustRun(t, s, "INSERT INTO mg_j VALUES (1, 'old')")
	mustRun(t, s, "INSERT INTO mg_ja VALUES (1, 'a1'), (2, 'a2')")
	mustRun(t, s, "INSERT INTO mg_jb VALUES (1, 'b1'), (2, 'b2')")
	got, err := run(s, "MERGE INTO mg_j t USING (mg_ja a JOIN mg_jb b ON a.id = b.id) ON t.id = a.id WHEN MATCHED THEN UPDATE SET v = a.v || b.v WHEN NOT MATCHED THEN INSERT VALUES (b.id, b.v || a.v)")
	if err != nil || got.tags[0] != "MERGE 2" {
		t.Fatalf("tags %v, %v", got.tags, err)
	}
	if rows := cells(t, s, "SELECT id, v FROM mg_j ORDER BY id"); rows != "1|a1b1;2|b2a2" {
		t.Errorf("rows %s", rows)
	}
}

// What MERGE cannot do yet is 0A000: a WITH clause, and in RETURNING a
// sub-select of the target and a whole row of OLD or NEW.
func TestMergeRefusals(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE mg_r (id integer, v text)")
	for _, c := range []struct{ sql, msg string }{
		{"MERGE INTO mg_r t USING mg_r s ON t.id = s.id WHEN MATCHED THEN DELETE RETURNING (SELECT max(v) FROM mg_r)", "a sub-select of the target in the RETURNING list of a MERGE"},
		{"MERGE INTO mg_r t USING mg_r s ON t.id = s.id WHEN MATCHED THEN DELETE RETURNING old", "whole-row reference"},
		{"WITH w AS (SELECT 1 AS id) MERGE INTO mg_r t USING w s ON t.id = s.id WHEN MATCHED THEN DELETE", "WITH in MERGE"},
		{"MERGE INTO mg_r t USING mg_r s ON t.id = s.id WHEN MATCHED THEN UPDATE SET v = (SELECT max(v) FROM mg_r)", "a sub-select of the target in a MERGE action"},
	} {
		_, err := run(s, c.sql)
		wantErr(t, err, pgerr.FeatureNotSupported, c.msg+" is not supported in pqlite yet")
	}
}

// MERGE through the extended protocol: Parse with a parameter, Bind, Execute, and the tag MERGE n.
func TestMergeExtended(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE mg_e (id integer, v text)")
	mustRun(t, s, "INSERT INTO mg_e VALUES (1, 'a')")
	mustParse(t, s, "mg_e_stmt", "MERGE INTO mg_e t USING (SELECT $1::integer AS id) s ON t.id = s.id WHEN MATCHED THEN UPDATE SET v = $2 WHEN NOT MATCHED THEN INSERT VALUES (s.id, $2)")
	for _, c := range []struct{ id, v string }{{"1", "x"}, {"2", "y"}} {
		mustBind(t, s, "", "mg_e_stmt", c.id, c.v)
		got := mustExec(t, s, "")
		if len(got.tags) != 1 || got.tags[0] != "MERGE 1" {
			t.Fatalf("tags %v, want MERGE 1", got.tags)
		}
	}
	mustSync(t, s)
	if rows := cells(t, s, "SELECT id, v FROM mg_e ORDER BY id"); rows != "1|x;2|y" {
		t.Errorf("rows %s", rows)
	}
}

// A foreign key with RESTRICT is tested for each row and never put off: the key that a row had is referenced, whatever
// another row of the statement becomes (ri_restrict, ri_triggers.c:733), 23001 where NO ACTION is 23503.
func TestMergeRestrict(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE mr_p (id integer PRIMARY KEY)")
	mustRun(t, s, "CREATE TABLE mr_c (id integer PRIMARY KEY, pid integer REFERENCES mr_p ON DELETE RESTRICT ON UPDATE RESTRICT)")
	mustRun(t, s, "INSERT INTO mr_p VALUES (1), (2)")
	mustRun(t, s, "INSERT INTO mr_c VALUES (1, 1)")
	const msg = `update or delete on table "mr_p" violates RESTRICT setting of foreign key constraint "mr_c_pid_fkey" on table "mr_c"`
	for _, q := range []string{
		"MERGE INTO mr_p t USING (VALUES (1, 5), (2, 1)) s (id, n) ON t.id = s.id WHEN MATCHED THEN UPDATE SET id = s.n",
		"MERGE INTO mr_p t USING (VALUES (1)) s (id) ON t.id = s.id WHEN MATCHED THEN DELETE",
	} {
		_, err := run(s, q)
		pe := wantErr(t, err, pgerr.RestrictViolation, msg)
		if pe.Detail != `Key (id)=(1) is referenced from table "mr_c".` {
			t.Errorf("%s: detail %q", q, pe.Detail)
		}
	}
	if rows := cells(t, s, "SELECT id FROM mr_p ORDER BY id"); rows != "1;2" {
		t.Errorf("rows after the failures: %s", rows)
	}
	got, err := run(s, "MERGE INTO mr_p t USING (VALUES (2)) s (id) ON t.id = s.id WHEN MATCHED THEN DELETE")
	if err != nil || got.tags[0] != "MERGE 1" {
		t.Errorf("a row that nothing references: tags %v, %v", got.tags, err)
	}
	// A table that is also a child needs its keys put off, which RESTRICT does not allow.
	mustRun(t, s, "CREATE TABLE mr_x (id integer PRIMARY KEY, up integer REFERENCES mr_x)")
	mustRun(t, s, "CREATE TABLE mr_y (id integer PRIMARY KEY, xid integer REFERENCES mr_x ON DELETE RESTRICT)")
	_, err = run(s, "MERGE INTO mr_x t USING (VALUES (1, NULL::integer)) s (id, up) ON t.id = s.id WHEN NOT MATCHED THEN INSERT VALUES (s.id, s.up) WHEN MATCHED THEN DELETE")
	wantErr(t, err, pgerr.FeatureNotSupported, "a foreign key with RESTRICT in a MERGE on a table whose other foreign keys are put off is not supported in pqlite yet")
}

// A sub-select of a table that the cascades of the foreign keys change, and a SQL function that may read one, would see
// the rows that SQLite has carried the change to, where PostgreSQL carries it at the end of the statement: 0A000.
func TestMergeCascadeReads(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE mk_p (id integer PRIMARY KEY, v integer)")
	mustRun(t, s, "CREATE TABLE mk_c (id integer PRIMARY KEY, pid integer REFERENCES mk_p ON DELETE CASCADE ON UPDATE CASCADE)")
	mustRun(t, s, "INSERT INTO mk_p VALUES (1, 0), (2, 0), (3, 0)")
	mustRun(t, s, "INSERT INTO mk_c VALUES (1, 1), (2, 1), (3, 2), (4, 3)")
	mustRun(t, s, "CREATE FUNCTION mk_stable() RETURNS bigint LANGUAGE sql STABLE AS 'SELECT count(*) FROM mk_p'")
	mustRun(t, s, "CREATE FUNCTION mk_vol() RETURNS bigint LANGUAGE sql VOLATILE AS 'SELECT count(*) FROM mk_p'")
	for _, c := range []struct{ sql, msg string }{
		{"MERGE INTO mk_p t USING (VALUES (1)) s (id) ON t.id = s.id WHEN MATCHED THEN DELETE WHEN NOT MATCHED THEN DO NOTHING WHEN NOT MATCHED BY SOURCE THEN UPDATE SET v = (SELECT count(*) FROM mk_c)",
			"a sub-select of a table that a foreign key of the target changes in a MERGE action"},
		{"MERGE INTO mk_p t USING (VALUES (1)) s (id) ON t.id = s.id WHEN MATCHED THEN UPDATE SET id = t.id + 10, v = (SELECT count(*) FROM mk_c)",
			"a sub-select of a table that a foreign key of the target changes in a MERGE action"},
		{"MERGE INTO mk_p t USING (VALUES (1)) s (id) ON t.id = s.id WHEN MATCHED THEN UPDATE SET v = mk_stable()",
			"calling a STABLE or IMMUTABLE SQL function in a MERGE action"},
		{"MERGE INTO mk_p t USING (VALUES (1)) s (id) ON t.id = s.id WHEN MATCHED THEN UPDATE SET v = mk_vol()",
			"calling a SQL function in a MERGE on a table whose foreign keys change others"},
	} {
		_, err := run(s, c.sql)
		wantErr(t, err, pgerr.FeatureNotSupported, c.msg+" is not supported in pqlite yet")
	}
	// Without a cascade a volatile function sees what the statement has written, as in PostgreSQL.
	mustRun(t, s, "CREATE TABLE mk_n (id integer PRIMARY KEY, v bigint)")
	mustRun(t, s, "INSERT INTO mk_n VALUES (1, 0), (2, 0)")
	mustRun(t, s, "CREATE FUNCTION mk_cnt() RETURNS bigint LANGUAGE sql VOLATILE AS 'SELECT count(*) FROM mk_n'")
	got, err := run(s, "MERGE INTO mk_n t USING (VALUES (1), (2)) s (id) ON t.id = s.id WHEN MATCHED AND s.id = 1 THEN DELETE WHEN MATCHED THEN UPDATE SET v = mk_cnt()")
	if err != nil || got.tags[0] != "MERGE 2" {
		t.Fatalf("a volatile function: tags %v, %v", got.tags, err)
	}
	if rows := cells(t, s, "SELECT id, v FROM mk_n"); rows != "2|1" {
		t.Errorf("rows %s", rows)
	}
}

// A target that its own deletes or updates reach through the cascades of other tables has rows that vanish while the
// statement runs, which PostgreSQL carries out at its end: 0A000.
func TestMergeCascadeCycle(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE mc_t (id integer PRIMARY KEY, pid integer)")
	mustRun(t, s, "CREATE TABLE mc_p (id integer PRIMARY KEY, tid integer REFERENCES mc_t ON DELETE CASCADE)")
	mustRun(t, s, "ALTER TABLE mc_t ADD FOREIGN KEY (pid) REFERENCES mc_p ON DELETE CASCADE")
	_, err := run(s, "MERGE INTO mc_t t USING (VALUES (1)) s (id) ON t.id = s.id WHEN MATCHED THEN UPDATE SET pid = NULL")
	if err != nil {
		t.Errorf("an update that cascades nothing: %v", err)
	}
	_, err = run(s, "MERGE INTO mc_t t USING (VALUES (1)) s (id) ON t.id = s.id WHEN MATCHED THEN DELETE")
	wantErr(t, err, pgerr.FeatureNotSupported, "MERGE on a table that the cascades of its own foreign keys reach is not supported in pqlite yet")
	_, err = run(s, "MERGE INTO mc_t t USING (VALUES (1)) s (id) ON t.id = s.id WHEN NOT MATCHED THEN INSERT VALUES (s.id, NULL)")
	if err != nil {
		t.Errorf("an insert reaches nothing: %v", err)
	}
}

// The keys that SQLite put off are tested only if it counted a violation, and only those of the target.
func TestMergeKeysProbe(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE mq_p (id integer PRIMARY KEY)")
	mustRun(t, s, "CREATE TABLE mq_c (id integer PRIMARY KEY, pid integer REFERENCES mq_p)")
	mustRun(t, s, "INSERT INTO mq_p VALUES (1)")
	before := dml.Probes.Load()
	if _, err := run(s, "MERGE INTO mq_c t USING (VALUES (1, 1)) s (id, pid) ON t.id = s.id WHEN NOT MATCHED THEN INSERT VALUES (s.id, s.pid)"); err != nil {
		t.Fatal(err)
	}
	if n := dml.Probes.Load() - before; n != 0 {
		t.Errorf("a MERGE that breaks no key probed the keys %d times", n)
	}
	_, err := run(s, "MERGE INTO mq_c t USING (VALUES (2, 9)) s (id, pid) ON t.id = s.id WHEN NOT MATCHED THEN INSERT VALUES (s.id, s.pid)")
	wantErr(t, err, pgerr.ForeignKeyViolation, `insert or update on table "mq_c" violates foreign key constraint "mq_c_pid_fkey"`)
}

// The target rows that MERGE has changed are kept for the 21000 test, 24 bytes each, within pqlite.statement_mem.
func TestMergeTouchedMem(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE mm_t (a integer PRIMARY KEY, b text)")
	mustRun(t, s, "INSERT INTO mm_t VALUES (1, 'x')")
	for range 13 {
		mustRun(t, s, "INSERT INTO mm_t SELECT a + (SELECT count(*) FROM mm_t), b FROM mm_t")
	}
	const merge = "MERGE INTO mm_t t USING mm_t s ON t.a = s.a WHEN MATCHED THEN UPDATE SET b = s.b || 'y'"
	mustRun(t, s, "SET pqlite.statement_mem = '64kB'")
	_, err := run(s, merge)
	wantErr(t, err, pgerr.OutOfMemory, "out of memory")
	if got := mustRun(t, s, "SELECT count(*) FROM mm_t WHERE b = 'x'").sets[0].rows[0][0]; got != "8192" {
		t.Errorf("rows unchanged after the failure: %s, want 8192", got)
	}
	mustRun(t, s, "RESET pqlite.statement_mem")
	if got := mustRun(t, s, merge); got.tags[0] != "MERGE 8192" {
		t.Errorf("tags %v with the default limit, want MERGE 8192", got.tags)
	}
}

// The rows of RETURNING are not counted against pqlite.statement_mem, as those of an UPDATE are not: 8,192 rows of about
// 50 bytes with the 24 bytes of each target row pass a limit that the target rows alone leave 100 kB of.
func TestMergeReturningMem(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE mm_r (a integer PRIMARY KEY, b text)")
	mustRun(t, s, "INSERT INTO mm_r VALUES (1, 'x')")
	for range 13 {
		mustRun(t, s, "INSERT INTO mm_r SELECT a + (SELECT count(*) FROM mm_r), b FROM mm_r")
	}
	mustRun(t, s, "SET pqlite.statement_mem = '300kB'")
	got := mustRun(t, s, "MERGE INTO mm_r t USING mm_r s ON t.a = s.a WHEN MATCHED THEN UPDATE SET b = s.b || 'y' RETURNING t.a, t.b, merge_action()")
	if n := len(got.sets[0].rows); n != 8192 || got.tags[0] != "MERGE 8192" {
		t.Errorf("%d rows, tags %v, want 8192 and MERGE 8192", n, got.tags)
	}
}

// The join of MERGE has the clauses that do something to say which rows it keeps: a DO NOTHING clause does not make
// it an outer join (transform_MERGE_to_join, prepjointree.c:222), so a source row that no clause takes is not
// evaluated.
func TestMergeJoinIgnoresDoNothing(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE mj_t (a integer, b integer)")
	mustRun(t, s, "CREATE TABLE mj_s (x integer)")
	mustRun(t, s, "INSERT INTO mj_t VALUES (1, 1)")
	mustRun(t, s, "INSERT INTO mj_s VALUES (1), (0)")
	for _, c := range []struct{ sql, tag string }{
		{"MERGE INTO mj_t USING mj_s s ON mj_t.a = s.x WHEN MATCHED THEN UPDATE SET b = 9 WHEN NOT MATCHED AND 10 / s.x > 1 THEN DO NOTHING", "MERGE 1"},
		{"MERGE INTO mj_t USING mj_s s ON mj_t.a = s.x WHEN MATCHED THEN UPDATE SET b = 8 WHEN NOT MATCHED BY SOURCE AND 10 / mj_t.a > 1 THEN DO NOTHING", "MERGE 1"},
	} {
		got, err := run(s, c.sql)
		if err != nil || got.tags[0] != c.tag {
			t.Errorf("%s: tags %v, %v", c.sql, got.tags, err)
		}
	}
}

// A MERGE with clauses for both kinds of NOT MATCHED reads the join in two parts (Merge.Unmatched): each row of it is
// taken once, a target row that several source rows match is not also a row of the target that nothing matched, and a
// volatile source is evaluated once for each source row.
func TestMergeFullJoin(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE mf_t (id integer, v text)")
	mustRun(t, s, "INSERT INTO mf_t VALUES (1, 'a'), (2, 'b'), (2, 'b2'), (3, 'c')")
	mustRun(t, s, "CREATE SEQUENCE mf_seq")
	got, err := run(s, "MERGE INTO mf_t t USING (SELECT x, nextval('mf_seq') AS n FROM (VALUES (2), (4), (5)) AS q (x)) s ON t.id = s.x "+
		"WHEN MATCHED THEN DO NOTHING WHEN NOT MATCHED BY SOURCE THEN UPDATE SET v = v || '!' WHEN NOT MATCHED THEN INSERT VALUES (s.x * 10, s.n::text)")
	if err != nil || got.tags[0] != "MERGE 4" {
		t.Fatalf("tags %v, %v", got.tags, err)
	}
	if rows := cells(t, s, "SELECT id, v FROM mf_t ORDER BY id, v"); rows != "1|a!;2|b;2|b2;3|c!;40|2;50|3" {
		t.Errorf("rows %s", rows)
	}
	if n := cells(t, s, "SELECT last_value FROM mf_seq"); n != "3" {
		t.Errorf("the source was evaluated until %s, want 3", n)
	}
}

// The keys of the tables that the cascades of the target reach are tested after the last row as well: a cascaded key
// that breaks another key of the table below is 23503 on that table.
func TestMergeCascadedKeys(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE mx_rp (id integer PRIMARY KEY)")
	mustRun(t, s, "CREATE TABLE mx_g (k integer PRIMARY KEY)")
	mustRun(t, s, "CREATE TABLE mx_t (k integer PRIMARY KEY, r integer REFERENCES mx_rp)")
	mustRun(t, s, "CREATE TABLE mx_c (id integer PRIMARY KEY, x integer REFERENCES mx_t (k) ON UPDATE CASCADE REFERENCES mx_g (k))")
	mustRun(t, s, "INSERT INTO mx_rp VALUES (1)")
	mustRun(t, s, "INSERT INTO mx_g VALUES (1)")
	mustRun(t, s, "INSERT INTO mx_t VALUES (1, 1)")
	mustRun(t, s, "INSERT INTO mx_c VALUES (1, 1)")
	_, err := run(s, "MERGE INTO mx_t t USING (VALUES (1)) s (k) ON t.k = s.k WHEN MATCHED THEN UPDATE SET k = 5")
	pe := wantErr(t, err, pgerr.ForeignKeyViolation, `insert or update on table "mx_c" violates foreign key constraint "mx_c_x_fkey1"`)
	if pe.Detail != `Key (x)=(5) is not present in table "mx_g".` {
		t.Errorf("detail %q", pe.Detail)
	}
	if rows := cells(t, s, "SELECT k FROM mx_t UNION ALL SELECT x FROM mx_c"); rows != "1;1" {
		t.Errorf("rows after the failure: %s", rows)
	}
	// The same where the target is no child, so that nothing else puts its keys off.
	mustRun(t, s, "CREATE TABLE mx_t2 (k integer PRIMARY KEY)")
	mustRun(t, s, "CREATE TABLE mx_c2 (id integer PRIMARY KEY, x integer REFERENCES mx_t2 (k) ON UPDATE CASCADE REFERENCES mx_g (k))")
	mustRun(t, s, "INSERT INTO mx_t2 VALUES (1)")
	mustRun(t, s, "INSERT INTO mx_c2 VALUES (1, 1)")
	_, err = run(s, "MERGE INTO mx_t2 t USING (VALUES (1)) s (k) ON t.k = s.k WHEN MATCHED THEN UPDATE SET k = 5")
	wantErr(t, err, pgerr.ForeignKeyViolation, `insert or update on table "mx_c2" violates foreign key constraint "mx_c2_x_fkey1"`)
	if rows := cells(t, s, "SELECT k FROM mx_t2 UNION ALL SELECT x FROM mx_c2"); rows != "1;1" {
		t.Errorf("rows after the failure: %s", rows)
	}
}
