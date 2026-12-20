package session

import (
	"errors"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// The non-recursive statements of tests/golden/select/cte_basic.sql, with the results that the golden records from
// PostgreSQL 18.7: a WITH on a SELECT, a set operation, a sub-select, and on INSERT, UPDATE and DELETE.
func TestCTE(t *testing.T) {
	s := open(t, nil)
	runSteps(t, s, []seqStep{
		{sql: "CREATE TABLE ct_emp (id int PRIMARY KEY, name text NOT NULL, boss int REFERENCES ct_emp, salary numeric(10,2))"},
		{sql: "INSERT INTO ct_emp VALUES (1, 'ann', NULL, 300), (2, 'bob', 1, 200), (3, 'cy', 1, 210), (4, 'di', 2, 100), (5, 'ed', 4, 90), (6, 'flo', 3, 95)"},
		{sql: "WITH t AS (SELECT id, name FROM ct_emp WHERE salary > 150) SELECT * FROM t ORDER BY id", rows: []string{"1|ann", "2|bob", "3|cy"}},
		{sql: "WITH a AS (SELECT 1 AS x), b AS (SELECT x + 1 AS y FROM a) SELECT * FROM a, b", rows: []string{"1|2"}},
		{sql: "WITH t(n, s) AS (SELECT name, salary FROM ct_emp) SELECT n FROM t WHERE s < 100 ORDER BY 1", rows: []string{"ed", "flo"}},
		{sql: "WITH t AS (SELECT boss, count(*) AS c FROM ct_emp GROUP BY boss) SELECT e.name, t.c FROM ct_emp e JOIN t ON t.boss = e.id ORDER BY 1", rows: []string{"ann|2", "bob|1", "cy|1", "di|1"}},
		{sql: "WITH t AS (SELECT * FROM ct_emp) SELECT (SELECT count(*) FROM t), (SELECT max(salary) FROM t)", rows: []string{"6|300.00"}},
		{sql: "WITH t AS MATERIALIZED (SELECT id FROM ct_emp) SELECT count(*) FROM t", rows: []string{"6"}},
		{sql: "WITH t AS NOT MATERIALIZED (SELECT id FROM ct_emp) SELECT count(*) FROM t WHERE id > 2", rows: []string{"4"}},
		{sql: "SELECT * FROM (WITH q AS (SELECT 42 AS v) SELECT v FROM q) s", rows: []string{"42"}},
		{sql: "SELECT name FROM ct_emp WHERE id IN (WITH b AS (SELECT boss FROM ct_emp) SELECT boss FROM b) ORDER BY 1", rows: []string{"ann", "bob", "cy", "di"}},
		{sql: "WITH t AS (SELECT 1 AS x) SELECT * FROM t UNION ALL SELECT 2 ORDER BY 1", rows: []string{"1", "2"}},
		{sql: "WITH t AS (SELECT 1 AS x) SELECT * FROM t t1, t t2", rows: []string{"1|1"}},
		// A name that an inner WITH redefines, a WITH item that nothing refers to, and one that a sub-select reads
		// from the level above.
		{sql: "WITH t AS (SELECT 1 AS x) SELECT * FROM (WITH t AS (SELECT 2 AS y) SELECT y FROM t) s, t", rows: []string{"2|1"}},
		{sql: "WITH t AS (SELECT 1 / (SELECT 0) AS x) SELECT 1", rows: []string{"1"}},
		{sql: "WITH t AS (SELECT 1 AS x) SELECT (SELECT t.x + e.id FROM t) FROM ct_emp e ORDER BY 1 LIMIT 2", rows: []string{"2", "3"}},
		// A volatile function in an item that is referenced twice runs once.
		{sql: "WITH t AS (SELECT random() AS r) SELECT a.r = b.r FROM t a, t b", rows: []string{"t"}},
		{sql: "WITH t AS (SELECT random() AS r) SELECT (SELECT r FROM t) = (SELECT r FROM t)", rows: []string{"t"}},
		{sql: "CREATE TABLE ct_log (id serial, what text)"},
		{sql: "WITH t AS (SELECT 5 AS v) INSERT INTO ct_log (what) SELECT v::text FROM t"},
		{sql: "WITH t AS (SELECT 'b' AS w) UPDATE ct_log SET what = 'bb' FROM t WHERE what = t.w"},
		{sql: "WITH t AS (SELECT '5' AS w) DELETE FROM ct_log USING t WHERE what = t.w"},
		{sql: "SELECT count(*) FROM ct_log", rows: []string{"0"}},
		{sql: "WITH t AS (SELECT 'x' AS w) INSERT INTO ct_log (what) SELECT w FROM t RETURNING what", rows: []string{"x"}},
		{sql: "WITH t AS (SELECT 'x' AS w) UPDATE ct_log SET what = what || w FROM t RETURNING what", rows: []string{"xx"}},
		{sql: "WITH t AS (SELECT 'xx' AS w) DELETE FROM ct_log USING t WHERE what = w RETURNING id", rows: []string{"2"}},
		{sql: "WITH t AS (SELECT id FROM ct_emp) DELETE FROM ct_log WHERE id IN (SELECT id FROM t)"},
		// The refusal: an item that runs once in PostgreSQL and would run again in each text of the statement.
		{sql: "WITH t AS (SELECT random() AS r) INSERT INTO ct_log (what) SELECT (a.r = b.r)::text FROM t a, t b", code: "0A000", msg: "a volatile WITH query that an INSERT, UPDATE or DELETE refers to more than once is not supported in pqlite yet"},
	})
	for _, n := range []string{"ct_log", "ct_emp"} {
		mustRun(t, s, "DROP TABLE "+n)
	}
}

func TestCTETags(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE ct_tag (a int)")
	for _, c := range [][2]string{
		{"WITH t AS (SELECT 1 AS v) INSERT INTO ct_tag SELECT v FROM t", "INSERT 0 1"},
		{"WITH t AS (SELECT 2 AS v) UPDATE ct_tag SET a = v FROM t", "UPDATE 1"},
		{"WITH t AS (SELECT 2 AS v) DELETE FROM ct_tag USING t WHERE a = v", "DELETE 1"},
		{"WITH t AS (SELECT 1 AS v) SELECT * FROM t", "SELECT 1"},
	} {
		got := mustRun(t, s, c[0]).tags
		if len(got) != 1 || got[0] != c[1] {
			t.Errorf("%s: tags %v, want %q", c[0], got, c[1])
		}
	}
}

// A parameter inside a WITH item is bound once for each text that the statement is run in.
func TestCTEParameter(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE ct_par (what text)")
	mustParse(t, s, "q", "WITH t AS (SELECT $1::int AS v) SELECT v + 1 FROM t")
	mustBind(t, s, "", "q", "4")
	c := mustExec(t, s, "")
	if got := c.sets[0].rows; len(got) != 1 || got[0][0] != "5" {
		t.Errorf("SELECT with a parameter in a WITH item: %v, want 5", got)
	}
	mustSync(t, s)
	mustParse(t, s, "w", "WITH t AS (SELECT $1::text AS w) INSERT INTO ct_par SELECT w FROM t RETURNING what")
	mustBind(t, s, "", "w", "abc")
	c = mustExec(t, s, "")
	if got := c.sets[0].rows; len(got) != 1 || got[0][0] != "abc" {
		t.Errorf("INSERT with a parameter in a WITH item: %v, want abc", got)
	}
	mustSync(t, s)
	mustParse(t, s, "m", "WITH d AS (DELETE FROM ct_par WHERE what = $1 RETURNING what) INSERT INTO ct_par SELECT upper(what) || $2 FROM d RETURNING what")
	mustBind(t, s, "", "m", "abc", "!")
	c = mustExec(t, s, "")
	if got := c.sets[0].rows; len(got) != 1 || got[0][0] != "ABC!" {
		t.Errorf("INSERT with parameters in a data-modifying item and the statement: %v, want ABC!", got)
	}
	mustSync(t, s)
	mustRun(t, s, "DROP TABLE ct_par")
}

// The recursive statements of tests/golden/select/cte_basic.sql, with the results that the golden records from
// PostgreSQL 18.7, and the forms that are refused. The first has no end without its LIMIT, so a timeout stops it if
// the LIMIT does not.
func TestCTERecursive(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "SET statement_timeout = '5s'")
	runSteps(t, s, []seqStep{
		{sql: "WITH RECURSIVE r AS (SELECT 1 AS n UNION ALL SELECT n + 1 FROM r) SELECT * FROM r LIMIT 3", rows: []string{"1", "2", "3"}},
		{sql: "CREATE TABLE ct_emp (id int PRIMARY KEY, name text NOT NULL, boss int REFERENCES ct_emp, salary numeric(10,2))"},
		{sql: "INSERT INTO ct_emp VALUES (1, 'ann', NULL, 300), (2, 'bob', 1, 200), (3, 'cy', 1, 210), (4, 'di', 2, 100), (5, 'ed', 4, 90), (6, 'flo', 3, 95)"},
		{sql: "WITH RECURSIVE r(n) AS (SELECT 1 UNION ALL SELECT n + 1 FROM r WHERE n < 5) SELECT * FROM r", rows: []string{"1", "2", "3", "4", "5"}},
		{sql: "WITH RECURSIVE r(n) AS (VALUES (1) UNION SELECT n % 3 + 1 FROM r) SELECT * FROM r ORDER BY 1", rows: []string{"1", "2", "3"}},
		{sql: "WITH RECURSIVE sub AS (SELECT id, name, 0 AS depth FROM ct_emp WHERE id = 2 UNION ALL SELECT e.id, e.name, s.depth + 1 FROM ct_emp e JOIN sub s ON e.boss = s.id) SELECT * FROM sub ORDER BY depth, id", rows: []string{"2|bob|0", "4|di|1", "5|ed|2"}},
		{sql: "WITH RECURSIVE up AS (SELECT id, boss, name::text AS path FROM ct_emp WHERE id = 5 UNION ALL SELECT e.id, e.boss, up.path || ' > ' || e.name FROM ct_emp e JOIN up ON e.id = up.boss) SELECT path FROM up WHERE boss IS NULL", rows: []string{"ed > di > bob > ann"}},
		{sql: "WITH RECURSIVE fib(a, b) AS (SELECT 0::bigint, 1::bigint UNION ALL SELECT b, a + b FROM fib WHERE b < 100) SELECT a FROM fib", rows: []string{"0", "1", "1", "2", "3", "5", "8", "13", "21", "34", "55", "89"}},
		// The recursive term's column is coerced to the type of the operation.
		{sql: "WITH RECURSIVE r AS (SELECT 1::bigint AS n UNION ALL SELECT 1 FROM r WHERE false) SELECT n, pg_typeof(n) FROM r", rows: []string{"1|bigint"}},
		// A second WITH item and the outer query use the recursive one.
		{sql: "WITH RECURSIVE r(n) AS (SELECT 1 UNION ALL SELECT n + 1 FROM r WHERE n < 3), s AS (SELECT sum(n) AS t FROM r) SELECT t FROM s", rows: []string{"6"}},
		{sql: "WITH RECURSIVE r(n) AS (SELECT 1 UNION ALL SELECT n + 1 FROM r WHERE n < 3) SELECT a.n, b.n FROM r a, r b WHERE a.n = b.n + 1 ORDER BY 1", rows: []string{"2|1", "3|2"}},
		// An item that has the keyword but does not refer to itself is a plain one; one that nothing reads is not run.
		{sql: "WITH RECURSIVE t AS (SELECT 1 AS x) SELECT * FROM t", rows: []string{"1"}},
		{sql: "WITH RECURSIVE r AS (SELECT 1 AS n UNION ALL SELECT n + 1 FROM r) SELECT 1", rows: []string{"1"}},
		// A recursive item on an INSERT is written out at its reference.
		{sql: "CREATE TABLE ct_seq (n int)"},
		{sql: "WITH RECURSIVE r(n) AS (SELECT 1 UNION ALL SELECT n + 1 FROM r WHERE n < 4) INSERT INTO ct_seq SELECT n FROM r"},
		{sql: "SELECT n FROM ct_seq ORDER BY n", rows: []string{"1", "2", "3", "4"}},
		{sql: "WITH RECURSIVE r(n) AS (SELECT 1 UNION ALL SELECT n + 1 FROM r WHERE n < 4) DELETE FROM ct_seq USING r WHERE ct_seq.n = r.n AND r.n > 2"},
		{sql: "SELECT n FROM ct_seq ORDER BY n", rows: []string{"1", "2"}},
		// PostgreSQL refuses a recursive UNION over a type without a hash operator class, such as bit varying.
		{sql: "WITH RECURSIVE t(n) AS (VALUES ('01'::varbit) UNION SELECT n || '10'::varbit FROM t WHERE n < '100'::varbit) SELECT n FROM t", code: "0A000", msg: "could not implement recursive UNION", detail: "All column datatypes must be hashable."},
		// The forms that SQLite cannot run as PostgreSQL does.
		{sql: "WITH RECURSIVE r(n) AS (SELECT 1::numeric UNION SELECT n FROM r WHERE n < 0) SELECT * FROM r", code: "0A000", msg: "UNION in WITH RECURSIVE over a numeric or interval column is not supported in pqlite yet"},
		{sql: "WITH RECURSIVE r(n) AS (SELECT 'a'::char(2) UNION SELECT n FROM r WHERE false) SELECT * FROM r", code: "0A000", msg: "UNION in WITH RECURSIVE over a column with a collation is not supported in pqlite yet"},
		{sql: "WITH RECURSIVE r(n) AS (SELECT 1 UNION ALL SELECT DISTINCT n + 1 FROM r WHERE n < 3) SELECT * FROM r", code: "0A000", msg: "DISTINCT in the recursive term of WITH RECURSIVE is not supported in pqlite yet"},
		{sql: "WITH RECURSIVE r(n) AS (SELECT 1 UNION ALL SELECT n + 1 FROM r WHERE n < 3 GROUP BY n) SELECT * FROM r", code: "0A000", msg: "GROUP BY, HAVING or an aggregate in the recursive term of WITH RECURSIVE is not supported in pqlite yet"},
		{sql: "WITH RECURSIVE r(n) AS (SELECT 1 UNION ALL (SELECT n + 1 FROM r WHERE n < 3 LIMIT 5)) SELECT * FROM r", code: "0A000", msg: "LIMIT or OFFSET in the recursive term of WITH RECURSIVE is not supported in pqlite yet"},
		{sql: "WITH RECURSIVE r(n) AS (SELECT 1 UNION ALL SELECT unnest(ARRAY[n + 1]) FROM r WHERE n < 3) SELECT * FROM r", code: "0A000", msg: "a set-returning function in the select list in the recursive term of WITH RECURSIVE is not supported in pqlite yet"},
		{sql: "WITH RECURSIVE r(n) AS (SELECT 1 UNION SELECT n + 1 FROM (SELECT n FROM r) s WHERE n < 4) SELECT * FROM r", code: "0A000", msg: "a self-reference inside a sub-select of the recursive term of WITH RECURSIVE is not supported in pqlite yet"},
		{sql: "WITH RECURSIVE r(n) AS (SELECT 1 UNION ALL SELECT x.n + 1 FROM ct_emp e, (ct_emp f JOIN r x ON x.n = f.id) WHERE x.n < 3) SELECT * FROM r", code: "0A000", msg: "a join in parentheses around the self-reference of WITH RECURSIVE is not supported in pqlite yet"},
	})
	for _, n := range []string{"ct_seq", "ct_emp"} {
		mustRun(t, s, "DROP TABLE "+n)
	}
}

