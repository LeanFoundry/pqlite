package rewrite_test

import (
	"fmt"
	"strings"
	"testing"
)

// TestRowLockPlans: a locking SELECT at the top of a statement, over tables, does not need the writer: it returns
// the rowid of each locked relation after its visible columns, which the session locks (Plan.RowLocks, in the order
// of the columns), and SKIP LOCKED skips in the query, where LIMIT sees it. Every other shape asks pqlite_rowlock
// in the WHERE of its level and keeps the writer.
func TestRowLockPlans(t *testing.T) {
	e := newDMLEnv(t)
	e.rw.RowLocks = true
	e.ddl(`CREATE TABLE lk_t (a integer PRIMARY KEY, b integer)`)
	e.ddl(`CREATE TABLE lk_u (a integer, c integer)`)
	e.ddl(`CREATE VIEW lk_v AS SELECT * FROM lk_t`)
	repl := strings.NewReplacer("{t}", e.table("lk_t"), "{u}", e.table("lk_u"))

	for _, c := range []struct {
		sql    string
		want   string
		locks  string // Phys/Rel/Strength/Wait of each RowLocks entry
		writes bool
	}{
		{`SELECT b FROM lk_t WHERE a = 1 FOR NO KEY UPDATE`,
			`SELECT r1_1.c2 AS c1, r1_1.rowid AS h1 FROM {t} AS r1_1 WHERE (r1_1.c1 = 1)`,
			`{t}/lk_t/3/0`, false},
		{`SELECT b FROM lk_t FOR UPDATE NOWAIT`,
			`SELECT r1_1.c2 AS c1, r1_1.rowid AS h1 FROM {t} AS r1_1`,
			`{t}/lk_t/4/2`, false},
		{`SELECT b FROM lk_t ORDER BY a LIMIT 1 FOR UPDATE SKIP LOCKED`,
			`SELECT r1_1.c2 AS c1, r1_1.rowid AS h1 FROM {t} AS r1_1 WHERE pqlite_rowlock('{t}', r1_1.rowid, 4, 1) ORDER BY r1_1.c1 NULLS LAST LIMIT 1`,
			`{t}/lk_t/4/1`, false},
		{`SELECT x.b FROM lk_t x, lk_u y WHERE x.a = y.a FOR KEY SHARE OF y FOR SHARE OF x`,
			`SELECT r1_1.c2 AS c1, r1_2.rowid AS h1, r1_1.rowid AS h2 FROM {t} AS r1_1 CROSS JOIN {u} AS r1_2 WHERE (r1_1.c1 = r1_2.c1)`,
			`{u}/lk_u/1/0 {t}/lk_t/2/0`, false},
		// A view, a sub-select and a clause inside one are not a plain table: the writer stays and SQLite asks.
		{`SELECT b FROM lk_v WHERE a = 1 FOR UPDATE`,
			`SELECT r1_1.c2 AS c1 FROM (SELECT r2_1.c1 AS c1, r2_1.c2 AS c2 FROM {t} AS r2_1 WHERE pqlite_rowlock('{t}', r2_1.rowid, 4, 0)) AS r1_1 WHERE (r1_1.c1 = 1)`,
			``, true},
		{`SELECT b FROM (SELECT * FROM lk_t FOR SHARE SKIP LOCKED) q`,
			`SELECT r1_1.c2 AS c1 FROM (SELECT r2_1.c1 AS c1, r2_1.c2 AS c2 FROM {t} AS r2_1 WHERE pqlite_rowlock('{t}', r2_1.rowid, 2, 1)) AS r1_1`,
			``, true},
		{`SELECT b FROM lk_t WHERE a IN (SELECT a FROM lk_u FOR UPDATE NOWAIT) FOR UPDATE`,
			`SELECT r1_1.c2 AS c1, r1_1.rowid AS h1 FROM {t} AS r1_1 WHERE (r1_1.c1 IN (SELECT c1 FROM (SELECT r2_1.c1 AS c1 FROM {u} AS r2_1 WHERE pqlite_rowlock('{u}', r2_1.rowid, 4, 2))))`,
			`{t}/lk_t/4/0`, true},
		// A statement with a data-modifying WITH writes.
		{`WITH d AS (DELETE FROM lk_u RETURNING a) SELECT b FROM lk_t FOR UPDATE`,
			`SELECT r1_1.c2 AS c1 FROM {t} AS r1_1 WHERE pqlite_rowlock('{t}', r1_1.rowid, 4, 0)`, ``, true},
	} {
		p, err := e.plan(c.sql)
		if err != nil {
			t.Errorf("%s: %v", c.sql, err)
			continue
		}
		got := strings.Join(describe(p), "\n")
		want := repl.Replace("exec[R] " + c.want)
		if p.Tag == "SELECT" && !strings.Contains(got, want) {
			t.Errorf("%s:\n got: %s\nwant: %s", c.sql, got, want)
		}
		var locks []string
		for _, l := range p.RowLocks {
			locks = append(locks, fmt.Sprintf("%s/%s/%d/%d", l.Phys, l.Rel, l.Strength, l.Wait))
		}
		if g, w := strings.Join(locks, " "), repl.Replace(c.locks); g != w || p.Writes != c.writes {
			t.Errorf("%s: locks %q, writes %v; want %q, %v", c.sql, g, p.Writes, w, c.writes)
		}
	}

	// Without RowLocks the plan is as before: the writer, no hidden column.
	e.rw.RowLocks = false
	p, err := e.plan(`SELECT b FROM lk_t WHERE a = 1 FOR UPDATE`)
	if err != nil || !p.Writes || len(p.RowLocks) != 0 {
		t.Fatalf("without RowLocks: %v, %+v", err, p)
	}
}
