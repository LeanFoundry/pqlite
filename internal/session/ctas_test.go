package session

import (
	"fmt"
	"slices"
	"testing"
)

// CREATE TABLE AS and SELECT INTO make a table of the columns of the query and fill it (ExecCreateTableAs,
// createas.c:222).
func TestCreateTableAs(t *testing.T) {
	s := open(t, nil)
	runAll(t, s, "CREATE TABLE cs (id int PRIMARY KEY, t text, n numeric(6,2), v varchar(5), d date)",
		"INSERT INTO cs VALUES (1, 'a', 1.5, 'abc', '2026-01-02'), (2, NULL, NULL, NULL, NULL), (3, 'c', 3, 'xyz', '2026-03-04')")
	for _, c := range []struct{ sql, tag string }{
		{"CREATE TABLE c1 AS SELECT * FROM cs WHERE id < 3", "SELECT 2"},
		{"CREATE TABLE c2 (x, y) AS SELECT id * 10, upper(t) FROM cs ORDER BY id", "SELECT 3"},
		{"CREATE TABLE c3 AS SELECT id FROM cs WITH NO DATA", "CREATE TABLE AS"},
		{"CREATE TABLE IF NOT EXISTS c1 AS SELECT 1", "CREATE TABLE AS"},
		{"CREATE TABLE c4 AS VALUES (1, 'x'), (2, 'y')", "SELECT 2"},
		{"CREATE TABLE c6 AS SELECT count(*) AS cnt, max(n) AS mx FROM cs", "SELECT 1"},
		{"SELECT id, t INTO c7 FROM cs WHERE id = 3", "SELECT 1"},
		{"CREATE TEMP TABLE c8 AS SELECT id FROM cs", "SELECT 3"},
		{"CREATE TABLE c9 AS SELECT 'lit' AS l, NULL AS nul, 1.5 AS num, v::varchar(3) AS v3, now()::date - now()::date AS z FROM cs LIMIT 1", "SELECT 1"},
	} {
		if got := mustRun(t, s, c.sql); got.tags[0] != c.tag {
			t.Errorf("%s: tag %q, want %q", c.sql, got.tags[0], c.tag)
		}
	}
	for _, c := range []struct{ sql, want string }{
		{"SELECT * FROM c1 ORDER BY id", "1|a|1.50|abc|2026-01-02;2|<null>|<null>|<null>|<null>"},
		{"SELECT * FROM c2 ORDER BY x", "10|A;20|<null>;30|C"},
		{"SELECT count(*) FROM c3", "0"},
		{"SELECT * FROM c4 ORDER BY 1", "1|x;2|y"},
		{"SELECT * FROM c6", "3|3.00"},
		{"SELECT * FROM c7", "3|c"},
		{"SELECT count(*) FROM c8", "3"},
	} {
		if got := rowsJoined(t, s, c.sql); got != c.want {
			t.Errorf("%s = %q, want %q", c.sql, got, c.want)
		}
	}
	const attrs = "SELECT attname || ':' || format_type(atttypid, atttypmod) || ':' || attnotnull FROM pg_attribute WHERE attrelid = '%s'::regclass AND attnum > 0 ORDER BY attnum"
	for _, c := range []struct {
		table string
		want  []string
	}{
		{"c1", []string{"id:integer:false", "t:text:false", "n:numeric(6,2):false", "v:character varying(5):false", "d:date:false"}},
		{"c2", []string{"x:integer:false", "y:text:false"}},
		{"c4", []string{"column1:integer:false", "column2:text:false"}},
		{"c9", []string{"l:text:false", "nul:text:false", "num:numeric:false", "v3:character varying(3):false", "z:integer:false"}},
	} {
		if got := rowsOf(t, s, fmt.Sprintf(attrs, c.table)); !slices.Equal(got, c.want) {
			t.Errorf("columns of %s: %v, want %v", c.table, got, c.want)
		}
	}
	wantOne(t, s, "SELECT count(*) FROM pg_class WHERE relname = 'c8' AND relpersistence = 't'", "1")
	// A table of CREATE TABLE AS keeps no key of its source.
	wantOne(t, s, "SELECT count(*) FROM pg_constraint WHERE conrelid = 'c1'::regclass", "0")
}

