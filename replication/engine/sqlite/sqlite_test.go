package sqlite

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/LeanFoundry/pqlite/replication/engine"
	"github.com/LeanFoundry/pqlite/replication/engine/enginetest"
)

func TestEngineConformance(t *testing.T) {
	enginetest.Run(t, func(t *testing.T) engine.Engine { return File("test.db") })
}

func TestEngineIdentity(t *testing.T) {
	e := File("x.db")
	if e.Name() != "sqlite" {
		t.Fatalf("Name = %q", e.Name())
	}
	if c := e.Caps(); !c.Transactional || !c.ChangeCapture {
		t.Fatalf("Caps = %+v", c)
	}
	for _, bad := range []string{"", "a/b.db", "..", "."} {
		if _, err := File(bad).Open(context.Background(), engine.OpenOptions{Dir: t.TempDir(), Name: "n"}); err == nil {
			t.Fatalf("file name %q accepted", bad)
		}
	}
}

func openStore(t *testing.T, name string) *Store {
	t.Helper()
	st, err := File(name+".db").Open(context.Background(), engine.OpenOptions{Dir: t.TempDir(), Name: name})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st.(*Store)
}

// run executes statements in one Apply batch.
func run(t *testing.T, s *Store, stmts ...string) {
	t.Helper()
	ctx := context.Background()
	a, err := s.Begin(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range stmts {
		if _, err := a.ExecContext(ctx, q); err != nil {
			a.Rollback()
			t.Fatalf("%s: %v", q, err)
		}
	}
	if err := a.Commit(1); err != nil {
		t.Fatal(err)
	}
}

// draftChange runs statements in a draft and returns its change.
func draftChange(t *testing.T, s *Store, stmts ...string) engine.Change {
	t.Helper()
	ctx := context.Background()
	d, err := s.Draft(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range stmts {
		if _, err := d.ExecContext(ctx, q); err != nil {
			d.Rollback()
			t.Fatalf("%s: %v", q, err)
		}
	}
	c, err := d.Commit()
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func applyOn(t *testing.T, s *Store, c engine.Change) {
	t.Helper()
	ctx := context.Background()
	a, err := s.Begin(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.ApplyChange(ctx, a, c); err != nil {
		a.Rollback()
		t.Fatal(err)
	}
	if err := a.Commit(1); err != nil {
		t.Fatal(err)
	}
}

func dump(t *testing.T, s *Store, q string) string {
	t.Helper()
	rows, err := s.ReadDB().QueryContext(context.Background(), q)
	if err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	defer rows.Close()
	cols, _ := rows.Columns()
	var lines []string
	for rows.Next() {
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			t.Fatal(err)
		}
		parts := make([]string, len(cols))
		for i, v := range vals {
			if b, ok := v.([]byte); ok {
				v = string(b)
			}
			parts[i] = fmt.Sprint(v)
		}
		lines = append(lines, strings.Join(parts, "|"))
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return strings.Join(lines, "\n")
}

func TestDraftRoundTripIdentical(t *testing.T) {
	a, b := openStore(t, "a"), openStore(t, "b")
	const schema = `CREATE TABLE t(id INTEGER PRIMARY KEY, v TEXT, r INTEGER, ts TEXT DEFAULT CURRENT_TIMESTAMP, d INTEGER DEFAULT (random()))`
	run(t, a, schema)
	run(t, b, schema)
	c := draftChange(t, a, `INSERT INTO t(v, r) VALUES ('x', random()), ('y', random())`)
	if c.Kind != engine.Changeset || len(c.Data) == 0 {
		t.Fatalf("change = %+v", c)
	}
	if n := dump(t, a, `SELECT count(*) FROM t`); n != "0" {
		t.Fatalf("draft left %s rows on the leader", n)
	}
	applyOn(t, a, c)
	applyOn(t, b, c)
	got, want := dump(t, b, `SELECT id, v, r, ts, d FROM t ORDER BY id`), dump(t, a, `SELECT id, v, r, ts, d FROM t ORDER BY id`)
	if got != want || strings.Count(got, "\n") != 1 {
		t.Fatalf("stores differ:\nleader:\n%s\nfollower:\n%s", want, got)
	}
	if strings.Contains(got, "|<nil>|") || strings.Contains(got, "||") {
		t.Fatalf("empty defaults in %q", got)
	}
}

func TestRowidTableWithoutPrimaryKey(t *testing.T) {
	a, b := openStore(t, "a"), openStore(t, "b")
	const schema = `CREATE TABLE n(a, b)`
	run(t, a, schema, `INSERT INTO n VALUES (1,'one'),(2,'two'),(3,'three')`)
	run(t, b, schema, `INSERT INTO n VALUES (1,'one'),(2,'two'),(3,'three')`)
	c := draftChange(t, a, `UPDATE n SET b = 'TWO' WHERE a = 2`, `DELETE FROM n WHERE a = 3`, `INSERT INTO n VALUES (4,'four')`)
	if c.Kind != engine.Changeset {
		t.Fatalf("kind = %v", c.Kind)
	}
	applyOn(t, a, c)
	applyOn(t, b, c)
	q := `SELECT rowid, a, b FROM n ORDER BY rowid`
	if got, want := dump(t, b, q), "1|1|one\n2|2|TWO\n3|4|four"; got != want || dump(t, a, q) != want {
		t.Fatalf("got\n%s\nwant\n%s", got, want)
	}
}

func TestWithoutRowidTable(t *testing.T) {
	a, b := openStore(t, "a"), openStore(t, "b")
	const schema = `CREATE TABLE w(k TEXT PRIMARY KEY, v INTEGER) WITHOUT ROWID`
	run(t, a, schema, `INSERT INTO w VALUES ('a',1),('b',2)`)
	run(t, b, schema, `INSERT INTO w VALUES ('a',1),('b',2)`)
	c := draftChange(t, a, `UPDATE w SET v = v + 10`, `INSERT INTO w VALUES ('c',3)`, `DELETE FROM w WHERE k = 'a'`)
	if c.Kind != engine.Changeset {
		t.Fatalf("kind = %v", c.Kind)
	}
	applyOn(t, b, c)
	if got, want := dump(t, b, `SELECT k, v FROM w ORDER BY k`), "b|12\nc|3"; got != want {
		t.Fatalf("got\n%s\nwant\n%s", got, want)
	}
}

func TestAutoincrementTriggerAndSavepoint(t *testing.T) {
	a, b := openStore(t, "a"), openStore(t, "b")
	const schema = `CREATE TABLE ai(id INTEGER PRIMARY KEY AUTOINCREMENT, v TEXT);
CREATE TABLE audit(id INTEGER PRIMARY KEY AUTOINCREMENT, what TEXT);
CREATE TRIGGER ai_ins AFTER INSERT ON ai BEGIN INSERT INTO audit(what) VALUES ('ins ' || NEW.id); END;`
	run(t, a, schema)
	run(t, b, schema)
	c := draftChange(t, a, `INSERT INTO ai(v) VALUES ('p')`, `SAVEPOINT s1`, `INSERT INTO ai(v) VALUES ('rolled back')`, `ROLLBACK TO s1`, `RELEASE s1`, `INSERT INTO ai(v) VALUES ('q')`)
	if c.Kind != engine.Changeset {
		t.Fatalf("kind = %v", c.Kind)
	}
	applyOn(t, b, c)
	for _, q := range []string{`SELECT id, v FROM ai ORDER BY id`, `SELECT id, what FROM audit ORDER BY id`, `SELECT name, seq FROM sqlite_sequence ORDER BY name`} {
		t.Logf("%s => %q", q, dump(t, b, q))
	}
	if got := dump(t, b, `SELECT v FROM ai ORDER BY id`); got != "p\nq" {
		t.Fatalf("ai rows = %q", got)
	}
	if got := dump(t, b, `SELECT what FROM audit ORDER BY id`); got != "ins 1\nins 2" {
		t.Fatalf("trigger rows = %q", got)
	}
	// The next autoincrement value must match what the leader would hand out.
	if got, want := dump(t, b, `SELECT name, seq FROM sqlite_sequence ORDER BY name`), "ai|2\naudit|2"; got != want {
		t.Fatalf("sqlite_sequence = %q, want %q", got, want)
	}
}

func TestDDLGoesToStatementsMode(t *testing.T) {
	a, b := openStore(t, "a"), openStore(t, "b")
	ctx := context.Background()
	d, err := a.Draft(ctx)
	if err != nil {
		t.Fatal(err)
	}
	when := time.Date(2026, 10, 17, 1, 2, 3, 0, time.UTC)
	for _, st := range []struct {
		q    string
		args []any
	}{
		{`CREATE TABLE x(i INTEGER, s TEXT, b BLOB, f REAL, n, ok INTEGER, at TEXT)`, nil},
		{`INSERT INTO x VALUES (?, ?, ?, ?, ?, ?, ?)`, []any{int(7), "s", []byte{1, 2}, 1.5, nil, true, when}},
		{`CREATE INDEX x_i ON x(i)`, nil},
	} {
		if _, err := d.ExecContext(ctx, st.q, st.args...); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := d.QueryContext(ctx, `SELECT count(*) FROM x`)
	if err != nil {
		t.Fatal(err)
	}
	rows.Close()
	c, err := d.Commit()
	if err != nil {
		t.Fatal(err)
	}
	if c.Kind != engine.Statements || len(c.Stmts) != 3 {
		t.Fatalf("change = %+v", c)
	}
	want := []any{int64(7), "s", []byte{1, 2}, 1.5, nil, int64(1), when.String()}
	got := c.Stmts[1].Args
	if len(got) != len(want) {
		t.Fatalf("args = %#v", got)
	}
	for i := range want {
		if fmt.Sprintf("%T:%v", got[i], got[i]) != fmt.Sprintf("%T:%v", want[i], want[i]) {
			t.Fatalf("arg %d = %#v, want %#v", i, got[i], want[i])
		}
	}
	if n := dump(t, a, `SELECT count(*) FROM sqlite_master WHERE name LIKE 'x%'`); n != "0" {
		t.Fatalf("draft left schema behind: %s", n)
	}
	applyOn(t, a, c)
	applyOn(t, b, c)
	q := `SELECT i, s, hex(b), f, n, ok, at FROM x`
	if g, w := dump(t, b, q), "7|s|0102|1.5|<nil>|1|"+when.String(); g != w || dump(t, a, q) != w {
		t.Fatalf("got %q want %q", g, w)
	}
	if n := dump(t, b, `SELECT count(*) FROM sqlite_master WHERE name = 'x_i'`); n != "1" {
		t.Fatalf("index missing on follower")
	}
}

func TestDDLKindsAndReturning(t *testing.T) {
	a := openStore(t, "a")
	run(t, a, `CREATE TABLE r(id INTEGER PRIMARY KEY, v)`, `CREATE INDEX r_v ON r(v)`)
	for _, q := range []string{
		`ALTER TABLE r ADD COLUMN w`,
		`DROP TABLE r`,
		`CREATE VIEW vw AS SELECT 1`,
		`CREATE TRIGGER tr AFTER INSERT ON r BEGIN SELECT 1; END`,
		`REINDEX`,
		`PRAGMA user_version = 3`,
	} {
		if c := draftChange(t, a, q); c.Kind != engine.Statements || len(c.Stmts) != 1 {
			t.Fatalf("%s: change = %+v", q, c)
		}
	}
	ctx := context.Background()
	d, err := a.Draft(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.ExecContext(ctx, `CREATE TABLE z(id INTEGER PRIMARY KEY)`); err != nil {
		t.Fatal(err)
	}
	rows, err := d.QueryContext(ctx, `INSERT INTO z(id) VALUES (5) RETURNING id`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
	}
	rows.Close()
	c, err := d.Commit()
	if err != nil || c.Kind != engine.Statements || len(c.Stmts) != 2 {
		t.Fatalf("change = %+v, err %v", c, err)
	}
}

func TestDraftEdgeCases(t *testing.T) {
	a := openStore(t, "a")
	ctx := context.Background()
	run(t, a, `CREATE TABLE e(id INTEGER PRIMARY KEY, v UNIQUE)`)
	if c := draftChange(t, a, `SELECT 1`); c.Kind != engine.NoChange {
		t.Fatalf("read-only draft = %+v", c)
	}
	// A failing statement leaves no trace and the draft continues.
	d, err := a.Draft(ctx)
	if err != nil {
		t.Fatal(err)
	}
	d.ExecContext(ctx, `INSERT INTO e(v) VALUES ('a')`)
	if _, err := d.ExecContext(ctx, `INSERT INTO e(v) VALUES ('a')`); err == nil {
		t.Fatal("duplicate accepted")
	}
	if _, err := d.ExecContext(ctx, `COMMIT`); err == nil {
		t.Fatal("COMMIT inside a draft accepted")
	}
	if _, err := d.ExecContext(ctx, `ATTACH DATABASE ':memory:' AS m`); err == nil {
		t.Fatal("ATTACH inside a draft accepted")
	}
	if _, err := d.ExecContext(ctx, `PRAGMA journal_mode = DELETE`); err == nil {
		t.Fatal("journal_mode change accepted")
	}
	if _, err := d.ExecContext(ctx, `INSERT INTO e(v) VALUES (?)`, struct{}{}); err == nil {
		t.Fatal("unsupported argument accepted")
	}
	c, err := d.Commit()
	if err != nil || c.Kind != engine.Changeset {
		t.Fatalf("change = %+v, err %v", c, err)
	}
	if _, err := d.ExecContext(ctx, `SELECT 1`); err == nil {
		t.Fatal("finished draft accepted a statement")
	}
	// A rolled back draft releases the writer.
	d, err = a.Draft(ctx)
	if err != nil {
		t.Fatal(err)
	}
	d.ExecContext(ctx, `INSERT INTO e(v) VALUES ('z')`)
	if err := d.Rollback(); err != nil {
		t.Fatal(err)
	}
	if n := dump(t, a, `SELECT count(*) FROM e`); n != "0" {
		t.Fatalf("rows = %s", n)
	}
	run(t, a, `INSERT INTO e(v) VALUES ('ok')`)
	// A second draft waits for the first and gives up with its context.
	d1, err := a.Draft(ctx)
	if err != nil {
		t.Fatal(err)
	}
	short, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	if _, err := a.Draft(short); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("second draft: %v", err)
	}
	d1.Rollback()
}

func TestAuthorizerRejectsNondeterminism(t *testing.T) {
	a := openStore(t, "a")
	ctx := context.Background()
	run(t, a, `CREATE TABLE g(v)`)
	exprs := []string{
		"random()", "randomblob(4)", "date('now')", "time('now')", "datetime('now')", "julianday('now')",
		"unixepoch()", "strftime('%s','now')", "CURRENT_TIMESTAMP", "CURRENT_DATE", "CURRENT_TIME",
		"changes()", "last_insert_rowid()", "total_changes()", "(SELECT random())",
	}
	for _, e := range exprs {
		t.Run(e, func(t *testing.T) {
			// In a transaction that changes the schema the function is refused.
			d, err := a.Draft(ctx)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { d.Rollback() })
			if _, err := d.ExecContext(ctx, `CREATE TABLE tmp_g(v)`); err != nil {
				t.Fatal(err)
			}
			if _, err := d.ExecContext(ctx, `INSERT INTO g(v) VALUES (`+e+`)`); err != nil {
				t.Fatalf("draft statement: %v", err)
			}
			if _, err := d.Commit(); !errors.Is(err, ErrNondeterministic) {
				t.Fatalf("Commit: %v, want ErrNondeterministic", err)
			}
			// A statement list that carries it is refused when applied, and
			// the batch stays usable.
			ap, err := a.Begin(ctx, 1)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { ap.Rollback() })
			err = a.ApplyChange(ctx, ap, engine.Change{Kind: engine.Statements, Stmts: []engine.Statement{
				{SQL: `INSERT INTO g(v) VALUES (` + e + `)`},
			}})
			if err == nil || errors.Is(err, engine.ErrChangeConflict) {
				t.Fatalf("ApplyChange: %v, want a plain authorization error", err)
			}
			if _, err := ap.ExecContext(ctx, `INSERT INTO g(v) VALUES (random())`); err != nil {
				t.Fatalf("authorizer left on the batch connection: %v", err)
			}
			ap.Rollback()
		})
	}
	// Without a schema change the same functions are fine: the changeset
	// carries the values.
	if c := draftChange(t, a, `INSERT INTO g(v) VALUES (random()), (datetime('now')), (last_insert_rowid())`); c.Kind != engine.Changeset {
		t.Fatalf("kind = %v", c.Kind)
	}
	// A function in a read-only statement of a schema transaction does not
	// reach the list.
	c := draftChange(t, a, `CREATE TABLE ro(v)`, `SELECT random()`, `SELECT last_insert_rowid()`)
	if c.Kind != engine.Statements || len(c.Stmts) != 1 {
		t.Fatalf("change = %+v", c)
	}
}

func TestNondeterministicColumnDefaultInStatementMode(t *testing.T) {
	// SQLite does not show a column default to the authorizer, so Commit
	// looks at the defaults of the tables a schema transaction inserted into.
	a := openStore(t, "a")
	ctx := context.Background()
	for _, tc := range []struct {
		dflt string
		bad  bool
	}{
		{"CURRENT_TIMESTAMP", true},
		{"(datetime('now'))", true},
		{"(random())", true},
		{"(strftime('%s', 'now'))", true},
		{"(lower('X'))", false},
		{"'validate(x)'", false},
		{"7", false},
	} {
		d, err := a.Draft(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := d.ExecContext(ctx, `CREATE TABLE dflt(id INTEGER PRIMARY KEY, c TEXT DEFAULT `+tc.dflt+`)`); err != nil {
			d.Rollback()
			t.Fatal(err)
		}
		if _, err := d.ExecContext(ctx, `INSERT INTO dflt DEFAULT VALUES`); err != nil {
			d.Rollback()
			t.Fatal(err)
		}
		_, err = d.Commit()
		if tc.bad != errors.Is(err, ErrNondeterministic) || (!tc.bad && err != nil) {
			t.Fatalf("default %s: Commit = %v, want rejection %v", tc.dflt, err, tc.bad)
		}
	}
	// A table that is not inserted into does not matter.
	run(t, a, `CREATE TABLE stamped(id INTEGER PRIMARY KEY, ts TEXT DEFAULT CURRENT_TIMESTAMP)`)
	if c := draftChange(t, a, `CREATE TABLE other(v)`, `INSERT INTO other VALUES (1)`); c.Kind != engine.Statements {
		t.Fatalf("kind = %v", c.Kind)
	}
	// Inserting into it in a schema transaction does.
	d, err := a.Draft(ctx)
	if err != nil {
		t.Fatal(err)
	}
	d.ExecContext(ctx, `CREATE TABLE other(v)`)
	d.ExecContext(ctx, `INSERT INTO stamped(id) VALUES (1)`)
	if _, err := d.Commit(); !errors.Is(err, ErrNondeterministic) {
		t.Fatalf("Commit = %v, want ErrNondeterministic", err)
	}
}

func TestNondeterministicDefaultWithoutInsert(t *testing.T) {
	// A foreign key ON DELETE SET DEFAULT and REPLACE on a NOT NULL column
	// run a column default without an insert into its table.
	a := openStore(t, "a")
	ctx := context.Background()
	run(t, a,
		`CREATE TABLE p(id INTEGER PRIMARY KEY)`,
		`CREATE TABLE c(id INTEGER PRIMARY KEY, pid INTEGER DEFAULT (CASE WHEN random() IS NULL THEN 1 ELSE 0 END) REFERENCES p ON DELETE SET DEFAULT)`,
		`CREATE TABLE n(id INTEGER PRIMARY KEY, ts TEXT NOT NULL ON CONFLICT REPLACE DEFAULT CURRENT_TIMESTAMP)`,
		`CREATE TABLE m(id INTEGER PRIMARY KEY, u TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP)`,
		`INSERT INTO p VALUES (0), (1)`, `INSERT INTO c VALUES (1, 1)`,
		`INSERT INTO n VALUES (1, 'x')`, `INSERT INTO m VALUES (1, 'y')`)
	for _, tc := range []struct {
		q   string
		bad bool
	}{
		{`DELETE FROM p WHERE id = 1`, true},
		{`UPDATE n SET ts = NULL`, true},
		{`UPDATE OR REPLACE m SET u = NULL`, true},
		{`UPDATE m SET u = 'z'`, false},
		{`DELETE FROM c`, false},
	} {
		d, err := a.Draft(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, q := range []string{`CREATE TABLE tmp(v)`, tc.q} {
			if _, err := d.ExecContext(ctx, q); err != nil {
				d.Rollback()
				t.Fatalf("%s: %v", q, err)
			}
		}
		_, err = d.Commit()
		if tc.bad != errors.Is(err, ErrNondeterministic) || (!tc.bad && err != nil) {
			t.Fatalf("%s: Commit = %v, want rejection %v", tc.q, err, tc.bad)
		}
	}
}

func TestDefaultFunctionIsNotACall(t *testing.T) {
	// SQLite shows the authorizer the functions of a column default as it
	// compiles an UPDATE of the table. The update runs none of them, so the
	// leader accepts the statement list and a follower replays it.
	const schema = `CREATE TABLE r(id INTEGER PRIMARY KEY, v TEXT, w DEFAULT (random()))`
	a, b := openStore(t, "a"), openStore(t, "b")
	for _, s := range []*Store{a, b} {
		run(t, s, schema, `INSERT INTO r VALUES (1, 'x', 7)`)
	}
	c := draftChange(t, a, `CREATE TABLE tmp(v)`, `UPDATE r SET v = 'z'`)
	if c.Kind != engine.Statements {
		t.Fatalf("Kind = %v, want Statements", c.Kind)
	}
	applyOn(t, b, c)
	if got := dump(t, b, `SELECT * FROM r`); got != "1|z|7" {
		t.Fatalf("follower rows %q", got)
	}
}

func TestConflictAndAtomicApply(t *testing.T) {
	a, b := openStore(t, "a"), openStore(t, "b")
	ctx := context.Background()
	const schema = `CREATE TABLE t(id INTEGER PRIMARY KEY, v TEXT)`
	seed := `INSERT INTO t VALUES (1,'a'),(2,'b')`
	run(t, a, schema, seed)
	run(t, b, schema, seed)
	bad := draftChange(t, a, `UPDATE t SET v = 'A' WHERE id = 1`, `UPDATE t SET v = 'B' WHERE id = 2`)
	good := draftChange(t, a, `INSERT INTO t VALUES (3,'c')`)
	// The follower's row 2 diverged from what the leader saw.
	run(t, b, `UPDATE t SET v = 'zz' WHERE id = 2`)

	ap, err := b.Begin(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := b.ApplyChange(ctx, ap, bad); !errors.Is(err, engine.ErrChangeConflict) {
		t.Fatalf("diverged row: %v, want ErrChangeConflict", err)
	}
	// The failed change left nothing in the batch, and the batch goes on.
	var v string
	rows, err := ap.QueryContext(ctx, `SELECT v FROM t WHERE id = 1`)
	if err != nil {
		t.Fatal(err)
	}
	rows.Next()
	rows.Scan(&v)
	rows.Close()
	if v != "a" {
		t.Fatalf("row 1 = %q: the failed change left partial rows", v)
	}
	if err := b.ApplyChange(ctx, ap, good); err != nil {
		t.Fatal(err)
	}
	if err := ap.Commit(1); err != nil {
		t.Fatal(err)
	}
	if got := dump(t, b, `SELECT id, v FROM t ORDER BY id`); got != "1|a\n2|zz\n3|c" {
		t.Fatalf("rows = %q", got)
	}

	// The same holds for a statement list.
	ap, err = b.Begin(ctx, 2)
	if err != nil {
		t.Fatal(err)
	}
	err = b.ApplyChange(ctx, ap, engine.Change{Kind: engine.Statements, Stmts: []engine.Statement{
		{SQL: `INSERT INTO t VALUES (?, ?)`, Args: []any{int64(10), "ten"}},
		{SQL: `INSERT INTO t VALUES (?, ?)`, Args: []any{int64(1), "dup"}},
	}})
	if !errors.Is(err, engine.ErrChangeConflict) {
		t.Fatalf("statement list: %v, want ErrChangeConflict", err)
	}
	if err := b.ApplyChange(ctx, ap, engine.Change{Kind: engine.NoChange}); err != nil {
		t.Fatal(err)
	}
	if err := ap.Commit(2); err != nil {
		t.Fatal(err)
	}
	if got := dump(t, b, `SELECT count(*) FROM t`); got != "3" {
		t.Fatalf("rows after failed list = %s", got)
	}
}

func TestApplyChangeRejectsForeignBatch(t *testing.T) {
	a, b := openStore(t, "a"), openStore(t, "b")
	ctx := context.Background()
	ap, err := a.Begin(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer ap.Rollback()
	if err := b.ApplyChange(ctx, ap, engine.Change{Kind: engine.NoChange}); err == nil {
		t.Fatal("batch of another store accepted")
	}
}

func TestChangesetForMissingOrDifferentTable(t *testing.T) {
	a, b := openStore(t, "a"), openStore(t, "b")
	ctx := context.Background()
	run(t, a, `CREATE TABLE only_a(id INTEGER PRIMARY KEY)`, `CREATE TABLE wide(id INTEGER PRIMARY KEY, x)`)
	run(t, b, `CREATE TABLE wide(id INTEGER PRIMARY KEY)`)
	for _, q := range []string{`INSERT INTO only_a VALUES (1)`, `INSERT INTO wide VALUES (1, 2)`} {
		c := draftChange(t, a, q)
		ap, err := b.Begin(ctx, 1)
		if err != nil {
			t.Fatal(err)
		}
		err = b.ApplyChange(ctx, ap, c)
		ap.Rollback()
		if !errors.Is(err, engine.ErrChangeConflict) {
			t.Fatalf("%s: ApplyChange = %v, want ErrChangeConflict", q, err)
		}
	}
}

func TestInstallWithReaderPool(t *testing.T) {
	ctx := context.Background()
	a, b := openStore(t, "a"), openStore(t, "b")
	run(t, a, `CREATE TABLE t(v)`, `INSERT INTO t VALUES ('old1'),('old2')`)
	run(t, b, `CREATE TABLE t(v)`, `INSERT INTO t VALUES ('new1'),('new2'),('new3')`)
	rdb := a.ReadDB()

	// Readers that exist before the install: an iterating cursor and a pinned
	// connection.
	rows, err := rdb.QueryContext(ctx, `SELECT v FROM t ORDER BY v`)
	if err != nil {
		t.Fatal(err)
	}
	if !rows.Next() {
		t.Fatal("no rows")
	}
	pinned, err := rdb.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var n int
	if err := pinned.QueryRowContext(ctx, `SELECT count(*) FROM t`).Scan(&n); err != nil || n != 2 {
		t.Fatalf("pinned before: %d %v", n, err)
	}

	dir := t.TempDir()
	files, err := b.Copy(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Install(ctx, dir, files); err != nil {
		t.Fatal(err)
	}
	if rdb != a.ReadDB() {
		t.Fatal("ReadDB changed identity")
	}
	// The open cursor finishes on the data it started with.
	var first string
	if err := rows.Scan(&first); err != nil || first != "old1" {
		t.Fatalf("cursor: %q %v", first, err)
	}
	if !rows.Next() {
		t.Fatalf("cursor ended early: %v", rows.Err())
	}
	rows.Close()
	// The pool serves the new data, including through the connection that
	// was pinned once it goes back.
	if got := dump(t, a, `SELECT v FROM t ORDER BY v`); got != "new1\nnew2\nnew3" {
		t.Fatalf("pool after install = %q", got)
	}
	pinned.Close()
	for i := range 20 {
		var c int
		if err := rdb.QueryRowContext(ctx, `SELECT count(*) FROM t`).Scan(&c); err != nil || c != 3 {
			t.Fatalf("read %d after install: %d %v", i, c, err)
		}
	}
	// The writer works on the new file.
	run(t, a, `INSERT INTO t VALUES ('after')`)
	if got := dump(t, a, `SELECT count(*) FROM t`); got != "4" {
		t.Fatalf("count after write = %s", got)
	}
	for _, suffix := range []string{"-wal", "-shm"} {
		if _, err := os.Stat(a.Path() + suffix); err != nil {
			t.Fatalf("expected %s after reopen: %v", suffix, err)
		}
	}
}

// ReadConn keeps a returned connection for the next caller, drops the idle
// and the outstanding ones at Install so readers see the new file, and fails
// after Close.
// TestReaderCacheSize checks that read connections use readerCacheKiB.
func TestReaderCacheSize(t *testing.T) {
	ctx := context.Background()
	a := openStore(t, "a")
	c, err := a.ReadConn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	rows, err := c.(driver.QueryerContext).QueryContext(ctx, `PRAGMA cache_size`, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	v := make([]driver.Value, 1)
	if err := rows.Next(v); err != nil {
		t.Fatal(err)
	}
	if v[0] != int64(readerCacheKiB) {
		t.Fatalf("cache_size = %v, want %d", v[0], readerCacheKiB)
	}
}

// TestReadConnCap checks that ReadConn hands out at most readerMaxOpen
// connections, makes the next one wait until one comes back or its context
// ends, and keeps every returned one idle.
func TestReadConnCap(t *testing.T) {
	ctx := context.Background()
	a := openStore(t, "a")
	held := make([]driver.Conn, readerMaxOpen)
	for i := range held {
		c, err := a.ReadConn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		held[i] = c
	}
	short, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	if c, err := a.ReadConn(short); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("ReadConn past the cap = %v, %v; want context.DeadlineExceeded", c, err)
	}
	got := make(chan driver.Conn)
	go func() {
		c, err := a.ReadConn(ctx)
		if err != nil {
			t.Error(err)
		}
		got <- c
	}()
	select {
	case <-got:
		t.Fatal("ReadConn past the cap did not wait")
	case <-time.After(50 * time.Millisecond):
	}
	held[0].Close()
	held[0] = <-got
	for _, c := range held {
		c.Close()
	}
	a.readers.mu.Lock()
	idle := len(a.readers.idle)
	a.readers.mu.Unlock()
	if idle != readerMaxOpen {
		t.Fatalf("idle connections after a full burst = %d, want %d", idle, readerMaxOpen)
	}
}

func TestReadConnReuseInstallClose(t *testing.T) {
	ctx := context.Background()
	a, b := openStore(t, "a"), openStore(t, "b")
	run(t, a, `CREATE TABLE t(v)`, `INSERT INTO t VALUES ('old1'),('old2')`)
	run(t, b, `CREATE TABLE t(v)`, `INSERT INTO t VALUES ('new1'),('new2'),('new3')`)
	count := func(c driver.Conn) int64 {
		t.Helper()
		rows, err := c.(driver.QueryerContext).QueryContext(ctx, `SELECT count(*) FROM t`, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		v := make([]driver.Value, 1)
		if err := rows.Next(v); err != nil {
			t.Fatal(err)
		}
		return v[0].(int64)
	}
	c1, err := a.ReadConn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if n := count(c1); n != 2 {
		t.Fatalf("count = %d", n)
	}
	c1.Close()
	c2, err := a.ReadConn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if c2 != c1 {
		t.Fatal("a returned connection was not reused")
	}
	held, err := a.ReadConn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	c2.Close()

	dir := t.TempDir()
	files, err := b.Copy(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Install(ctx, dir, files); err != nil {
		t.Fatal(err)
	}
	held.Close()
	c3, err := a.ReadConn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if c3 == c2 || c3 == held {
		t.Fatal("a connection from before the install was reused")
	}
	if n := count(c3); n != 3 {
		t.Fatalf("count after install = %d", n)
	}
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
	if err := c3.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := a.ReadConn(ctx); !errors.Is(err, errClosed) {
		t.Fatalf("ReadConn after Close: %v", err)
	}
}

func TestInstallRejectsBadFiles(t *testing.T) {
	ctx := context.Background()
	a, b := openStore(t, "a"), openStore(t, "b")
	run(t, b, `CREATE TABLE t(v)`)
	dir := t.TempDir()
	files, err := b.Copy(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	bad := []engine.File{{Name: files[0].Name, Size: files[0].Size, SHA256: strings.Repeat("0", 64)}}
	if err := a.Install(ctx, dir, bad); err == nil {
		t.Fatal("hash mismatch accepted")
	}
	if err := a.Install(ctx, dir, nil); err == nil {
		t.Fatal("empty file list accepted")
	}
	if err := a.Install(ctx, dir, []engine.File{{Name: "../x", Size: 1}}); err == nil {
		t.Fatal("path outside the directory accepted")
	}
	run(t, a, `CREATE TABLE ok(v)`)
}

func fileHash(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

func TestQuiesceBlocksWritersUntilResume(t *testing.T) {
	ctx := context.Background()
	a := openStore(t, "a")
	run(t, a, `CREATE TABLE t(v)`, `INSERT INTO t VALUES (1)`)
	paths, err := a.Quiesce(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) != 1 || paths[0] != a.Path() {
		t.Fatalf("paths = %v", paths)
	}
	// All committed data is in the main file: a fresh plain connection to a
	// copy of that file alone sees the row.
	lone := filepath.Join(t.TempDir(), "lone.db")
	data, _ := os.ReadFile(paths[0])
	if err := os.WriteFile(lone, data, 0o644); err != nil {
		t.Fatal(err)
	}
	ldb, err := sql.Open("sqlite", "file:"+lone)
	if err != nil {
		t.Fatal(err)
	}
	var n int
	if err := ldb.QueryRow(`SELECT count(*) FROM t`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("main file alone: %d %v", n, err)
	}
	ldb.Close()
	if fi, err := os.Stat(a.Path() + "-wal"); err == nil && fi.Size() != 0 {
		t.Fatalf("wal has %d bytes after quiesce", fi.Size())
	}

	before := fileHash(t, paths[0])
	short, cancel := context.WithTimeout(ctx, 150*time.Millisecond)
	if _, err := a.Begin(short, 2); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Begin while quiesced: %v", err)
	}
	if _, err := a.Draft(short); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Draft while quiesced: %v", err)
	}
	cancel()
	if _, err := a.Quiesce(short); err == nil {
		t.Fatal("second Quiesce accepted")
	}
	// Reads go on.
	if got := dump(t, a, `SELECT v FROM t`); got != "1" {
		t.Fatalf("read while quiesced = %q", got)
	}
	if fileHash(t, paths[0]) != before {
		t.Fatal("main file changed while quiesced")
	}

	// A blocked writer starts when Resume runs.
	started := make(chan error, 1)
	go func() {
		ap, err := a.Begin(ctx, 3)
		if err == nil {
			_, err = ap.ExecContext(ctx, `INSERT INTO t VALUES (2)`)
			if err == nil {
				err = ap.Commit(3)
			} else {
				ap.Rollback()
			}
		}
		started <- err
	}()
	select {
	case err := <-started:
		t.Fatalf("writer ran while quiesced: %v", err)
	case <-time.After(150 * time.Millisecond):
	}
	if err := a.Resume(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-started:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("writer still blocked after Resume")
	}
	if err := a.Resume(ctx); err == nil {
		t.Fatal("Resume without Quiesce accepted")
	}
	if got := dump(t, a, `SELECT count(*) FROM t`); got != "2" {
		t.Fatalf("count = %s", got)
	}
}

func TestCopyConsistentUnderWrites(t *testing.T) {
	ctx := context.Background()
	a := openStore(t, "a")
	run(t, a, `CREATE TABLE kv(k INTEGER PRIMARY KEY)`, `CREATE TABLE meta(n INTEGER)`, `INSERT INTO meta VALUES (0)`)
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 1; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			ap, err := a.Begin(ctx, uint64(i))
			if err != nil {
				return
			}
			ap.ExecContext(ctx, `INSERT INTO kv VALUES (?)`, i)
			ap.ExecContext(ctx, `UPDATE meta SET n = ?`, i)
			if ap.Commit(3) != nil {
				return
			}
		}
	}()
	defer func() { close(stop); wg.Wait() }()
	for round := range 8 {
		dir := t.TempDir()
		files, err := a.Copy(ctx, dir)
		if err != nil {
			t.Fatal(err)
		}
		if len(files) != 1 {
			t.Fatalf("files = %+v", files)
		}
		if _, sum, _ := hashFile(filepath.Join(dir, files[0].Name)); sum != files[0].SHA256 {
			t.Fatalf("hash %s != %s", sum, files[0].SHA256)
		}
		db, err := sql.Open("sqlite", "file:"+filepath.Join(dir, files[0].Name)+"?mode=ro")
		if err != nil {
			t.Fatal(err)
		}
		var cnt, mx, n int
		var check string
		if err := db.QueryRow(`SELECT count(*), coalesce(max(k),0), (SELECT n FROM meta) FROM kv`).Scan(&cnt, &mx, &n); err != nil {
			t.Fatal(err)
		}
		if err := db.QueryRow(`PRAGMA integrity_check`).Scan(&check); err != nil {
			t.Fatal(err)
		}
		db.Close()
		if cnt != n || mx != n || check != "ok" {
			t.Fatalf("round %d: count %d max %d meta %d integrity %q", round, cnt, mx, n, check)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestLinkReadDBsCrossDatabaseJoin(t *testing.T) {
	ctx := context.Background()
	a, b := openStore(t, "a"), openStore(t, "b")
	run(t, a, `CREATE TABLE users(id INTEGER PRIMARY KEY, name TEXT)`, `INSERT INTO users VALUES (1,'ann'),(2,'bob')`)
	run(t, b, `CREATE TABLE orders(id INTEGER PRIMARY KEY, user_id INTEGER, item TEXT)`, `INSERT INTO orders VALUES (1,1,'pen')`)
	if err := a.LinkReadDBs(ctx, map[string]string{"a": a.Path(), "b": b.Path()}); err != nil {
		t.Fatal(err)
	}
	const q = `SELECT u.name, o.item FROM users u JOIN b.orders o ON o.user_id = u.id ORDER BY o.id`
	if got := dump(t, a, q); got != "ann|pen" {
		t.Fatalf("join = %q", got)
	}
	// Commits to the sibling show up without relinking.
	run(t, b, `INSERT INTO orders VALUES (2,2,'ink')`)
	if got := dump(t, a, q); got != "ann|pen\nbob|ink" {
		t.Fatalf("join after commit = %q", got)
	}
	// The attached database is read-only.
	if _, err := a.ReadDB().ExecContext(ctx, `INSERT INTO b.orders VALUES (9,1,'x')`); err == nil {
		t.Fatal("write through attached database accepted")
	}
	if _, err := a.ReadDB().ExecContext(ctx, `INSERT INTO users VALUES (9,'x')`); err == nil {
		t.Fatal("write through read pool accepted")
	}
	// After the sibling installs a new file, relinking shows its data.
	c := openStore(t, "c")
	run(t, c, `CREATE TABLE orders(id INTEGER PRIMARY KEY, user_id INTEGER, item TEXT)`, `INSERT INTO orders VALUES (7,2,'cup')`)
	dir := t.TempDir()
	files, err := c.Copy(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Install(ctx, dir, files); err != nil {
		t.Fatal(err)
	}
	if err := a.LinkReadDBs(ctx, map[string]string{"b": b.Path()}); err != nil {
		t.Fatal(err)
	}
	if got := dump(t, a, q); got != "bob|cup" {
		t.Fatalf("join after install = %q", got)
	}
	if err := a.LinkReadDBs(ctx, map[string]string{"main": b.Path()}); err == nil {
		t.Fatal("attaching as main accepted")
	}
	if err := a.LinkReadDBs(ctx, map[string]string{"gone": filepath.Join(t.TempDir(), "missing.db")}); err == nil {
		t.Fatal("missing sibling accepted")
	}
}

func TestReadPoolCannotWrite(t *testing.T) {
	a := openStore(t, "a")
	run(t, a, `CREATE TABLE t(v)`)
	ctx := context.Background()
	if _, err := a.ReadDB().ExecContext(ctx, `INSERT INTO t VALUES (1)`); err == nil {
		t.Fatal("insert through the read pool accepted")
	}
	if _, err := a.ReadDB().ExecContext(ctx, `PRAGMA query_only = 0`); err != nil {
		t.Logf("query_only reset: %v", err)
	}
	if _, err := a.ReadDB().ExecContext(ctx, `CREATE TABLE u(v)`); err == nil {
		t.Fatal("DDL through the read pool accepted")
	}
}

func TestReopenKeepsData(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	open := func() engine.Store {
		st, err := File("p.db").Open(ctx, engine.OpenOptions{Dir: dir, Name: "p"})
		if err != nil {
			t.Fatal(err)
		}
		return st
	}
	st := open()
	ap, _ := st.Begin(ctx, 1)
	ap.ExecContext(ctx, `CREATE TABLE t(v)`)
	ap.ExecContext(ctx, `INSERT INTO t VALUES (42)`)
	if err := ap.Commit(1); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	if _, err := st.Begin(ctx, 2); err == nil {
		t.Fatal("Begin on a closed store accepted")
	}
	st = open()
	defer st.Close()
	var v int
	if err := st.ReadDB().QueryRowContext(ctx, `SELECT v FROM t`).Scan(&v); err != nil || v != 42 {
		t.Fatalf("v = %d, %v", v, err)
	}
}

func TestBatchRollbackAndReuseOfWriter(t *testing.T) {
	a := openStore(t, "a")
	ctx := context.Background()
	run(t, a, `CREATE TABLE t(v)`)
	ap, err := a.Begin(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	ap.ExecContext(ctx, `INSERT INTO t VALUES (1)`)
	// A reader does not see uncommitted rows.
	if got := dump(t, a, `SELECT count(*) FROM t`); got != "0" {
		t.Fatalf("uncommitted rows visible: %s", got)
	}
	if err := ap.Rollback(); err != nil {
		t.Fatal(err)
	}
	if err := ap.Rollback(); err != nil {
		t.Fatalf("second Rollback: %v", err)
	}
	if err := ap.Commit(1); err == nil {
		t.Fatal("Commit after Rollback accepted")
	}
	run(t, a, `INSERT INTO t VALUES (2)`)
	if got := dump(t, a, `SELECT v FROM t`); got != "2" {
		t.Fatalf("rows = %q", got)
	}
}

// TestGate1Latency measures a draft plus apply round trip against a plain
// insert on the stock driver with the same WAL settings. It runs only when
// SQLRAFT_GATE1 is set, because it does 2000 fsync-bound writes.
// SQLRAFT_GATE1_DIR picks the directory (default: the test's temporary
// directory, which can be a tmpfs where fsync costs nothing).
func TestGate1Latency(t *testing.T) {
	if os.Getenv("SQLRAFT_GATE1") == "" {
		t.Skip("set SQLRAFT_GATE1=1 to run the Gate 1 measurement")
	}
	const iterations = 1000
	ctx := context.Background()
	payload := bytes.Repeat([]byte("x"), 100)
	base := t.TempDir()
	if d := os.Getenv("SQLRAFT_GATE1_DIR"); d != "" {
		var err error
		if base, err = os.MkdirTemp(d, "gate1-"); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.RemoveAll(base) })
	}

	plain, err := sql.Open("sqlite", "file:"+filepath.Join(base, "plain.db")+"?_pragma=busy_timeout(10000)&_pragma=journal_mode(WAL)&_pragma=synchronous(FULL)")
	if err != nil {
		t.Fatal(err)
	}
	defer plain.Close()
	plain.SetMaxOpenConns(1)
	if _, err := plain.ExecContext(ctx, `CREATE TABLE t(id INTEGER PRIMARY KEY, v BLOB)`); err != nil {
		t.Fatal(err)
	}
	plainTimes := make([]time.Duration, iterations)
	for i := range plainTimes {
		start := time.Now()
		if _, err := plain.ExecContext(ctx, `INSERT INTO t(v) VALUES (?)`, payload); err != nil {
			t.Fatal(err)
		}
		plainTimes[i] = time.Since(start)
	}

	st, err := File("g1.db").Open(ctx, engine.OpenOptions{Dir: filepath.Join(base, "engine"), Name: "g1"})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	s := st.(*Store)
	run(t, s, `CREATE TABLE t(id INTEGER PRIMARY KEY, v BLOB)`)
	engTimes := make([]time.Duration, iterations)
	draftTimes := make([]time.Duration, iterations)
	for i := range engTimes {
		start := time.Now()
		d, err := s.Draft(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := d.ExecContext(ctx, `INSERT INTO t(v) VALUES (?)`, payload); err != nil {
			t.Fatal(err)
		}
		c, err := d.Commit()
		if err != nil {
			t.Fatal(err)
		}
		draftTimes[i] = time.Since(start)
		ap, err := s.Begin(ctx, uint64(i+1))
		if err != nil {
			t.Fatal(err)
		}
		if err := s.ApplyChange(ctx, ap, c); err != nil {
			t.Fatal(err)
		}
		if err := ap.Commit(1); err != nil {
			t.Fatal(err)
		}
		engTimes[i] = time.Since(start)
	}
	report := func(name string, ds []time.Duration) {
		sorted := append([]time.Duration(nil), ds...)
		for i := 1; i < len(sorted); i++ {
			for j := i; j > 0 && sorted[j] < sorted[j-1]; j-- {
				sorted[j], sorted[j-1] = sorted[j-1], sorted[j]
			}
		}
		var sum time.Duration
		for _, d := range ds {
			sum += d
		}
		t.Logf("%-28s mean %v  p50 %v  p99 %v", name, sum/time.Duration(len(ds)), sorted[len(sorted)/2], sorted[len(sorted)*99/100])
	}
	report("plain stock-driver insert", plainTimes)
	report("draft only (rolled back)", draftTimes)
	report("draft + apply round trip", engTimes)
}

func TestVerifyCopiedInventoryCountsMultipleTables(t *testing.T) {
	s := openStore(t, "verify")
	run(t, s,
		`CREATE TABLE alpha(id INTEGER PRIMARY KEY, value TEXT)`,
		`CREATE TABLE beta(id INTEGER PRIMARY KEY, value TEXT)`,
		`INSERT INTO alpha(value) VALUES ('a'), ('b')`,
		`INSERT INTO beta(value) VALUES ('x'), ('y'), ('z')`,
	)
	dir := t.TempDir()
	files, err := s.StageCopy(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	files, err = s.FinalizeCopy(context.Background(), dir, files)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	got, err := s.VerifyCopied(ctx, dir, files)
	if err != nil {
		t.Fatal(err)
	}
	counts := map[string]int64{}
	for _, table := range got.Tables {
		counts[table.Name] = table.Rows
	}
	if counts["alpha"] != 2 || counts["beta"] != 3 {
		t.Fatalf("table counts = %#v", counts)
	}
}

func TestSafeCaptureNameNULAndOrdinaryCharacters(t *testing.T) {
	if err := safeCaptureName("x0.db"); err != nil {
		t.Fatalf("x0.db rejected: %v", err)
	}
	if err := safeCaptureName("x\x00.db"); err == nil {
		t.Fatal("NUL filename accepted")
	}
}

// The writer commits with synchronous FULL unless the node relaxes it, and a
// database installed from a copy keeps the setting.
func TestRelaxedSyncSetsWriterPragma(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		relaxed bool
		want    int // PRAGMA synchronous: 1 NORMAL, 2 FULL
	}{{false, 2}, {true, 1}} {
		st, err := File("s.db").Open(ctx, engine.OpenOptions{Dir: t.TempDir(), Name: "s", RelaxedSync: c.relaxed})
		if err != nil {
			t.Fatal(err)
		}
		s := st.(*Store)
		check := func(when string) {
			var got int
			if err := s.wdb.QueryRowContext(ctx, "PRAGMA synchronous").Scan(&got); err != nil {
				t.Fatal(err)
			}
			if got != c.want {
				t.Fatalf("relaxed=%v %s: synchronous = %d, want %d", c.relaxed, when, got, c.want)
			}
		}
		check("after open")
		dir := t.TempDir()
		files, err := s.Copy(ctx, dir)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.Install(ctx, dir, files); err != nil {
			t.Fatal(err)
		}
		check("after install")
		s.Close()
	}
}

// VerifyFile checks a SQLite file that another engine copied, without a
// store: it lists the file's tables with their rows, and refuses a copy that
// is not exactly one file.
func TestVerifyFileWithoutStore(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	db, err := sql.Open("sqlite", filepath.Join(dir, "copy.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE t(v TEXT); INSERT INTO t VALUES ('a'), ('b'), ('c')`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	v, err := VerifyFile(ctx, dir, []engine.File{{Name: "copy.db"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(v.Tables) != 1 || v.Tables[0].Name != "t" || v.Tables[0].Rows != 3 {
		t.Fatalf("verification %+v, want table t with 3 rows", v)
	}
	if _, err := VerifyFile(ctx, dir, []engine.File{{Name: "copy.db"}, {Name: "other.db"}}); err == nil {
		t.Fatal("two files: accepted")
	}
}