// The data-modifying WITH items, with the results that PostgreSQL 18.7 gives (select.sgml, WITH Queries): the items run
// in the order they are written, every part reads the tables as the statement found them, and an item whose RETURNING
// nothing reads runs all the same.
func TestCTEModifying(t *testing.T) {
	s := open(t, nil)
	runSteps(t, s, []seqStep{
		{sql: "CREATE TABLE cm_src (id int PRIMARY KEY, v text, gone int, w int)"},
		{sql: "ALTER TABLE cm_src DROP COLUMN gone"},
		{sql: "CREATE TABLE cm_dst (id int, v text)"},
		{sql: "INSERT INTO cm_src VALUES (1, 'a', 10), (2, 'b', 20), (3, 'c', 30)"},
		// The rows of a DELETE go to the INSERT of the main statement; the tag is the main statement's.
		{sql: "WITH moved AS (DELETE FROM cm_src WHERE id < 3 RETURNING id, v) INSERT INTO cm_dst SELECT * FROM moved"},
		{sql: "SELECT id, v FROM cm_dst ORDER BY id", rows: []string{"1|a", "2|b"}},
		{sql: "SELECT id FROM cm_src", rows: []string{"3"}},
		// The main SELECT finds the table as it was, a dropped column in it or not; the table has the change after.
		{sql: "WITH d AS (DELETE FROM cm_src RETURNING id) SELECT (SELECT count(*) FROM cm_src), (SELECT count(*) FROM d)", rows: []string{"1|1"}},
		{sql: "SELECT count(*) FROM cm_src", rows: []string{"0"}},
		{sql: "INSERT INTO cm_src VALUES (1, 'a', 10), (2, 'b', 20)"},
		{sql: "WITH i AS (INSERT INTO cm_src VALUES (9, 'z', 90) RETURNING id) SELECT (SELECT count(*) FROM cm_src), (SELECT id FROM i)", rows: []string{"2|9"}},
		{sql: "WITH u AS (UPDATE cm_src SET v = v || '!' RETURNING id, v) SELECT s.v, u.v FROM cm_src s JOIN u ON u.id = s.id ORDER BY s.id", rows: []string{"a|a!", "b|b!", "z|z!"}},
		// An item that nothing refers to runs, with or without RETURNING.
		{sql: "WITH d AS (DELETE FROM cm_src WHERE id = 9 RETURNING id) SELECT 1", rows: []string{"1"}},
		{sql: "WITH d AS (DELETE FROM cm_src WHERE id = 2) SELECT count(*) FROM cm_src", rows: []string{"2"}},
		{sql: "SELECT id FROM cm_src ORDER BY id", rows: []string{"1"}},
		// Two items, the second reading the rows of the first, and a data-modifying item that reads a plain one.
		{sql: "WITH a AS (INSERT INTO cm_dst VALUES (5, 'five') RETURNING id), b AS (INSERT INTO cm_dst SELECT id + 1, 'six' FROM a RETURNING id) SELECT a.id, b.id FROM a, b", rows: []string{"5|6"}},
		{sql: "WITH k AS (SELECT 7 AS n), a AS (INSERT INTO cm_dst SELECT n, 'k' FROM k RETURNING id) SELECT id FROM a", rows: []string{"7"}},
		{sql: "SELECT count(*) FROM cm_dst WHERE id >= 5", rows: []string{"3"}},
		// ON CONFLICT DO UPDATE in an item.
		{sql: "WITH u AS (INSERT INTO cm_src VALUES (1, 'new', 0) ON CONFLICT (id) DO UPDATE SET v = excluded.v RETURNING id, v) SELECT * FROM u", rows: []string{"1|new"}},
		{sql: "SELECT v FROM cm_src", rows: []string{"new"}},
		// Items of different tables with RETURNING, each making the temporary tables of its own steps.
		{sql: "WITH a AS (UPDATE cm_src SET w = 1 FROM cm_dst WHERE cm_dst.id = cm_src.id RETURNING cm_src.id), b AS (DELETE FROM cm_dst WHERE id = 8 RETURNING id) SELECT (SELECT count(*) FROM a), (SELECT count(*) FROM b)", rows: []string{"1|0"}},
		// A plain item that reads a data-modifying one.
		{sql: "WITH a AS (DELETE FROM cm_dst WHERE id = 7 RETURNING id), b AS (SELECT id * 2 AS d FROM a) SELECT d FROM b", rows: []string{"14"}},
	})
	// A statement that fails in a later part undoes the earlier ones.
	_, err := run(s, "WITH d AS (DELETE FROM cm_dst RETURNING id) INSERT INTO cm_src VALUES (1, 'dup', 0)")
	var pe *pgerr.Error
	if !errors.As(err, &pe) || pe.Code != "23505" {
		t.Errorf("duplicate key: error %v", err)
	}
	runSteps(t, s, []seqStep{
		{sql: "SELECT count(*) FROM cm_dst", rows: []string{"4"}},
		// Two items of the same kind, and the statement after them.
		{sql: "WITH d AS (INSERT INTO cm_dst VALUES (8, 'h') RETURNING id), e AS (INSERT INTO cm_dst VALUES (9, 'i') RETURNING id) SELECT count(*) FROM d, e", rows: []string{"1"}},
		{sql: "SELECT count(*) FROM cm_dst", rows: []string{"6"}},
		// The refusals: a later part that reads rows that an earlier one changed in PostgreSQL's snapshot.
		{sql: "WITH a AS (UPDATE cm_src SET v = 'x' RETURNING id), b AS (UPDATE cm_src SET v = 'y' RETURNING id) SELECT 1", code: "0A000", msg: "an UPDATE, DELETE or ON CONFLICT DO UPDATE of a table that an earlier part of a WITH statement changed is not supported in pqlite yet"},
		{sql: "WITH a AS (INSERT INTO cm_src VALUES (5, 'q', 0) RETURNING id) INSERT INTO cm_src SELECT id, 'r', 0 FROM a ON CONFLICT (id) DO UPDATE SET v = 'r'", code: "0A000", msg: "an UPDATE, DELETE or ON CONFLICT DO UPDATE of a table that an earlier part of a WITH statement changed is not supported in pqlite yet"},
		// A DELETE after an INSERT finds the rows of the snapshot only: the row of the INSERT stays.
		{sql: "WITH a AS (INSERT INTO cm_src VALUES (4, 'q', 0) RETURNING id) DELETE FROM cm_src WHERE id IN (SELECT id FROM a)"},
		{sql: "SELECT count(*) FROM cm_src", rows: []string{"2"}},
	})
	for _, n := range []string{"cm_src", "cm_dst"} {
		mustRun(t, s, "DROP TABLE "+n)
	}
}