func TestCreateTableAsErrors(t *testing.T) {
	s := open(t, nil)
	runAll(t, s, "CREATE TABLE ce (id int, t text)", "INSERT INTO ce VALUES (1, 'a')", "CREATE TABLE ce2 AS SELECT 1 AS one")
	for _, c := range []struct{ sql, code, msg string }{
		{"CREATE TABLE ce2 AS SELECT 1", "42P07", `relation "ce2" already exists`},
		{"SELECT 1 INTO ce2", "42P07", `relation "ce2" already exists`},
		{"CREATE TABLE ce3 AS SELECT 1 AS a, 1 AS a", "42701", `column "a" specified more than once`},
		{"CREATE TABLE ce3 (a, b, c) AS SELECT 1, 2", "42601", "too many column names were specified"},
		{"CREATE TABLE ce3 AS SELECT nosuch FROM ce", "42703", `column "nosuch" does not exist`},
		{"CREATE TABLE ce3 AS SELECT 1/0", "22012", "division by zero"},
		{"CREATE TABLE ce3 AS SELECT ce FROM ce", "0A000", "this form of CREATE TABLE AS is not supported in pqlite yet"},
		{"CREATE TABLE ce3 AS SELECT ROW(1, 2) AS w", "42P16", `column "w" has pseudo-type record`},
		{"CREATE TABLE ce3 (a) AS SELECT ROW(1, 2)", "42P16", `column "a" has pseudo-type record`},
		{"CREATE TABLE ce3 AS EXECUTE nosuch", "0A000", "this form of CREATE TABLE AS is not supported in pqlite yet"},
		{"CREATE MATERIALIZED VIEW ce3 AS SELECT 1", "0A000", "CREATE MATERIALIZED VIEW is not supported in pqlite yet"},
		{"SELECT 1 INTO ce3 UNION SELECT 2", "0A000", "SELECT ... INTO is not supported in pqlite yet"},
	} {
		wantSQLErr(t, s, c.sql, c.code, c.msg)
	}
	// A statement that fails leaves no table behind, the one that fails while it fills it too.
	wantOne(t, s, "SELECT count(*) FROM pg_class WHERE relname = 'ce3'", "0")
	// IF NOT EXISTS skips with a NOTICE and leaves the table as it is.
	c := mustRun(t, s, "CREATE TABLE IF NOT EXISTS ce AS SELECT 1")
	if len(c.notices) != 1 || c.notices[0].Message != `relation "ce" already exists, skipping` || c.notices[0].Code != "42P07" {
		t.Errorf("notices %+v", c.notices)
	}
	wantOne(t, s, "SELECT count(*) FROM ce", "1")
	// SELECT INTO with a temp table that shadows the name: the rows go into the new table.
	runAll(t, s, "CREATE TEMP TABLE shadow (x int)", "CREATE TABLE public.shadow AS SELECT 7 AS y")
	wantOne(t, s, "SELECT count(*) FROM pg_temp.shadow", "0")
	wantOne(t, s, "SELECT y FROM public.shadow", "7")
}

// The table, its rows and its tag follow the transaction.
func TestCreateTableAsTransaction(t *testing.T) {
	s := open(t, nil)
	runAll(t, s, "BEGIN", "CREATE TABLE ct1 AS SELECT 1 AS one")
	wantOne(t, s, "SELECT one FROM ct1", "1")
	mustRun(t, s, "ROLLBACK")
	wantOne(t, s, "SELECT count(*) FROM pg_class WHERE relname = 'ct1'", "0")
	runAll(t, s, "BEGIN", "CREATE TABLE ct2 AS SELECT 1 AS one", "SAVEPOINT sp", "CREATE TEMP TABLE ct3 AS SELECT 2 AS two", "ROLLBACK TO sp")
	wantOne(t, s, "SELECT count(*) FROM pg_class WHERE relname IN ('ct2', 'ct3')", "1")
	mustRun(t, s, "COMMIT")
	wantOne(t, s, "SELECT one FROM ct2", "1")
	// A table in a read-only transaction is refused with the tag of the statement.
	mustRun(t, s, "BEGIN READ ONLY")
	wantSQLErr(t, s, "CREATE TABLE ct4 AS SELECT 1", "25006", "cannot execute CREATE TABLE AS in a read-only transaction")
	mustRun(t, s, "ROLLBACK")
	mustRun(t, s, "BEGIN READ ONLY")
	wantSQLErr(t, s, "SELECT 1 INTO ct4", "25006", "cannot execute SELECT INTO in a read-only transaction")
	mustRun(t, s, "ROLLBACK")
}

