package rewrite_test

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/analyze"
	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/ddl"
	"github.com/LeanFoundry/pqlite/internal/exec"
	"github.com/LeanFoundry/pqlite/internal/parser"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgfunc"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
	"github.com/LeanFoundry/pqlite/internal/rewrite"
	"github.com/LeanFoundry/pqlite/internal/testdb"
)

// dmlEnv is a write transaction on a copy of the template database, as package ddl's tests have it,
// with tables that the statements of a test insert into.
type dmlEnv struct {
	t  *testing.T
	x  *ddl.Ctx
	a  *analyze.Analyzer
	rw *rewrite.Rewriter
}

func newDMLEnv(t *testing.T) *dmlEnv {
	t.Helper()
	ctx := context.Background()
	db, _, _ := testdb.OpenCalls(t, exec.Dispatch, exec.AggDispatch)
	pe := pgtypes.DefaultEnv()
	fn := &pgfunc.Ctx{Env: pe}
	x := &ddl.Ctx{Conn: db.Writer(), User: "postgres", Owner: 10, TopLevel: true, Fn: fn}
	if _, err := x.Conn.Exec(ctx, "BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	tx, err := catalog.NewCache(2<<20).BeginWrite(ctx, x.Conn)
	if err != nil {
		t.Fatal(err)
	}
	x.Tx, x.Names = tx, []string{"$user", "public"}
	if x.Path, err = tx.ResolveSearchPath(ctx, x.Names, "postgres", 0); err != nil {
		t.Fatal(err)
	}
	x.Analyzer = func() *analyze.Analyzer {
		return &analyze.Analyzer{Cat: tx.Snapshot, Path: x.Path, Env: pe, Call: fn.Call, Database: "postgres"}
	}
	t.Cleanup(func() {
		x.Conn.Exec(ctx, "ROLLBACK")
		tx.End()
	})
	rw := &rewrite.Rewriter{Cat: tx.Snapshot, Fold: x.Analyzer().Fold, ConflictTargets: func(ctx context.Context, ix *catalog.Index, tbl *catalog.Class) ([][]string, string, error) {
		return ddl.PhysConflictTargets(ctx, tx.Snapshot, ix, tbl)
	}}
	return &dmlEnv{t: t, x: x, a: x.Analyzer(), rw: rw}
}

// ddl runs the utility statement sql.
func (e *dmlEnv) ddl(sql string) {
	e.t.Helper()
	stmts, err := parser.Parse(sql)
	if err != nil || len(stmts) != 1 {
		e.t.Fatalf("%s: %d statements, %v", sql, len(stmts), err)
	}
	e.x.SQL = sql
	if _, err := ddl.Exec(context.Background(), e.x, stmts[0].Node); err != nil {
		e.t.Fatalf("%s: %v", sql, err)
	}
}

// table returns the SQLite name of the table, t<oid>.
func (e *dmlEnv) table(name string) string {
	e.t.Helper()
	cl, err := e.x.Tx.ClassByName(context.Background(), name, 2200) // public
	if err != nil || cl == nil {
		e.t.Fatalf("table %s: %v", name, err)
	}
	return catalog.PhysTable(cl)
}

// plan analyzes, folds and rewrites the one statement sql.
func (e *dmlEnv) plan(sql string) (*rewrite.Plan, error) {
	e.t.Helper()
	stmts, err := parser.Parse(sql)
	if err != nil || len(stmts) != 1 {
		e.t.Fatalf("%s: %d statements, %v", sql, len(stmts), err)
	}
	ctx := context.Background()
	q, err := e.a.Statement(ctx, sql, stmts[0].Node)
	if err == nil {
		err = e.a.FoldQuery(ctx, q)
	}
	if err != nil {
		return nil, err
	}
	return e.rw.Query(ctx, q)
}

// TestInsertSQL: the SQLite text of an INSERT, with the defaults filled in as rewriteTargetListIU does
// (rewriteHandler.c:808). {t}, {u} and so on stand for the SQLite name of the table ins_<name>. A table
// without live columns, which takes DEFAULT VALUES, cannot be made yet: CREATE TABLE and DROP COLUMN
// refuse to leave a table without columns.
func TestInsertSQL(t *testing.T) {
	e := newDMLEnv(t)
	e.ddl(`CREATE TABLE ins_t (a integer, b text DEFAULT 'dflt', c bigint DEFAULT 7, d boolean)`)
	e.ddl(`CREATE TABLE ins_u (x integer, y text)`)
	e.ddl(`CREATE TABLE ins_s (id serial, n text)`)
	e.ddl(`CREATE TABLE ins_f (a float8 DEFAULT 1.5, b integer DEFAULT 2.7::float8)`)
	e.ddl(`CREATE TABLE ins_d (a integer, gone integer DEFAULT 3, b integer DEFAULT 5)`)
	e.ddl(`ALTER TABLE ins_d DROP COLUMN gone`)
	repl := strings.NewReplacer("{t}", e.table("ins_t"), "{u}", e.table("ins_u"), "{s}", e.table("ins_s"),
		"{d}", e.table("ins_d"), "{f}", e.table("ins_f"))
	seq, err := e.x.Tx.ClassByName(context.Background(), "ins_s_id_seq", 2200)
	if err != nil || seq == nil {
		t.Fatalf("sequence: %v", err)
	}

	const vals = `(SELECT column1 AS c1, column2 AS c2, column3 AS c3, column4 AS c4 FROM (VALUES `
	for _, c := range []struct{ sql, want string }{
		{`INSERT INTO ins_t VALUES (1, 'one', 10, true)`,
			`INSERT INTO {t} (c1, c2, c3, c4) VALUES (1, 'one', 10, 1)`},
		{`INSERT INTO ins_t (d, a) VALUES (false, 5)`,
			`INSERT INTO {t} (c1, c2, c3, c4) VALUES (5, 'dflt', 7, 0)`},
		{`INSERT INTO ins_t (a) VALUES (9 + 1)`,
			`INSERT INTO {t} (c1, c2, c3, c4) VALUES (10, 'dflt', 7, NULL)`},
		{`INSERT INTO ins_t VALUES (8, DEFAULT, DEFAULT, DEFAULT)`,
			`INSERT INTO {t} (c1, c2, c3, c4) VALUES (8, 'dflt', 7, NULL)`},
		{`INSERT INTO ins_t DEFAULT VALUES`,
			`INSERT INTO {t} (c1, c2, c3, c4) VALUES (NULL, 'dflt', 7, NULL)`},
		{`INSERT INTO ins_t VALUES (2, 'two', DEFAULT, DEFAULT), (3, 'three', 30, DEFAULT)`,
			`INSERT INTO {t} (c1, c2, c3, c4) SELECT r1_2.c1, r1_2.c2, r1_2.c3, r1_2.c4 FROM ` + vals +
				`(2, 'two', 7, NULL), (3, 'three', 30, NULL))) AS r1_2`},
		// A column list in another order: the VALUES columns feed the columns they are assigned to.
		{`INSERT INTO ins_t (b, a) VALUES (DEFAULT, 6), ('seven', 7)`,
			`INSERT INTO {t} (c1, c2, c3, c4) SELECT r1_2.c2, r1_2.c1, 7, NULL FROM ` +
				`(SELECT column1 AS c1, column2 AS c2 FROM (VALUES ('dflt', 6), ('seven', 7))) AS r1_2`},
		{`INSERT INTO ins_u SELECT 1, 'a' WHERE false`,
			`INSERT INTO {u} (c1, c2) SELECT r1_2.c1, 'a' FROM (SELECT 1 AS c1, 'a' AS c2 WHERE 0) AS r1_2`},
		{`INSERT INTO ins_u (y, x) SELECT b, a FROM ins_t`,
			`INSERT INTO {u} (c1, c2) SELECT r1_2.c2, r1_2.c1 FROM ` +
				`(SELECT r2_1.c2 AS c1, r2_1.c1 AS c2 FROM {t} AS r2_1) AS r1_2`},
		// A default is folded: the numeric 1.5 is a float8 constant, and the float8 cast of 2.7 an integer.
		{`INSERT INTO ins_f (b) VALUES (1)`, `INSERT INTO {f} (c1, c2) VALUES (1.5e+00, 1)`},
		{`INSERT INTO ins_f VALUES (DEFAULT, DEFAULT)`, `INSERT INTO {f} (c1, c2) VALUES (1.5e+00, 3)`},
		{`INSERT INTO ins_f VALUES (DEFAULT, 4), (0.5, DEFAULT)`,
			`INSERT INTO {f} (c1, c2) SELECT r1_2.c1, r1_2.c2 FROM (SELECT column1 AS c1, column2 AS c2 FROM (VALUES (1.5e+00, 4), (5e-01, 3))) AS r1_2`},
		// A dropped column is not in the list and keeps NULL.
		{`INSERT INTO ins_d (a) VALUES (1)`,
			`INSERT INTO {d} (c1, c3) VALUES (1, 5)`},
		// Without an identity column, OVERRIDING changes nothing.
		{`INSERT INTO ins_u OVERRIDING SYSTEM VALUE VALUES (1, 'a')`,
			`INSERT INTO {u} (c1, c2) VALUES (1, 'a')`},
	} {
		p, err := e.plan(c.sql)
		want := repl.Replace(c.want)
		if strings.HasPrefix(want, "ERROR ") {
			if err == nil || !strings.HasPrefix(want, "ERROR "+sqlstate(err)) {
				t.Errorf("%s: error %v, want %s", c.sql, err, want)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %v", c.sql, err)
			continue
		}
		if len(p.Steps) != 1 || p.Tag != "INSERT" || !p.Writes || p.Result != nil {
			t.Errorf("%s: plan %+v, want one step, tag INSERT, Writes, no Result", c.sql, p)
			continue
		}
		s, ok := p.Steps[0].(rewrite.ExecSQL)
		if !ok || !s.Counts || s.Returns {
			t.Errorf("%s: step %+v, want an ExecSQL with Counts and no Returns", c.sql, p.Steps[0])
			continue
		}
		if s.SQL != want {
			t.Errorf("%s:\n got: %s\nwant: %s", c.sql, s.SQL, want)
		}
	}

	// A serial column takes nextval (function 1574) of its sequence, under the cast to integer (function
	// 480), once per row.
	nextval := "pgi(480, pgv(1574, " + strconv.FormatUint(uint64(seq.OID), 10) + "))"
	for _, c := range []struct{ sql, want string }{
		{`INSERT INTO ins_s (n) VALUES ('a')`,
			`INSERT INTO {s} (c1, c2) VALUES (` + nextval + `, 'a')`},
		{`INSERT INTO ins_s (n) VALUES ('a'), ('b')`,
			`INSERT INTO {s} (c1, c2) SELECT ` + nextval + `, r1_2.c1 FROM (SELECT column1 AS c1 FROM (VALUES ('a'), ('b'))) AS r1_2`},
		{`INSERT INTO ins_s VALUES (DEFAULT, 'a'), (DEFAULT, 'b')`,
			`INSERT INTO {s} (c1, c2) SELECT r1_2.c1, r1_2.c2 FROM (SELECT column1 AS c1, column2 AS c2 FROM (SELECT ` + nextval + ` AS column1, 'a' AS column2 UNION ALL VALUES (` + nextval + `, 'b'))) AS r1_2`},
	} {
		p, err := e.plan(c.sql)
		if err != nil {
			t.Errorf("%s: %v", c.sql, err)
			continue
		}
		if got, want := p.Steps[0].(rewrite.ExecSQL).SQL, repl.Replace(c.want); got != want {
			t.Errorf("%s:\n got: %s\nwant: %s", c.sql, got, want)
		}
	}

	// Errors of the analyzer reach the caller as they are.
	for _, c := range []struct{ sql, code string }{
		{`INSERT INTO ins_t (nosuch) VALUES (1)`, pgerr.UndefinedColumn},
		{`INSERT INTO ins_t (d) VALUES (3)`, pgerr.DatatypeMismatch},
	} {
		if _, err := e.plan(c.sql); err == nil || sqlstate(err) != c.code {
			t.Errorf("%s: error %v, want %s", c.sql, err, c.code)
		}
	}
}

// dmlPlan checks the shape of an UPDATE or DELETE plan and returns the text of its one step.
func dmlPlan(t *testing.T, e *dmlEnv, sql, tag string) (string, bool) {
	t.Helper()
	p, err := e.plan(sql)
	if err != nil {
		t.Errorf("%s: %v", sql, err)
		return "", false
	}
	if len(p.Steps) != 1 || p.Tag != tag || !p.Writes || p.Result != nil {
		t.Errorf("%s: plan %+v, want one step, tag %s, Writes, no Result", sql, p, tag)
		return "", false
	}
	s, ok := p.Steps[0].(rewrite.ExecSQL)
	if !ok || !s.Counts || s.Returns {
		t.Errorf("%s: step %+v, want an ExecSQL with Counts and no Returns", sql, p.Steps[0])
		return "", false
	}
	return s.SQL, true
}

// TestUpdateSQL: the SQLite text of an UPDATE. {t}, {u} and so on stand for the SQLite name of the table
// upd_<name>.
func TestUpdateSQL(t *testing.T) {
	e := newDMLEnv(t)
	e.ddl(`CREATE TABLE upd_t (a integer, b text DEFAULT 'dflt', c bigint DEFAULT 7)`)
	e.ddl(`CREATE TABLE upd_u (k integer, v text)`)
	e.ddl(`CREATE TABLE upd_s (id serial, n text)`)
	e.ddl(`CREATE SEQUENCE upd_sq`)
	e.ddl(`CREATE TABLE upd_f (a float8 DEFAULT 1.5, b integer)`)
	e.ddl(`CREATE TABLE upd_v (a integer CHECK (a > 0), b integer, c integer)`)
	e.ddl(`CREATE TABLE upd_n (a integer, b integer, c integer, d integer)`)
	e.ddl(`ALTER TABLE upd_n ADD CONSTRAINT upd_n_a CHECK (a <> 0)`)
	e.ddl(`ALTER TABLE upd_n ADD CONSTRAINT upd_n_b CHECK (b > 0) NOT VALID`)
	e.ddl(`ALTER TABLE upd_n ADD CONSTRAINT upd_n_cd CHECK (c < d) NOT VALID`)
	repl := strings.NewReplacer("{t}", e.table("upd_t"), "{u}", e.table("upd_u"), "{s}", e.table("upd_s"),
		"{f}", e.table("upd_f"), "{v}", e.table("upd_v"), "{n}", e.table("upd_n"))
	seq, err := e.x.Tx.ClassByName(context.Background(), "upd_s_id_seq", 2200)
	if err != nil || seq == nil {
		t.Fatalf("sequence: %v", err)
	}
	// nextval (function 1574) of the sequence, under the cast to integer (function 480).
	nextval := "pgi(480, pgv(1574, " + strconv.FormatUint(uint64(seq.OID), 10) + "))"

	for _, c := range []struct{ sql, want string }{
		{`UPDATE upd_t SET c = 11 WHERE a = 1`,
			`UPDATE {t} AS r1_1 SET c3 = 11 WHERE (r1_1.c1 = 1)`},
		{`UPDATE upd_t SET b = 'x'`,
			`UPDATE {t} AS r1_1 SET c2 = 'x'`},
		// The SET list reads old values.
		{`UPDATE upd_t SET c = c + a, b = b || 'x' WHERE a >= 2`,
			`UPDATE {t} AS r1_1 SET c2 = (r1_1.c2 || 'x'), c3 = pgi(1274, r1_1.c3, r1_1.c1) WHERE (r1_1.c1 >= 2)`},
		{`UPDATE upd_t SET a = c, c = a`,
			`UPDATE {t} AS r1_1 SET c1 = pgi(480, r1_1.c3), c3 = pgi(481, r1_1.c1)`},
		{`UPDATE upd_t SET b = DEFAULT WHERE a = 3`,
			`UPDATE {t} AS r1_1 SET c2 = 'dflt' WHERE (r1_1.c1 = 3)`},
		{`UPDATE upd_t SET a = DEFAULT, c = DEFAULT`,
			`UPDATE {t} AS r1_1 SET c1 = NULL, c3 = 7`},
		// A default is folded, as for an INSERT: 1.5 is numeric in the catalog.
		{`UPDATE upd_f SET a = DEFAULT`, `UPDATE {f} AS r1_1 SET c1 = 1.5e+00`},
		// A multiple assignment is one entry per column.
		{`UPDATE upd_t SET (b, c) = ('pair', -1) WHERE a = 4`,
			`UPDATE {t} AS r1_1 SET c2 = 'pair', c3 = -1 WHERE (r1_1.c1 = 4)`},
		{`UPDATE upd_t SET (b, c) = (DEFAULT, 5)`,
			`UPDATE {t} AS r1_1 SET c2 = 'dflt', c3 = 5`},
		{`UPDATE upd_t SET b = 'in u' WHERE a IN (SELECT k FROM upd_u)`,
			`UPDATE {t} AS r1_1 SET c2 = 'in u' WHERE (r1_1.c1 IN (SELECT c1 FROM (SELECT r2_1.c1 AS c1 FROM {u} AS r2_1)))`},
		{`UPDATE upd_t SET b = (SELECT v FROM upd_u WHERE k = upd_t.a) WHERE a = 1`,
			`UPDATE {t} AS r1_1 SET c2 = (SELECT pga(-30, c1) FROM (SELECT * FROM (SELECT r2_1.c2 AS c1 FROM {u} AS r2_1 WHERE (r2_1.c1 = r1_1.c1)) LIMIT 2)) WHERE (r1_1.c1 = 1)`},
		// UPDATE ... FROM is native SQLite: the target is not among the FROM items.
		{`UPDATE upd_t t SET c = t.c * 2 FROM upd_u u WHERE u.k = t.a AND u.v = 'uno'`,
			`UPDATE {t} AS r1_1 SET c3 = pgi(1276, r1_1.c3, 2) FROM {u} AS r1_2 WHERE ((r1_2.c1 = r1_1.c1) AND (r1_2.c2 = 'uno'))`},
		{`UPDATE upd_t SET b = u.v FROM upd_u u JOIN upd_u w ON w.k = u.k WHERE u.k = a`,
			`UPDATE {t} AS r1_1 SET c2 = r1_2.c2 FROM {u} AS r1_2 JOIN {u} AS r1_3 ON (r1_3.c1 = r1_2.c1) WHERE (r1_2.c1 = r1_1.c1)`},
		{`UPDATE upd_t SET b = u.v FROM upd_u u, upd_u w`,
			`UPDATE {t} AS r1_1 SET c2 = r1_2.c2 FROM {u} AS r1_2 CROSS JOIN {u} AS r1_3`},
		// A volatile SET expression is evaluated once per row without FROM; with it, once per row of the join, by
		// the worklist (TestReturningPlans).
		{`UPDATE upd_s SET id = DEFAULT`, `UPDATE {s} AS r1_1 SET c1 = ` + nextval},
		{`UPDATE upd_s SET n = 'x' FROM upd_u WHERE k = id`,
			`UPDATE {s} AS r1_1 SET c2 = 'x' FROM {u} AS r1_2 WHERE (r1_2.c1 = r1_1.c1)`},
		// R10: a NOT VALID CHECK is checked on every UPDATE of the row, so the columns that it reads and the SET
		// leaves alone are assigned to themselves; a validated CHECK does not need it.
		{`UPDATE upd_v SET a = 5`, `UPDATE {v} AS r1_1 SET c1 = 5`},
		{`UPDATE upd_n SET a = 5`, `UPDATE {n} AS r1_1 SET c1 = 5, c2 = r1_1.c2, c3 = r1_1.c3, c4 = r1_1.c4`},
		{`UPDATE upd_n SET c = 1`, `UPDATE {n} AS r1_1 SET c3 = 1, c2 = r1_1.c2, c4 = r1_1.c4`},
		{`UPDATE upd_n SET (b, c, d) = (1, 2, 3)`, `UPDATE {n} AS r1_1 SET c2 = 1, c3 = 2, c4 = 3`},
		{`UPDATE upd_n u SET c = 1 FROM upd_u WHERE k = u.a`,
			`UPDATE {n} AS r1_1 SET c3 = 1, c2 = r1_1.c2, c4 = r1_1.c4 FROM {u} AS r1_2 WHERE (r1_2.c1 = r1_1.c1)`},
		// R20: a sub-select of the SET list that reads the target needs the values computed first.
		{`UPDATE upd_t SET c = (SELECT max(a) FROM upd_t t2 WHERE t2.b = upd_t.b)`,
			`UPDATE {t} SET c3 = w.v1 FROM (SELECT r1_1.rowid AS rid, pgi(481, (SELECT pga(-30, c1) FROM (SELECT * FROM (SELECT c1 FROM (SELECT max(r2_1.c1) AS c1, count(*) AS cj FROM {t} AS r2_1 WHERE (r2_1.c2 = r1_1.c2))) LIMIT 2))) AS v1 FROM {t} AS r1_1) AS w WHERE {t}.rowid = w.rid`},
		{`UPDATE upd_t SET b = 'y', c = (SELECT count(*) FROM upd_t) WHERE a > 1`,
			`UPDATE {t} SET c2 = w.v1, c3 = w.v2 FROM (SELECT r1_1.rowid AS rid, 'y' AS v1, (SELECT pga(-30, c1) FROM (SELECT * FROM (SELECT c1 FROM (SELECT count(*) AS c1, count(*) AS cj FROM {t} AS r2_1)) LIMIT 2)) AS v2 FROM {t} AS r1_1 WHERE (r1_1.c1 > 1)) AS w WHERE {t}.rowid = w.rid`},
		{`UPDATE upd_t t SET c = (SELECT count(*) FROM upd_u WHERE k IN (SELECT a FROM upd_t)) FROM upd_u u WHERE u.k = t.a`,
			`UPDATE {t} SET c3 = w.v1 FROM (SELECT r1_1.rowid AS rid, (SELECT pga(-30, c1) FROM (SELECT * FROM (SELECT c1 FROM (SELECT count(*) AS c1, count(*) AS cj FROM {u} AS r2_1 WHERE (r2_1.c1 IN (SELECT c1 FROM (SELECT r3_1.c1 AS c1 FROM {t} AS r3_1))))) LIMIT 2)) AS v1 FROM {t} AS r1_1 CROSS JOIN {u} AS r1_2 WHERE (r1_2.c1 = r1_1.c1)) AS w WHERE {t}.rowid = w.rid`},
		{`UPDATE upd_n SET a = (SELECT max(a) FROM upd_n)`,
			`UPDATE {n} SET c1 = w.v1, c2 = {n}.c2, c3 = {n}.c3, c4 = {n}.c4 FROM (SELECT r1_1.rowid AS rid, (SELECT pga(-30, c1) FROM (SELECT * FROM (SELECT c1 FROM (SELECT max(r2_1.c1) AS c1, count(*) AS cj FROM {n} AS r2_1)) LIMIT 2)) AS v1 FROM {n} AS r1_1) AS w WHERE {n}.rowid = w.rid`},
		{`UPDATE upd_sq SET last_value = 5`, `ERROR 42809`},
		{`UPDATE upd_sq SET nosuch = 5`, `ERROR 42703`},
		{`UPDATE pg_am SET amname = 'x'`, `ERROR 0A000`},
		{`UPDATE upd_u SET k = 1, k = 2`, `ERROR 42601`},
	} {
		want := repl.Replace(c.want)
		if strings.HasPrefix(want, "ERROR ") {
			if _, err := e.plan(c.sql); err == nil || !strings.HasPrefix(want, "ERROR "+sqlstate(err)) {
				t.Errorf("%s: error %v, want %s", c.sql, err, want)
			}
			continue
		}
		if got, ok := dmlPlan(t, e, c.sql, "UPDATE"); ok && got != want {
			t.Errorf("%s:\n got: %s\nwant: %s", c.sql, got, want)
		}
	}
}

// TestDeleteSQL: the SQLite text of a DELETE. {t} and {u} stand for the SQLite name of the table del_<name>.
func TestDeleteSQL(t *testing.T) {
	e := newDMLEnv(t)
	e.ddl(`CREATE TABLE del_t (a integer, b text)`)
	e.ddl(`CREATE TABLE del_u (k integer, v text)`)
	e.ddl(`CREATE SEQUENCE del_sq`)
	repl := strings.NewReplacer("{t}", e.table("del_t"), "{u}", e.table("del_u"))

	for _, c := range []struct{ sql, want string }{
		{`DELETE FROM del_t`, `DELETE FROM {t} AS r1_1`},
		{`DELETE FROM del_t WHERE a = 1`, `DELETE FROM {t} AS r1_1 WHERE (r1_1.c1 = 1)`},
		{`DELETE FROM del_t AS x WHERE x.b = 'one'`, `DELETE FROM {t} AS r1_1 WHERE (r1_1.c2 = 'one')`},
		{`DELETE FROM del_t WHERE a IN (SELECT k FROM del_u WHERE v = 'x')`,
			`DELETE FROM {t} AS r1_1 WHERE (r1_1.c1 IN (SELECT c1 FROM (SELECT r2_1.c1 AS c1 FROM {u} AS r2_1 WHERE (r2_1.c2 = 'x'))))`},
		{`DELETE FROM del_t t WHERE EXISTS (SELECT 1 FROM del_u u WHERE u.k + 1 = t.a)`,
			`DELETE FROM {t} AS r1_1 WHERE EXISTS (SELECT 1 AS c1 FROM {u} AS r2_1 WHERE (pgi(-1, r2_1.c1 + 1) = r1_1.c1))`},
		// SQLite has no USING: the target rows are found by a sub-select over every item.
		{`DELETE FROM del_t t USING del_u u WHERE u.k = t.a`,
			`DELETE FROM {t} WHERE rowid IN (SELECT r1_1.rowid FROM {t} AS r1_1 CROSS JOIN {u} AS r1_2 WHERE (r1_2.c1 = r1_1.c1))`},
		{`DELETE FROM del_t USING del_u u JOIN del_u w ON w.k = u.k WHERE u.k = a`,
			`DELETE FROM {t} WHERE rowid IN (SELECT r1_1.rowid FROM {t} AS r1_1 CROSS JOIN ({u} AS r1_2 JOIN {u} AS r1_3 ON (r1_3.c1 = r1_2.c1)) WHERE (r1_2.c1 = r1_1.c1))`},
		{`DELETE FROM del_t USING del_u`, `DELETE FROM {t} WHERE rowid IN (SELECT r1_1.rowid FROM {t} AS r1_1 CROSS JOIN {u} AS r1_2)`},
		{`DELETE FROM del_sq`, `ERROR 42809`},
		{`DELETE FROM pg_am`, `ERROR 0A000`},
		{`DELETE FROM del_t WHERE a = 'x'`, `ERROR 22P02`},
		{`DELETE FROM del_t WHERE nosuch = 1`, `ERROR 42703`},
	} {
		want := repl.Replace(c.want)
		if strings.HasPrefix(want, "ERROR ") {
			if _, err := e.plan(c.sql); err == nil || !strings.HasPrefix(want, "ERROR "+sqlstate(err)) {
				t.Errorf("%s: error %v, want %s", c.sql, err, want)
			}
			continue
		}
		if got, ok := dmlPlan(t, e, c.sql, "DELETE"); ok && got != want {
			t.Errorf("%s:\n got: %s\nwant: %s", c.sql, got, want)
		}
	}
}

// describe is the steps of a plan, one line each: the kind with its flags, then the SQL.
func describe(p *rewrite.Plan) []string {
	var out []string
	for _, s := range p.Steps {
		switch s := s.(type) {
		case rewrite.ExecSQL:
			var flags string
			if s.Returns {
				flags += "R"
			}
			if s.Counts {
				flags += "C"
			}
			out = append(out, "exec["+flags+"] "+s.SQL)
		case rewrite.Materialize:
			out = append(out, "mat "+s.Into+"("+s.Cols+") "+s.SQL)
		default:
			out = append(out, "?")
		}
	}
	return out
}

// TestReturningPlans: the steps of an INSERT, UPDATE or DELETE with RETURNING (plan WP2.6 Part D, R4). An INSERT,
// an UPDATE without FROM and a DELETE without USING use the RETURNING of SQLite, with the columns of the target
// as t<oid>.c<n>. An UPDATE ... FROM and a DELETE ... USING go through a worklist, and a sub-select of RETURNING
// over the target that the returned row does not enter is evaluated before the write (R21).
func TestReturningPlans(t *testing.T) {
	e := newDMLEnv(t)
	e.ddl(`CREATE TABLE rp_t (a integer, b text DEFAULT 'd')`)
	e.ddl(`CREATE TABLE rp_u (k integer, v text)`)
	e.ddl(`CREATE TABLE rp_s (id serial, n text)`)
	e.ddl(`CREATE TABLE rp_n (a integer, b integer)`)
	e.ddl(`ALTER TABLE rp_n ADD CONSTRAINT rp_n_b CHECK (b > 0) NOT VALID`)
	repl := strings.NewReplacer("{t}", e.table("rp_t"), "{u}", e.table("rp_u"), "{s}", e.table("rp_s"), "{n}", e.table("rp_n"))
	const count = `(SELECT pga(-30, c1) FROM (SELECT * FROM (SELECT c1 FROM (SELECT count(*) AS c1, count(*) AS cj FROM {t} AS r2_1)) LIMIT 2))`
	seq, err := e.x.Tx.ClassByName(context.Background(), "rp_s_id_seq", 2200)
	if err != nil || seq == nil {
		t.Fatalf("sequence: %v", err)
	}
	nextval := "pgi(480, pgv(1574, " + strconv.FormatUint(uint64(seq.OID), 10) + "))"

	for _, c := range []struct {
		sql  string
		want []string
		cols []string
	}{
		{`INSERT INTO rp_t (a, b) VALUES (1, 'x') RETURNING a, b || '!' AS bang`,
			[]string{`exec[RC] INSERT INTO {t} (c1, c2) VALUES (1, 'x') RETURNING {t}.c1, ({t}.c2 || '!')`}, []string{"a", "bang"}},
		{`INSERT INTO rp_t (a) VALUES (1), (2) RETURNING *`,
			[]string{`exec[RC] INSERT INTO {t} (c1, c2) SELECT r1_2.c1, 'd' FROM (SELECT column1 AS c1 FROM (VALUES (1), (2))) AS r1_2 RETURNING {t}.c1, {t}.c2`}, []string{"a", "b"}},
		{`INSERT INTO rp_t (a, b) SELECT k, v FROM rp_u RETURNING a`,
			[]string{`exec[RC] INSERT INTO {t} (c1, c2) SELECT r1_2.c1, r1_2.c2 FROM (SELECT r2_1.c1 AS c1, r2_1.c2 AS c2 FROM {u} AS r2_1) AS r1_2 RETURNING {t}.c1`}, []string{"a"}},
		{`UPDATE rp_t SET b = 'z' WHERE a = 1 RETURNING a, b`,
			[]string{`exec[RC] UPDATE {t} AS r1_1 SET c2 = 'z' WHERE (r1_1.c1 = 1) RETURNING {t}.c1, {t}.c2`}, []string{"a", "b"}},
		// R20 and RETURNING: SQLite takes RETURNING on the UPDATE ... FROM of the values.
		{`UPDATE rp_t SET a = (SELECT count(*) FROM rp_t) RETURNING a`,
			[]string{`exec[RC] UPDATE {t} SET c1 = w.v1 FROM (SELECT r1_1.rowid AS rid, pgi(480, ` + count + `) AS v1 FROM {t} AS r1_1) AS w WHERE {t}.rowid = w.rid RETURNING {t}.c1`}, []string{"a"}},
		{`DELETE FROM rp_t WHERE a = 1 RETURNING *`,
			[]string{`exec[RC] DELETE FROM {t} AS r1_1 WHERE (r1_1.c1 = 1) RETURNING {t}.c1, {t}.c2`}, []string{"a", "b"}},
		// The worklist: the target rowid, the values of the SET list for every row of the join, and the columns of the
		// other FROM items that RETURNING reads.
		{`UPDATE rp_t t SET b = u.v FROM rp_u u WHERE u.k = t.a RETURNING t.a, t.b, u.v, u.k + 1`,
			[]string{
				`mat pqlite_w1(rid INTEGER PRIMARY KEY, v1, v2, v3) SELECT r1_1.rowid AS rid, r1_2.c2 AS v1, r1_2.c2 AS v2, r1_2.c1 AS v3 FROM {t} AS r1_1 CROSS JOIN {u} AS r1_2 WHERE (r1_2.c1 = r1_1.c1)`,
				`exec[C] UPDATE {t} SET c2 = w.v1 FROM temp.pqlite_w1 AS w WHERE {t}.rowid = w.rid`,
				`exec[R] SELECT {t}.c1, {t}.c2, w.v2, pgi(-1, w.v3 + 1) FROM temp.pqlite_w1 AS w CROSS JOIN {t} ON {t}.rowid = w.rid ORDER BY w.rid`},
			[]string{"a", "b", "v", "?column?"}},
		{`UPDATE rp_s SET id = DEFAULT FROM rp_u WHERE k = id RETURNING n, v`,
			[]string{
				`mat pqlite_w1(rid INTEGER PRIMARY KEY, v1, v2) SELECT r1_1.rowid AS rid, ` + nextval + ` AS v1, r1_2.c2 AS v2 FROM {s} AS r1_1 CROSS JOIN {u} AS r1_2 WHERE (r1_2.c1 = r1_1.c1)`,
				`exec[C] UPDATE {s} SET c1 = w.v1 FROM temp.pqlite_w1 AS w WHERE {s}.rowid = w.rid`,
				`exec[R] SELECT {s}.c2, w.v2 FROM temp.pqlite_w1 AS w CROSS JOIN {s} ON {s}.rowid = w.rid ORDER BY w.rid`},
			[]string{"n", "v"}},
		// R10 holds in the worklist form too.
		{`UPDATE rp_n SET a = 1 FROM rp_u WHERE k = a RETURNING a`,
			[]string{
				`mat pqlite_w1(rid INTEGER PRIMARY KEY, v1) SELECT r1_1.rowid AS rid, 1 AS v1 FROM {n} AS r1_1 CROSS JOIN {u} AS r1_2 WHERE (r1_2.c1 = r1_1.c1)`,
				`exec[C] UPDATE {n} SET c1 = w.v1, c2 = {n}.c2 FROM temp.pqlite_w1 AS w WHERE {n}.rowid = w.rid`,
				`exec[R] SELECT {n}.c1 FROM temp.pqlite_w1 AS w CROSS JOIN {n} ON {n}.rowid = w.rid ORDER BY w.rid`},
			[]string{"a"}},
		{`DELETE FROM rp_t t USING rp_u u WHERE u.k = t.a RETURNING t.a, u.v`,
			[]string{
				`mat pqlite_w1(rid INTEGER PRIMARY KEY, v1) SELECT r1_1.rowid AS rid, r1_2.c2 AS v1 FROM {t} AS r1_1 CROSS JOIN {u} AS r1_2 WHERE (r1_2.c1 = r1_1.c1)`,
				`exec[RC] DELETE FROM {t} WHERE rowid IN (SELECT rid FROM temp.pqlite_w1) RETURNING {t}.c1, (SELECT v1 FROM temp.pqlite_w1 WHERE rid = {t}.rowid)`},
			[]string{"a", "v"}},
		// A volatile SET with FROM and no RETURNING is a worklist too: SQLite would draw once for each target row, and
		// PostgreSQL draws once for each row of the join. There is no SELECT step.
		{`UPDATE rp_s SET id = DEFAULT FROM rp_u WHERE k = id`,
			[]string{
				`mat pqlite_w1(rid INTEGER PRIMARY KEY, v1) SELECT r1_1.rowid AS rid, ` + nextval + ` AS v1 FROM {s} AS r1_1 CROSS JOIN {u} AS r1_2 WHERE (r1_2.c1 = r1_1.c1)`,
				`exec[C] UPDATE {s} SET c1 = w.v1 FROM temp.pqlite_w1 AS w WHERE {s}.rowid = w.rid`},
			nil},
		// R21: a sub-select over the target that the returned row does not enter is evaluated before the write; the
		// statement tests its rows (one for EXISTS, two for a scalar).
		{`INSERT INTO rp_t (a) VALUES (5) RETURNING (SELECT count(*) FROM rp_t) AS before_count`,
			[]string{
				`mat pqlite_i1() SELECT * FROM (SELECT c1 FROM (SELECT count(*) AS c1, count(*) AS cj FROM {t} AS r2_1)) LIMIT 2`,
				`exec[RC] INSERT INTO {t} (c1, c2) VALUES (5, 'd') RETURNING (SELECT pga(-30, c1) FROM (SELECT * FROM (SELECT * FROM temp.pqlite_i1) LIMIT 2))`},
			[]string{"before_count"}},
		{`DELETE FROM rp_t WHERE a = 1 RETURNING a, EXISTS (SELECT 1 FROM rp_t WHERE a = 2)`,
			[]string{
				`mat pqlite_i1() SELECT * FROM (SELECT 1 AS c1 FROM {t} AS r2_1 WHERE (r2_1.c1 = 2)) LIMIT 1`,
				`exec[RC] DELETE FROM {t} AS r1_1 WHERE (r1_1.c1 = 1) RETURNING {t}.c1, EXISTS (SELECT * FROM temp.pqlite_i1)`},
			[]string{"a", "exists"}},
		// The test expression of ANY may use the returned row when the sub-select does not: its rows are evaluated before
		// the write, and the statement tests them.
		{`INSERT INTO rp_t (a) VALUES (5) RETURNING a IN (SELECT a FROM rp_t)`,
			[]string{
				`mat pqlite_i1() SELECT r2_1.c1 AS c1 FROM {t} AS r2_1`,
				`exec[RC] INSERT INTO {t} (c1, c2) VALUES (5, 'd') RETURNING ({t}.c1 IN (SELECT c1 FROM (SELECT * FROM temp.pqlite_i1)))`},
			[]string{"?column?"}},
		// A sub-select over another table stays in the RETURNING, also when it reads the returned row.
		{`INSERT INTO rp_t (a) VALUES (5) RETURNING (SELECT max(k) FROM rp_u WHERE k = a)`,
			[]string{`exec[RC] INSERT INTO {t} (c1, c2) VALUES (5, 'd') RETURNING (SELECT pga(-30, c1) FROM (SELECT * FROM (SELECT c1 FROM (SELECT max(r2_1.c1) AS c1, count(*) AS cj FROM {u} AS r2_1 WHERE (r2_1.c1 = {t}.c1))) LIMIT 2))`},
			[]string{"max"}},
	} {
		p, err := e.plan(c.sql)
		if err != nil {
			t.Errorf("%s: %v", c.sql, err)
			continue
		}
		got := strings.Join(describe(p), "\n")
		want := repl.Replace(strings.Join(c.want, "\n"))
		if got != want {
			t.Errorf("%s:\n got: %s\nwant: %s", c.sql, got, want)
		}
		var names []string
		for _, col := range p.Result {
			names = append(names, col.Name)
		}
		if strings.Join(names, ",") != strings.Join(c.cols, ",") || !p.Writes || p.Tag == "SELECT" {
			t.Errorf("%s: result %v, tag %s, writes %v, want columns %v", c.sql, names, p.Tag, p.Writes, c.cols)
		}
	}
}

// TestReturningErrors: what RETURNING refuses. A sequence is 42809 whatever the RETURNING list says (m4, as
// CheckValidResultRel in execMain.c:1086 does after parse analysis); OLD and NEW and a sub-select that reads the
// target and use the returned row are 0A000 (R21).
func TestReturningErrors(t *testing.T) {
	e := newDMLEnv(t)
	e.ddl(`CREATE TABLE re_t (a integer, b text)`)
	e.ddl(`CREATE TABLE re_u (k integer)`)
	e.ddl(`CREATE SEQUENCE re_sq`)
	for _, c := range []struct{ sql, code, msg string }{
		{`UPDATE re_sq SET last_value = 5 RETURNING last_value`, pgerr.WrongObjectType, `cannot change sequence "re_sq"`},
		{`DELETE FROM re_sq RETURNING 1`, pgerr.WrongObjectType, `cannot change sequence "re_sq"`},
		{`INSERT INTO re_sq VALUES (1, 1, true) RETURNING 1`, pgerr.WrongObjectType, `cannot change sequence "re_sq"`},
		{`INSERT INTO re_t (a) VALUES (1) RETURNING old.a`, pgerr.FeatureNotSupported, "OLD and NEW in RETURNING is not supported in pqlite yet"},
		{`UPDATE re_t SET a = 1 RETURNING WITH (NEW AS n) n.a`, pgerr.FeatureNotSupported, "OLD and NEW in RETURNING is not supported in pqlite yet"},
		{`INSERT INTO re_t (a) VALUES (1) RETURNING (SELECT count(*) FROM re_t x WHERE x.a = re_t.a)`,
			pgerr.FeatureNotSupported, "RETURNING subquery over the target table is not supported in pqlite yet"},
		{`UPDATE re_t SET a = 1 RETURNING a = ANY (SELECT a FROM re_t x WHERE x.a = re_t.a)`,
			pgerr.FeatureNotSupported, "RETURNING subquery over the target table is not supported in pqlite yet"},
		{`DELETE FROM re_t RETURNING (SELECT max(k) FROM re_u WHERE k IN (SELECT x.a FROM re_t x WHERE x.a = re_t.a))`,
			pgerr.FeatureNotSupported, "RETURNING subquery over the target table is not supported in pqlite yet"},
		{`DELETE FROM re_t RETURNING (SELECT x.a FROM re_t x WHERE x.b = (SELECT max(k)::text FROM re_u WHERE k = re_t.a))`,
			pgerr.FeatureNotSupported, "RETURNING subquery over the target table is not supported in pqlite yet"},
	} {
		_, err := e.plan(c.sql)
		var pe *pgerr.Error
		if !errors.As(err, &pe) || pe.Code != c.code || pe.Message != c.msg {
			t.Errorf("%s: error %v, want %s %s", c.sql, err, c.code, c.msg)
		}
	}
	// An uncorrelated sub-select over the target, at any depth, is evaluated before the write.
	for _, sql := range []string{
		`DELETE FROM re_t RETURNING (SELECT max(k) FROM re_u WHERE k IN (SELECT a FROM re_t))`,
		`INSERT INTO re_t (a) VALUES (1) RETURNING a, (SELECT count(*) FROM re_t), 1 = ANY (SELECT a FROM re_t)`,
		`UPDATE re_t SET a = 1 RETURNING a IN (SELECT a FROM re_t), a < ALL (SELECT a FROM re_t)`,
	} {
		p, err := e.plan(sql)
		if err != nil {
			t.Errorf("%s: %v", sql, err)
			continue
		}
		if n := len(p.Steps); n < 2 {
			t.Errorf("%s: %d steps, want a Materialize before the write", sql, n)
		}
	}
}

// TestMergeUnsupported: what the rewriter does not do for a MERGE yet is 0A000.
func TestMergeUnsupported(t *testing.T) {
	e := newDMLEnv(t)
	e.ddl(`CREATE TABLE mg_t (a integer, b text)`)
	e.ddl(`CREATE TABLE mg_sc (a integer PRIMARY KEY, p integer REFERENCES mg_sc ON DELETE CASCADE)`)
	if _, err := e.plan(`MERGE INTO mg_t t USING (SELECT 1 AS x) s ON t.a = s.x WHEN MATCHED THEN DELETE`); err != nil {
		t.Errorf("MERGE of a table: %v", err)
	}
	for _, c := range []struct{ sql, msg string }{
		{`MERGE INTO mg_t t USING (SELECT 1 AS x) s ON t.a = s.x WHEN MATCHED THEN DELETE RETURNING (SELECT max(b) FROM mg_t)`, "a sub-select of the target in the RETURNING list of a MERGE"},
		{`MERGE INTO mg_t t USING (SELECT 1 AS x) s ON t.a = s.x WHEN MATCHED THEN DELETE RETURNING old`, "whole-row reference"},
		{`WITH w AS (SELECT 1 AS x) MERGE INTO mg_t t USING w ON t.a = w.x WHEN MATCHED THEN DELETE`, "WITH in MERGE"},
		{`MERGE INTO mg_sc t USING (SELECT 1 AS x) s ON t.a = s.x WHEN MATCHED THEN DELETE`, "MERGE on a table with a foreign key to itself that cascades"},
		{`MERGE INTO mg_t t USING (SELECT 1 AS x) s ON t.a = s.x WHEN MATCHED THEN UPDATE SET b = (SELECT max(b) FROM mg_t)`, "a sub-select of the target in a MERGE action"},
	} {
		_, err := e.plan(c.sql)
		var pe *pgerr.Error
		if !errors.As(err, &pe) || pe.Code != pgerr.FeatureNotSupported || pe.Message != c.msg+" is not supported in pqlite yet" {
			t.Errorf("%s: error %v, want 0A000 %s is not supported in pqlite yet", c.sql, err, c.msg)
		}
	}
}

// RETURNING of a MERGE is a text for each clause that writes (Return) that reads the target row as OLD from temp.pqlite_o,
// which an UPDATE's and DELETE's Save fills, and as NEW from the table, and has NULL for the row that the clause has not:
// OLD of an INSERT and NEW of a DELETE. A plain column is NEW, and OLD for a DELETE. The tables of the Return and the Save are
// the plan's, which dml.Merge makes (Old, Cols).
func TestMergeReturningText(t *testing.T) {
	e := newDMLEnv(t)
	e.ddl(`CREATE TABLE mr_t (a integer PRIMARY KEY, b text)`)
	p, err := e.plan(`MERGE INTO mr_t t USING (SELECT 1 AS x) s ON t.a = s.x WHEN MATCHED AND s.x = 1 THEN DELETE WHEN MATCHED THEN UPDATE SET b = 'u' WHEN NOT MATCHED THEN INSERT VALUES (s.x, 'i') ` +
		`WHEN NOT MATCHED BY SOURCE THEN DO NOTHING RETURNING merge_action(), old.b, new.b, t.b`)
	if err != nil {
		t.Fatal(err)
	}
	m := p.Merge
	if m.Cols != 4 || !m.Old || len(p.Result) != 4 || p.Tag != "MERGE" {
		t.Fatalf("Cols %d Old %v, %d result columns, tag %s", m.Cols, m.Old, len(p.Result), p.Tag)
	}
	for i, c := range []struct {
		action                  string
		save, old, new          bool
		nullOld, nullNew, unset bool
	}{
		{action: "'DELETE'", save: true, old: true, nullNew: true},
		{action: "'UPDATE'", save: true, old: true, new: true},
		{action: "'INSERT'", new: true, nullOld: true},
		{unset: true},
	} {
		a := m.Acts[i]
		if c.unset {
			if a.Return != "" || a.Save != "" {
				t.Errorf("DO NOTHING has Return %q, Save %q", a.Return, a.Save)
			}
			continue
		}
		if (a.Save != "") != c.save || !strings.HasPrefix(a.Return, "SELECT "+c.action+", ") {
			t.Errorf("action %d: Save %q, Return %q", i, a.Save, a.Return)
		}
		if got := strings.Contains(a.Return, "pqo.c2"); got != c.old {
			t.Errorf("action %d reads OLD: %v in %q", i, got, a.Return)
		}
		if got := strings.Contains(a.Return, "pqn.c2"); got != c.new {
			t.Errorf("action %d reads NEW: %v in %q", i, got, a.Return)
		}
		if got := strings.Contains(a.Return, "NULL"); got != (c.nullOld || c.nullNew) {
			t.Errorf("action %d has a NULL: %v in %q", i, got, a.Return)
		}
	}
}

// MERGE with clauses for NOT MATCHED BY TARGET only joins the target to the source as PostgreSQL does (a RIGHT join, the
// source side kept), but the worklist reads it with the source first and a LEFT join, which SQLite runs as a scan of
// the source with a lookup of the target by its index; SQLite's RIGHT and FULL JOIN scan the target for each source row.
// A FULL join is that join and the target rows that it did not take. A DO NOTHING clause is no clause for the kind of
// the join.
func TestMergeJoinText(t *testing.T) {
	e := newDMLEnv(t)
	e.ddl(`CREATE TABLE mj_t (a integer PRIMARY KEY, b text)`)
	for _, c := range []struct{ sql, has, not string }{
		{`MERGE INTO mj_t t USING (SELECT 1 AS x) s ON t.a = s.x WHEN MATCHED THEN UPDATE SET b = 'u' WHEN NOT MATCHED THEN INSERT VALUES (s.x, 'i')`, " LEFT JOIN ", " RIGHT JOIN "},
		{`MERGE INTO mj_t t USING (SELECT 1 AS x) s ON t.a = s.x WHEN MATCHED THEN UPDATE SET b = 'u' WHEN NOT MATCHED BY SOURCE THEN DELETE`, " LEFT JOIN ", " FULL JOIN "},
		{`MERGE INTO mj_t t USING (SELECT 1 AS x) s ON t.a = s.x WHEN MATCHED THEN UPDATE SET b = 'u' WHEN NOT MATCHED THEN DO NOTHING`, " JOIN ", " LEFT JOIN "},
		{`MERGE INTO mj_t t USING (SELECT 1 AS x) s ON t.a = s.x WHEN NOT MATCHED BY SOURCE THEN DELETE WHEN NOT MATCHED THEN INSERT VALUES (s.x, 'i')`, " LEFT JOIN ", " FULL JOIN "},
	} {
		p, err := e.plan(c.sql)
		if err != nil {
			t.Fatalf("%s: %v", c.sql, err)
		}
		fill := p.Merge.Fill
		if !strings.Contains(fill, c.has) || strings.Contains(fill, c.not) || strings.Contains(fill, " RIGHT JOIN ") {
			t.Errorf("%s: worklist %s, want %q and not %q", c.sql, fill, c.has, c.not)
		}
		if full := strings.Contains(c.sql, "NOT MATCHED BY SOURCE THEN DELETE WHEN NOT MATCHED"); full != (p.Merge.Unmatched != "") {
			t.Errorf("%s: the second part of the worklist is %q", c.sql, p.Merge.Unmatched)
		}
	}
}