// The foreign keys of a table that an item changes bring their tables into the copy: a delete that cascades has the
// children go too, and the main statement still finds them.
func TestCTEModifyingCascade(t *testing.T) {
	s := open(t, nil)
	runSteps(t, s, []seqStep{
		{sql: "CREATE TABLE cm_p (id int PRIMARY KEY)"},
		{sql: "CREATE TABLE cm_c (id int PRIMARY KEY, pid int REFERENCES cm_p ON DELETE CASCADE)"},
		{sql: "CREATE TABLE cm_n (id int PRIMARY KEY, pid int REFERENCES cm_p ON DELETE SET NULL)"},
		{sql: "INSERT INTO cm_p VALUES (1), (2)"},
		{sql: "INSERT INTO cm_c VALUES (10, 1), (11, 1), (12, 2)"},
		{sql: "INSERT INTO cm_n VALUES (20, 1), (21, 2)"},
		{sql: "WITH d AS (DELETE FROM cm_p WHERE id = 1 RETURNING id) SELECT (SELECT count(*) FROM cm_c), (SELECT count(*) FROM cm_n WHERE pid IS NULL), (SELECT count(*) FROM d)", rows: []string{"3|0|1"}},
		{sql: "SELECT (SELECT count(*) FROM cm_c), (SELECT count(*) FROM cm_n WHERE pid IS NULL)", rows: []string{"1|1"}},
		// A table that the delete reaches is not changed again by a later part.
		{sql: "WITH d AS (DELETE FROM cm_p WHERE id = 2 RETURNING id) UPDATE cm_c SET pid = NULL WHERE pid IN (SELECT id FROM d)", code: "0A000", msg: "an UPDATE, DELETE or ON CONFLICT DO UPDATE of a table that an earlier part of a WITH statement changed is not supported in pqlite yet"},
	})
	for _, n := range []string{"cm_n", "cm_c", "cm_p"} {
		mustRun(t, s, "DROP TABLE "+n)
	}
}