// The collation of the expression is the collation of the column.
func TestCreateTableAsCollation(t *testing.T) {
	s := open(t, nil)
	runAll(t, s, `CREATE TABLE cc AS SELECT 'a' COLLATE "C" AS c, 'b' AS d`)
	got := rowsOf(t, s, "SELECT attname || ':' || attcollation FROM pg_attribute WHERE attrelid = 'cc'::regclass AND attnum > 0 ORDER BY attnum")
	if !slices.Equal(got, []string{"c:950", "d:100"}) {
		t.Errorf("collations %v", got)
	}
}

// CREATE TABLE AS over the extended protocol describes no rows and answers with its own tag.
func TestCreateTableAsExtended(t *testing.T) {
	s := open(t, nil)
	mustParse(t, s, "ctas", "CREATE TABLE cx AS SELECT 1 AS one UNION ALL SELECT 2")
	if d := describe(t, s, "ctas"); d.rows || len(d.cols) != 0 {
		t.Errorf("Describe = %+v", d)
	}
	mustBind(t, s, "", "ctas")
	if c := mustExec(t, s, ""); len(c.tags) != 1 || c.tags[0] != "SELECT 2" {
		t.Errorf("tags %v", c.tags)
	}
	mustSync(t, s)
	wantOne(t, s, "SELECT count(*) FROM cx", "2")
	mustParse(t, s, "sinto", "SELECT 3 AS three INTO cy")
	mustBind(t, s, "", "sinto")
	if c := mustExec(t, s, ""); len(c.tags) != 1 || c.tags[0] != "SELECT 1" {
		t.Errorf("tags %v", c.tags)
	}
	mustSync(t, s)
	wantOne(t, s, "SELECT three FROM cy", "3")
}

// Parse infers the parameters of the query, Bind gives them values, and Execute fills the table with them.
func TestCreateTableAsParameters(t *testing.T) {
	s := open(t, nil)
	mustParse(t, s, "xt4", "CREATE TABLE xt4 AS SELECT $1::int AS a, $2 || 'x' AS b")
	if d := describe(t, s, "xt4"); !slices.Equal(d.types, []uint32{23, 25}) || d.rows {
		t.Errorf("Describe = %+v, want parameters int4 and text and no rows", d)
	}
	mustBind(t, s, "", "xt4", "7", "y")
	if c := mustExec(t, s, ""); len(c.tags) != 1 || c.tags[0] != "SELECT 1" {
		t.Errorf("tags %v", c.tags)
	}
	mustSync(t, s)
	wantOne(t, s, "SELECT a || b FROM xt4", "7yx")
	mustParse(t, s, "xi", "SELECT $1::int AS a INTO xt5", 23)
	mustBind(t, s, "", "xi", "8")
	mustExec(t, s, "")
	mustSync(t, s)
	wantOne(t, s, "SELECT a FROM xt5", "8")
	// An error of the analysis comes from Parse.
	if err := parse(s, "xe", "CREATE TABLE xt6 AS SELECT nosuch"); err == nil || errOf(t, err).Code != "42703" {
		t.Errorf("Parse of a bad query: %v", err)
	}
}

// PREPARE of a SELECT INTO is refused, and nothing is created.
func TestPrepareSelectIntoRefused(t *testing.T) {
	s := open(t, nil)
	wantSQLErr(t, s, "PREPARE ppi AS SELECT 1 INTO pi1", "0A000", "this form of PREPARE is not supported in pqlite yet")
	wantOne(t, s, "SELECT count(*) FROM pg_class WHERE relname = 'pi1'", "0")
}

// The errors of the table carry no position: the server has no parse state where it makes it.
func TestCreateTableAsNoPosition(t *testing.T) {
	s := open(t, nil)
	for _, sql := range []string{"CREATE TABLE nosuch.q4 AS SELECT 1", "CREATE TEMP TABLE public.q4 AS SELECT 1"} {
		_, err := run(s, sql)
		if err == nil {
			t.Fatalf("%s: no error", sql)
		}
		if pe := errOf(t, err); pe.Position != 0 {
			t.Errorf("%s: %s %q has position %d", sql, pe.Code, pe.Message, pe.Position)
		}
	}
}