// A read-only transaction refuses a SELECT that has a data-modifying item with the tag SELECT (execMain.c:823), before
// it takes the writer.
func TestCTEModifyingReadOnly(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE cm_ro (a int)")
	mustRun(t, s, "BEGIN READ ONLY")
	_, err := run(s, "WITH i AS (INSERT INTO cm_ro VALUES (1) RETURNING a) SELECT a FROM i")
	wantErr(t, err, "25006", "cannot execute SELECT in a read-only transaction")
	mustRun(t, s, "ROLLBACK")
	runSteps(t, s, []seqStep{
		{sql: "SELECT count(*) FROM cm_ro", rows: []string{"0"}},
		{sql: "DROP TABLE cm_ro"},
	})
}

// A WITH item that reads the target of an INSERT, UPDATE or DELETE is the table as the statement found it, for the SET
// list, for RETURNING and for ON CONFLICT DO UPDATE, as a sub-select over the table itself is (R20, R21).
func TestCTEReadsTarget(t *testing.T) {
	s := open(t, nil)
	runSteps(t, s, []seqStep{
		{sql: "CREATE TABLE cr_t (a int PRIMARY KEY, b int)"},
		{sql: "INSERT INTO cr_t VALUES (1, 1), (2, 1), (3, 1)"},
		{sql: "WITH v AS (SELECT a, b FROM cr_t) UPDATE cr_t SET b = (SELECT sum(b) FROM v WHERE v.a <= cr_t.a) RETURNING *", rows: []string{"1|1", "2|2", "3|3"}},
		{sql: "UPDATE cr_t SET b = 1"},
		{sql: "WITH v AS (SELECT a, b FROM cr_t) INSERT INTO cr_t VALUES (4, 0) RETURNING a, (SELECT count(*) FROM v)", rows: []string{"4|3"}},
		{sql: "INSERT INTO cr_t VALUES (9001, 0)"},
		{sql: "WITH v AS (SELECT a FROM cr_t WHERE a = 9001) DELETE FROM cr_t WHERE a IN (SELECT a FROM v) RETURNING (SELECT count(*) FROM v)", rows: []string{"1"}},
		{sql: "WITH v AS (SELECT a, b FROM cr_t) INSERT INTO cr_t VALUES (1, 5) ON CONFLICT (a) DO UPDATE SET b = (SELECT sum(b) FROM v)", code: "0A000", msg: "a sub-select over the target table in ON CONFLICT DO UPDATE is not supported in pqlite yet"},
		{sql: "INSERT INTO cr_t VALUES (1, 5) ON CONFLICT (a) DO UPDATE SET b = (SELECT sum(b) FROM cr_t)", code: "0A000", msg: "a sub-select over the target table in ON CONFLICT DO UPDATE is not supported in pqlite yet"},
		{sql: "DROP TABLE cr_t"},
	})
}