// The rows come from the query as it was analyzed before the table existed: a name that the query shares with the new
// table is the old one, whatever the search path then finds first.
func TestCreateTableAsSourceBeforeTable(t *testing.T) {
	s := open(t, nil)
	runAll(t, s, "CREATE TABLE r (a int)", "INSERT INTO r VALUES (1), (2), (3)", "CREATE SCHEMA sc")
	for _, c := range []struct{ sql, tag string }{
		{"CREATE TEMP TABLE r AS SELECT * FROM r", "SELECT 3"},
		{"CREATE TEMP TABLE rr AS SELECT a + 1 AS b FROM pg_temp.r", "SELECT 3"},
		{"SET search_path = sc, public, pg_temp", "SET"},
		{"CREATE TABLE r AS SELECT a + 100 AS a FROM r", "SELECT 3"},
		{"SELECT a INTO r2 FROM r", "SELECT 3"},
	} {
		if got := mustRun(t, s, c.sql); got.tags[0] != c.tag {
			t.Errorf("%s: tag %q, want %q", c.sql, got.tags[0], c.tag)
		}
	}
	wantOne(t, s, "SELECT sum(a) FROM sc.r", "306")
	wantOne(t, s, "SELECT sum(a) FROM pg_temp.r", "6")
	wantOne(t, s, "SELECT sum(a) FROM sc.r2", "306")
	mustRun(t, s, "RESET search_path")
	runAll(t, s, "CREATE TEMP TABLE tt (a int)", "INSERT INTO tt VALUES (5)")
	if got := mustRun(t, s, "CREATE TABLE public.tt AS SELECT a FROM tt"); got.tags[0] != "SELECT 1" {
		t.Errorf("tag %q", got.tags[0])
	}
	wantOne(t, s, "SELECT a FROM public.tt", "5")
}

// A warning of the analysis comes once, and the query may modify data or lock rows.
func TestCreateTableAsQueryForms(t *testing.T) {
	s := open(t, nil)
	c := mustRun(t, s, "CREATE TABLE w1 AS SELECT now()::timestamptz(7) AS t")
	if len(c.notices) != 1 || c.notices[0].Severity != "WARNING" {
		t.Errorf("notices %+v, want one warning", c.notices)
	}
	runAll(t, s, "CREATE TABLE t26 (z int)")
	wantSQLErr(t, s, "CREATE TABLE t27 AS WITH d AS (INSERT INTO t26 VALUES (5) RETURNING z) SELECT * FROM d", "0A000",
		"a WITH query that modifies data in CREATE TABLE AS is not supported in pqlite yet")
	wantOne(t, s, "SELECT count(*) FROM t26", "0")
	wantOne(t, s, "SELECT count(*) FROM pg_class WHERE relname = 't27'", "0")
	runAll(t, s, "CREATE TABLE lk (id int)", "INSERT INTO lk VALUES (1), (2)")
	for _, sql := range []string{"CREATE TABLE lk1 AS SELECT * FROM lk FOR UPDATE", "SELECT id INTO lk2 FROM lk FOR UPDATE"} {
		if c := mustRun(t, s, sql); c.tags[0] != "SELECT 2" {
			t.Errorf("%s: tag %q", sql, c.tags[0])
		}
	}
	// With data the column types are those of the folded query.
	mustRun(t, s, "CREATE TABLE tm AS SELECT CASE WHEN true THEN 'abc'::varchar(3) ELSE 'xy'::varchar(5) END AS c")
	mustRun(t, s, "CREATE TABLE tm0 AS SELECT CASE WHEN true THEN 'abc'::varchar(3) ELSE 'xy'::varchar(5) END AS c WITH NO DATA")
	wantOne(t, s, "SELECT format_type(atttypid, atttypmod) FROM pg_attribute WHERE attrelid = 'tm'::regclass AND attnum = 1", "character varying(3)")
	wantOne(t, s, "SELECT format_type(atttypid, atttypmod) FROM pg_attribute WHERE attrelid = 'tm0'::regclass AND attnum = 1", "character varying")
}