// An item that nothing reads runs after the main statement (ExecPostprocessPlan, execMain.c:1485), the last one written
// first (nodeModifyTable.c:5286), and every part reads the tables as the statement found them.
func TestCTEModifyingOrder(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE mo_t (a int PRIMARY KEY, v text)")
	mustRun(t, s, "CREATE TABLE mo_log (n int)")
	mustRun(t, s, "INSERT INTO mo_t VALUES (1, 'x'), (2, 'y')")
	duplicate := func(sql string) {
		t.Helper()
		_, err := run(s, sql)
		var pe *pgerr.Error
		if !errors.As(err, &pe) || pe.Code != "23505" {
			t.Errorf("%s: error %v, want 23505", sql, err)
		}
	}
	// The main statement runs first, so it still finds the row that the item deletes, and the item's row meets the
	// main statement's.
	duplicate("WITH d AS (DELETE FROM mo_t WHERE a = 1) INSERT INTO mo_t VALUES (1, 'new')")
	duplicate("WITH i AS (INSERT INTO mo_t VALUES (8, 'a')) INSERT INTO mo_t VALUES (8, 'b') ON CONFLICT DO NOTHING")
	// The INSERT finds the row 2 that the UPDATE moves, and adds none.
	if got := mustRun(t, s, "WITH u AS (UPDATE mo_t SET a = 50 WHERE a = 2 RETURNING *) INSERT INTO mo_t VALUES (2, 'ins') ON CONFLICT DO NOTHING").tags; len(got) != 1 || got[0] != "INSERT 0 0" {
		t.Errorf("INSERT ... ON CONFLICT DO NOTHING with an UPDATE: tags %v, want INSERT 0 0", got)
	}
	runSteps(t, s, []seqStep{
		{sql: "SELECT a FROM mo_t ORDER BY a", rows: []string{"1", "50"}},
		{sql: "UPDATE mo_t SET a = 2 WHERE a = 50"},
		// Two items nothing reads: the later one runs first, and the earlier one finds its row.
		{sql: "WITH a AS (INSERT INTO mo_t VALUES (60, 'first') ON CONFLICT DO NOTHING), b AS (INSERT INTO mo_t VALUES (60, 'second') ON CONFLICT DO NOTHING) SELECT 1", rows: []string{"1"}},
		{sql: "SELECT v FROM mo_t WHERE a = 60", rows: []string{"second"}},
		// An item that an item after the main statement reads runs before it.
		{sql: "WITH a AS (INSERT INTO mo_t VALUES (71, 'a') RETURNING a), b AS (INSERT INTO mo_t SELECT a + 1, 'b' FROM a) SELECT 1", rows: []string{"1"}},
		{sql: "SELECT a FROM mo_t WHERE a > 70 ORDER BY a", rows: []string{"71", "72"}},
		// A part that runs after the main statement reads the table as it was before it.
		{sql: "WITH r AS (INSERT INTO mo_log SELECT count(*) FROM mo_t) INSERT INTO mo_t VALUES (80, 'z')"},
		{sql: "SELECT n FROM mo_log", rows: []string{"5"}},
		// An UPDATE that follows an INSERT of its table finds the rows of the snapshot only.
		{sql: "WITH i AS (INSERT INTO mo_t VALUES (90, 'n') RETURNING a) UPDATE mo_t SET v = 'changed' WHERE a IN (SELECT a FROM i) OR a = 1 RETURNING a", rows: []string{"1"}},
		{sql: "SELECT a || v FROM mo_t WHERE a IN (1, 90) ORDER BY a", rows: []string{"1changed", "90n"}},
		{sql: "DELETE FROM mo_t WHERE a = 90"},
		// Referenced items run first, and the others after the statement.
		{sql: "WITH a AS (UPDATE mo_t SET v = 'u' WHERE a = 80 RETURNING a), b AS (DELETE FROM mo_log) SELECT a FROM a", rows: []string{"80"}},
		{sql: "SELECT count(*) FROM mo_log", rows: []string{"0"}},
		{sql: "DROP TABLE mo_t"},
		{sql: "DROP TABLE mo_log"},
	})
}

// PostgreSQL tests the foreign keys at the end of the whole statement, so the parts of a WITH statement may run in an
// order that SQLite would refuse after each part: the keys are tested after the last part, with the error of the side
// that the statement changed.
func TestCTEModifyingKeys(t *testing.T) {
	s := open(t, nil)
	runSteps(t, s, []seqStep{
		{sql: "CREATE TABLE ck_parent (id int PRIMARY KEY)"},
		{sql: "CREATE TABLE ck_child (id int PRIMARY KEY, pid int REFERENCES ck_parent)"},
		// A child before its parent, in a statement that runs the child first.
		{sql: "WITH c AS (INSERT INTO ck_child VALUES (1, 100) RETURNING *) INSERT INTO ck_parent SELECT pid FROM c", rows: nil},
		{sql: "WITH c AS (INSERT INTO ck_child VALUES (2, 101) RETURNING *), p AS (INSERT INTO ck_parent VALUES (101) RETURNING *) SELECT c.id, p.id FROM c, p", rows: []string{"2|101"}},
		{sql: "SELECT count(*) FROM ck_parent", rows: []string{"2"}},
	})
	tag := func(sql string) string {
		t.Helper()
		got := mustRun(t, s, sql).tags
		if len(got) != 1 {
			t.Fatalf("%s: tags %v", sql, got)
		}
		return got[0]
	}
	// The parent goes before its child does.
	if got := tag("WITH d AS (DELETE FROM ck_parent WHERE id = 100 RETURNING *) DELETE FROM ck_child WHERE pid IN (SELECT id FROM d)"); got != "DELETE 1" {
		t.Errorf("tag %q, want DELETE 1", got)
	}
	runSteps(t, s, []seqStep{
		{sql: "SELECT id FROM ck_child", rows: []string{"2"}},
		// A key that is broken at the end is the child's error, or the parent's if the statement changed that side only.
		{sql: "WITH p AS (INSERT INTO ck_parent VALUES (102) RETURNING *), c AS (INSERT INTO ck_child VALUES (3, 999) RETURNING *) SELECT 1", code: "23503", msg: `insert or update on table "ck_child" violates foreign key constraint "ck_child_pid_fkey"`, detail: `Key (pid)=(999) is not present in table "ck_parent".`},
		{sql: "WITH d AS (DELETE FROM ck_parent WHERE id = 101 RETURNING id), x AS (DELETE FROM ck_child WHERE id = 99) SELECT * FROM d", code: "23503", msg: `update or delete on table "ck_parent" violates foreign key constraint "ck_child_pid_fkey" on table "ck_child"`, detail: `Key (id)=(101) is still referenced from table "ck_child".`},
		// Nothing of the failed statements is left.
		{sql: "SELECT (SELECT count(*) FROM ck_parent), (SELECT count(*) FROM ck_child)", rows: []string{"1|1"}},
		// In a transaction: the keys that the statement deferred are tested again at COMMIT.
		{sql: "BEGIN"},
		{sql: "WITH c AS (INSERT INTO ck_child VALUES (7, 700) RETURNING *), p AS (INSERT INTO ck_parent VALUES (700) RETURNING *) SELECT 1", rows: []string{"1"}},
		{sql: "COMMIT"},
		{sql: "SELECT count(*) FROM ck_child WHERE pid = 700", rows: []string{"1"}},
		{sql: "DROP TABLE ck_child"},
		{sql: "DROP TABLE ck_parent"},
	})
}

// A key with ON DELETE or ON UPDATE RESTRICT: SQLite defers it with the others, PostgreSQL raises 23001 at the end of
// the statement, so a statement that would run with the keys deferred and takes rows from a table that such a key
// references is refused. A statement that changes no related tables runs with the key immediate.
func TestCTEModifyingRestrict(t *testing.T) {
	s := open(t, nil)
	const refused = "a foreign key with ON DELETE or ON UPDATE RESTRICT in a WITH statement whose parts change related tables is not supported in pqlite yet"
	runSteps(t, s, []seqStep{
		{sql: "CREATE TABLE cr_parent (id int PRIMARY KEY)"},
		{sql: "CREATE TABLE cr_child (id int PRIMARY KEY, pid int REFERENCES cr_parent)"},
		{sql: "CREATE TABLE cr_rchild (id int PRIMARY KEY, pid int REFERENCES cr_parent ON DELETE RESTRICT)"},
		{sql: "INSERT INTO cr_parent VALUES (1), (2), (3), (300)"},
		{sql: "INSERT INTO cr_rchild VALUES (30, 300)"},
		{sql: "WITH d AS (DELETE FROM cr_parent WHERE id = 300 RETURNING id), c AS (INSERT INTO cr_child VALUES (5, 1)) INSERT INTO cr_parent SELECT id FROM d", code: "0A000", msg: refused},
		{sql: "WITH c AS (INSERT INTO cr_child VALUES (95, 3)) DELETE FROM cr_parent WHERE id = 300", code: "0A000", msg: refused},
		{sql: "WITH c AS (INSERT INTO cr_rchild VALUES (31, 1)) DELETE FROM cr_parent WHERE id = 300", code: "0A000", msg: refused},
		// Nothing of the refused statements ran.
		{sql: "SELECT (SELECT count(*) FROM cr_parent), (SELECT count(*) FROM cr_child), (SELECT count(*) FROM cr_rchild)", rows: []string{"4|0|1"}},
		// Parts that change no table that the key references run with the key immediate.
		{sql: "WITH c AS (INSERT INTO cr_child VALUES (6, 2)), r AS (INSERT INTO cr_rchild VALUES (32, 2)) SELECT 1", rows: []string{"1"}},
		{sql: "DROP TABLE cr_rchild"},
		{sql: "DROP TABLE cr_child"},
		{sql: "DROP TABLE cr_parent"},
	})
}

// A part that takes rows from a table that a key references and another that adds them back (the same key) leave the key
// whole at the end of the statement, which PostgreSQL tests, though no table that references it is changed.
func TestCTEModifyingKeysReadd(t *testing.T) {
	s := open(t, nil)
	runSteps(t, s, []seqStep{
		{sql: "CREATE TABLE cd_parent (id int PRIMARY KEY)"},
		{sql: "CREATE TABLE cd_child (id int PRIMARY KEY, pid int REFERENCES cd_parent)"},
		{sql: "INSERT INTO cd_parent VALUES (1), (2), (3)"},
		{sql: "INSERT INTO cd_child VALUES (10, 1)"},
		{sql: "WITH d AS (DELETE FROM cd_parent WHERE id = 1 RETURNING *) INSERT INTO cd_parent SELECT id FROM d"},
		{sql: "WITH u AS (UPDATE cd_parent SET id = 100 WHERE id = 1 RETURNING *) INSERT INTO cd_parent SELECT 1 FROM u"},
		{sql: "SELECT id FROM cd_parent ORDER BY id", rows: []string{"1", "2", "3", "100"}},
		// The key is still tested: the row that is not added back is referenced.
		{sql: "WITH d AS (DELETE FROM cd_parent WHERE id = 1 RETURNING *) INSERT INTO cd_parent SELECT id + 50 FROM d", code: "23503", msg: `update or delete on table "cd_parent" violates foreign key constraint "cd_child_pid_fkey" on table "cd_child"`, detail: `Key (id)=(1) is still referenced from table "cd_child".`},
		{sql: "SELECT count(*) FROM cd_parent", rows: []string{"4"}},
		{sql: "DROP TABLE cd_child"},
		{sql: "DROP TABLE cd_parent"},
	})
}

// The error of a key that is broken at the end of a WITH statement is that of the trigger that PostgreSQL queued first:
// the side whose table the parts change first, in the order they run.
func TestCTEModifyingKeysSide(t *testing.T) {
	s := open(t, nil)
	const parent = `update or delete on table "cs_parent" violates foreign key constraint "cs_child_pid_fkey" on table "cs_child"`
	runSteps(t, s, []seqStep{
		{sql: "CREATE TABLE cs_parent (id int PRIMARY KEY)"},
		{sql: "CREATE TABLE cs_child (id int PRIMARY KEY, pid int REFERENCES cs_parent)"},
		{sql: "INSERT INTO cs_parent VALUES (1), (2), (3)"},
		{sql: "INSERT INTO cs_child VALUES (10, 2)"},
		// The main DELETE runs before the unread INSERT.
		{sql: "WITH c AS (INSERT INTO cs_child VALUES (98, 3)) DELETE FROM cs_parent WHERE id = 2", code: "23503", msg: parent, detail: `Key (id)=(2) is still referenced from table "cs_child".`},
		// The DELETE item runs before the main INSERT that reads it.
		{sql: "WITH d AS (DELETE FROM cs_parent WHERE id = 3 RETURNING id) INSERT INTO cs_child SELECT 96, id FROM d", code: "23503", msg: parent, detail: `Key (id)=(3) is still referenced from table "cs_child".`},
		// The INSERT item runs before the main DELETE that reads it.
		{sql: "WITH c AS (INSERT INTO cs_child VALUES (97, 2) RETURNING *) DELETE FROM cs_parent WHERE id = 2 AND id IN (SELECT pid FROM c)", code: "23503", msg: `insert or update on table "cs_child" violates foreign key constraint "cs_child_pid_fkey"`, detail: `Key (pid)=(2) is not present in table "cs_parent".`},
		{sql: "DROP TABLE cs_child"},
		{sql: "DROP TABLE cs_parent"},
	})
}

// A sub-select in FROM with a volatile output column runs the function once per row of the sub-select, however
// often the outer query names the column: SQLite's flattener would substitute the expression at each name.
func TestSubselectVolatileColumnRunsOnce(t *testing.T) {
	s := open(t, nil)
	runSteps(t, s, []seqStep{
		{sql: "CREATE SEQUENCE sv_s"},
		{sql: "CREATE TABLE sv_t (n int)"},
		{sql: "INSERT INTO sv_t VALUES (1), (2), (3), (4)"},
		{sql: "SELECT v, v AS w FROM (SELECT nextval('sv_s') AS v FROM sv_t) s", rows: []string{"1|1", "2|2", "3|3", "4|4"}},
		{sql: "SELECT currval('sv_s')", rows: []string{"4"}},
		{sql: "SELECT count(*) FROM (SELECT random() AS r FROM sv_t) s WHERE r < 0.5 AND r >= 0.5", rows: []string{"0"}},
		{sql: "SELECT count(*) FILTER (WHERE b = b2) FROM (SELECT b, b AS b2 FROM (SELECT random() AS b FROM sv_t) s) s2", rows: []string{"4"}},
		{sql: "CREATE TABLE sv_ins (id uuid, ref uuid)"},
		{sql: "INSERT INTO sv_ins SELECT u, u FROM (SELECT gen_random_uuid() AS u FROM sv_t) s"},
		{sql: "SELECT count(*) FILTER (WHERE id = ref) FROM sv_ins", rows: []string{"4"}},
		{sql: "DELETE FROM sv_ins"},
		{sql: "WITH w AS (SELECT gen_random_uuid() AS u FROM sv_t) INSERT INTO sv_ins SELECT u, u FROM w"},
		{sql: "SELECT count(*) FILTER (WHERE id = ref) FROM sv_ins", rows: []string{"4"}},
		{sql: "SELECT count(*) FILTER (WHERE x = y) FROM (SELECT x, x AS y FROM (VALUES (random()), (random())) v(x)) s", rows: []string{"2"}},
		{sql: "SELECT count(*) FILTER (WHERE x = y) FROM (SELECT x, x AS y FROM (SELECT random() UNION ALL SELECT random()) v(x)) s", rows: []string{"2"}},
	})
}

// A GROUP BY key is the target entry's expression written a second time, so a volatile key is 0A000: SQLite would
// print a value that is not the key of the group.
func TestGroupByVolatileRefused(t *testing.T) {
	s := open(t, nil)
	runSteps(t, s, []seqStep{
		{sql: "CREATE TABLE gv_t (x int)"},
		{sql: "INSERT INTO gv_t VALUES (1), (2), (3)"},
		{sql: "SELECT (random() < 2) AS b, count(*) FROM gv_t GROUP BY 1", code: "0A000", msg: "GROUP BY a volatile expression is not supported in pqlite yet"},
		{sql: "SELECT count(*) FROM gv_t GROUP BY random() < 2 HAVING count(*) > 0", code: "0A000", msg: "GROUP BY a volatile expression is not supported in pqlite yet"},
		{sql: "SELECT x < 2, count(*) FROM gv_t GROUP BY 1 ORDER BY 1", rows: []string{"f|2", "t|1"}},
	})
}

// A volatile WITH item of an INSERT, UPDATE or DELETE that is referenced once, in a correlated sub-select, runs once:
// PostgreSQL never inlines it (SS_process_ctes, subselect.c:949).
func TestVolatileWithItemInCorrelatedSubselect(t *testing.T) {
	s := open(t, nil)
	runSteps(t, s, []seqStep{
		{sql: "CREATE SEQUENCE vw_s"},
		{sql: "CREATE TABLE vw_t (n int)"},
		{sql: "INSERT INTO vw_t VALUES (1), (2), (3)"},
		{sql: "CREATE TABLE vw_l (n int, x text)"},
		{sql: "WITH r AS (SELECT nextval('vw_s') x) INSERT INTO vw_l SELECT n, (SELECT x FROM r WHERE n > 0)::text FROM vw_t"},
		{sql: "SELECT n, x FROM vw_l ORDER BY n", rows: []string{"1|1", "2|1", "3|1"}},
		{sql: "SELECT currval('vw_s')", rows: []string{"1"}},
		{sql: "WITH r AS (SELECT nextval('vw_s') x) UPDATE vw_t SET n = (SELECT x FROM r WHERE n > 0)"},
		{sql: "SELECT n FROM vw_t", rows: []string{"2", "2", "2"}},
		{sql: "SELECT currval('vw_s')", rows: []string{"2"}},
	})
}

// UNION over bpchar columns prints the first of the rows that are equal, as PostgreSQL's hashed UNION does: SQLite's
// compound operator keeps the later one, with the trailing blanks of the last arm.
func TestUnionBpcharPrintsFirst(t *testing.T) {
	s := open(t, nil)
	runSteps(t, s, []seqStep{
		{sql: "SELECT octet_length(x) FROM (SELECT 'a'::char(2) UNION SELECT 'a   '::char(4)) s(x)", rows: []string{"2"}},
		{sql: "SELECT octet_length(x) FROM (SELECT 'a'::char(2) UNION SELECT 'a   '::char(4) UNION SELECT 'a  '::char(3)) s(x)", rows: []string{"2"}},
		{sql: "SELECT i, octet_length(x) FROM (SELECT 1, 'a'::char(2) UNION SELECT 1, 'a   '::char(4) UNION SELECT 2, 'b  '::char(3)) s(i, x) ORDER BY 1", rows: []string{"1|2", "2|3"}},
		{sql: "SELECT octet_length(x) FROM (SELECT 'a'::char(2) UNION ALL SELECT 'a   '::char(4)) s(x) ORDER BY 1", rows: []string{"2", "4"}},
		{sql: "SELECT octet_length(x) FROM (SELECT 'a'::char(2) INTERSECT SELECT 'a   '::char(4)) s(x)", rows: []string{"2"}},
	})
}

// A WITH statement that reads a table that it changes reads a copy of the table; a stored generated column
// of the table has its values in the copy.
func TestCTEModifyingGenerated(t *testing.T) {
	s := open(t, nil)
	runSteps(t, s, []seqStep{
		{sql: "CREATE TABLE cg_t (a int PRIMARY KEY, b int GENERATED ALWAYS AS (a * 10) STORED, c int)"},
		{sql: "INSERT INTO cg_t (a, c) VALUES (1, 1), (2, 2)"},
		{sql: "WITH u AS (INSERT INTO cg_t (a, c) VALUES (3, 3) RETURNING *) SELECT g.a, g.b, (SELECT count(*) FROM u) FROM cg_t g ORDER BY g.a", rows: []string{"1|10|1", "2|20|1"}},
		{sql: "WITH u AS (DELETE FROM cg_t WHERE a = 1 RETURNING *) SELECT g.a, g.b, (SELECT count(*) FROM u) FROM cg_t g ORDER BY g.a", rows: []string{"1|10|1", "2|20|1", "3|30|1"}},
	})
	mustRun(t, s, "DROP TABLE cg_t")
}

// GROUPING SETS, ROLLUP and CUBE evaluate a volatile key once per row, in the materialized input, so the printed key is
// the key of the group (PostgreSQL's result for each query).
func TestGroupingSetsVolatileKeyRunsOnce(t *testing.T) {
	s := open(t, nil)
	runSteps(t, s, []seqStep{
		{sql: "CREATE TABLE gk_t (x int)"},
		{sql: "INSERT INTO gk_t VALUES (1), (2), (3)"},
		{sql: "CREATE SEQUENCE gk_s"},
		{sql: "SELECT nextval('gk_s') AS k, count(*) FROM gk_t GROUP BY ROLLUP (1) ORDER BY 1", rows: []string{"1|1", "2|1", "3|1", "<null>|3"}},
		{sql: "SELECT nextval('gk_s') AS k, sum(x) FROM gk_t GROUP BY GROUPING SETS ((1), ()) ORDER BY 1", rows: []string{"4|1", "5|2", "6|3", "<null>|6"}},
		{sql: "SELECT nextval('gk_s') AS k, x, count(*) FROM gk_t GROUP BY CUBE (1, x) ORDER BY 1, 2", rows: []string{
			"7|1|1", "7|<null>|1", "8|2|1", "8|<null>|1", "9|3|1", "9|<null>|1", "<null>|1|1", "<null>|2|1", "<null>|3|1", "<null>|<null>|3"}},
	})
}

// The main statement of a WITH reads the table that an item changed as the statement found it, wherever the read stands
// beside a read of the item: in one expression, a WHERE, a JOIN, a function argument, a CASE, and in a main INSERT,
// UPDATE or DELETE. The item is the same UPDATE each time: the table is 10 + 20 before it, 32 after.
func TestCTEModifyingReadsBesideItem(t *testing.T) {
	s := open(t, nil)
	const item = "WITH b AS (UPDATE wx_t SET v = v + 1 RETURNING k) "
	const sum = "(SELECT sum(v) FROM wx_t)"
	const cnt = "(SELECT count(*) FROM b)"
	runSteps(t, s, []seqStep{
		{sql: "CREATE TABLE wx_t (k int PRIMARY KEY, v int)"},
		{sql: "CREATE TABLE wx_r (n int)"},
		{sql: "INSERT INTO wx_t VALUES (1, 10), (2, 20)"},
		{sql: item + "SELECT " + sum + " + " + cnt, rows: []string{"32"}},
		{sql: "SELECT sum(v) FROM wx_t", rows: []string{"32"}},
		{sql: "UPDATE wx_t SET v = v - 1"},
		{sql: item + "SELECT " + cnt + " + " + sum, rows: []string{"32"}},
		{sql: "UPDATE wx_t SET v = v - 1"},
		{sql: item + "SELECT 'w' WHERE " + sum + " + " + cnt + " = 32", rows: []string{"w"}},
		{sql: "UPDATE wx_t SET v = v - 1"},
		{sql: item + "SELECT x FROM (SELECT 'j') s(x) JOIN b ON " + sum + " + " + cnt + " = 32", rows: []string{"j", "j"}},
		{sql: "UPDATE wx_t SET v = v - 1"},
		{sql: item + "SELECT abs(" + sum + " - " + cnt + ")", rows: []string{"28"}},
		{sql: "UPDATE wx_t SET v = v - 1"},
		{sql: item + "SELECT abs((SELECT sum(v) - (SELECT count(*) FROM b) FROM wx_t))", rows: []string{"28"}},
		{sql: "UPDATE wx_t SET v = v - 1"},
		{sql: item + "SELECT CASE WHEN " + sum + " = 30 THEN " + cnt + " END", rows: []string{"2"}},
		{sql: "UPDATE wx_t SET v = v - 1"},
		{sql: item + "SELECT coalesce(nullif(" + sum + ", 30), 0) + " + cnt, rows: []string{"2"}},
		{sql: "UPDATE wx_t SET v = v - 1"},
		{sql: item + "INSERT INTO wx_r SELECT " + sum + " + " + cnt + " RETURNING n", rows: []string{"32"}},
		{sql: "UPDATE wx_t SET v = v - 1"},
		{sql: item + "UPDATE wx_r SET n = " + sum + " + " + cnt + " RETURNING n", rows: []string{"32"}},
		{sql: "UPDATE wx_t SET v = v - 1"},
		{sql: item + "DELETE FROM wx_r WHERE n = " + sum + " + " + cnt + " RETURNING n", rows: []string{"32"}},
		{sql: "SELECT count(*) FROM wx_r", rows: []string{"0"}},
	})
	mustRun(t, s, "DROP TABLE wx_t, wx_r")
}
