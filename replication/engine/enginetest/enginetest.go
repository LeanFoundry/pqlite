// Package enginetest is the conformance suite that every storage engine
// runs. Expectations that depend on engine.Caps are checked against the
// capabilities the engine declares, so an engine cannot claim one it lacks.
package enginetest

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/LeanFoundry/pqlite/replication/engine"
)

// Run executes the suite. newEngine returns a fresh engine value for each
// subtest; the stores themselves live in directories under t.TempDir.
func Run(t *testing.T, newEngine func(t *testing.T) engine.Engine) {
	suite := []struct {
		name string
		fn   func(*testing.T, func(*testing.T) engine.Engine)
	}{
		{"Identity", testIdentity},
		{"BeginCommit", testBeginCommit},
		{"Rollback", testRollback},
		{"Replay", testReplay},
		{"CopyWhileApplying", testCopyWhileApplying},
		{"InstallReplaces", testInstallReplaces},
		{"Quiesce", testQuiesce},
		{"CheckStatement", testCheckStatement},
		{"DraftAndApplyChange", testDraftAndApplyChange},
		{"ChangeConflict", testChangeConflict},
		{"ReadLinker", testReadLinker},
		{"ReopenKeepsData", testReopen},
	}
	for _, s := range suite {
		t.Run(s.name, func(t *testing.T) { s.fn(t, newEngine) })
	}
}

// openStore opens a store of a new engine value in dir and closes it with
// the test.
func openStore(t *testing.T, newEngine func(*testing.T) engine.Engine, dir, name string) engine.Store {
	t.Helper()
	st, err := newEngine(t).Open(context.Background(), engine.OpenOptions{Dir: dir, Name: name})
	if err != nil {
		t.Fatalf("open %s: %v", name, err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

func newStore(t *testing.T, newEngine func(*testing.T) engine.Engine, name string) engine.Store {
	t.Helper()
	return openStore(t, newEngine, t.TempDir(), name)
}

const metaSchema = `CREATE TABLE IF NOT EXISTS conf_meta(id INTEGER PRIMARY KEY, applied INTEGER NOT NULL)`

// batch applies one batch the way the node does: it skips an index at or
// below the stored one, runs fn, stores the index and commits. It reports
// whether the batch ran.
func batch(t testing.TB, st engine.Store, idx uint64, fn func(ctx context.Context, a engine.Apply) error) (bool, error) {
	ctx := context.Background()
	a, err := st.Begin(ctx, idx)
	if err != nil {
		return false, err
	}
	fail := func(err error) (bool, error) {
		a.Rollback()
		return false, err
	}
	if _, err := a.ExecContext(ctx, metaSchema); err != nil {
		return fail(err)
	}
	if _, err := a.ExecContext(ctx, `INSERT INTO conf_meta SELECT 1, 0 WHERE NOT EXISTS (SELECT 1 FROM conf_meta)`); err != nil {
		return fail(err)
	}
	rows, err := a.QueryContext(ctx, `SELECT applied FROM conf_meta WHERE id = 1`)
	if err != nil {
		return fail(err)
	}
	var stored int64
	if rows.Next() {
		if err := rows.Scan(&stored); err != nil {
			rows.Close()
			return fail(err)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fail(err)
	}
	if int64(idx) <= stored {
		return false, a.Rollback()
	}
	if fn != nil {
		if err := fn(ctx, a); err != nil {
			return fail(err)
		}
	}
	if _, err := a.ExecContext(ctx, `UPDATE conf_meta SET applied = ? WHERE id = 1`, int64(idx)); err != nil {
		return fail(err)
	}
	return true, a.Commit(idx)
}

func mustBatch(t *testing.T, st engine.Store, idx uint64, stmts ...string) {
	t.Helper()
	ran, err := batch(t, st, idx, func(ctx context.Context, a engine.Apply) error {
		for _, q := range stmts {
			if _, err := a.ExecContext(ctx, q); err != nil {
				return fmt.Errorf("%s: %w", q, err)
			}
		}
		return nil
	})
	if err != nil || !ran {
		t.Fatalf("batch %d: ran=%v err=%v", idx, ran, err)
	}
}

func query(t testing.TB, db *sql.DB, q string, args ...any) string {
	t.Helper()
	rows, err := db.QueryContext(context.Background(), q, args...)
	if err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	defer rows.Close()
	cols, _ := rows.Columns()
	out := ""
	for rows.Next() {
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			t.Fatal(err)
		}
		for i, v := range vals {
			if b, ok := v.([]byte); ok {
				v = string(b)
			}
			if i > 0 {
				out += "|"
			}
			out += fmt.Sprint(v)
		}
		out += "\n"
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func testIdentity(t *testing.T, newEngine func(*testing.T) engine.Engine) {
	e := newEngine(t)
	if e.Name() == "" {
		t.Fatal("empty engine name")
	}
	c := e.Caps()
	st := newStore(t, newEngine, "ident")
	if st.ReadDB() == nil {
		t.Fatal("nil ReadDB")
	}
	if p, ok := st.(engine.Pather); ok {
		if _, err := os.Stat(p.Path()); err != nil {
			t.Fatalf("Path %q: %v", p.Path(), err)
		}
	}
	t.Logf("engine %s: %+v", e.Name(), c)
}

func testBeginCommit(t *testing.T, newEngine func(*testing.T) engine.Engine) {
	ctx := context.Background()
	st := newStore(t, newEngine, "bc")
	mustBatch(t, st, 1, `CREATE TABLE kv(k INTEGER PRIMARY KEY, v TEXT)`, `INSERT INTO kv VALUES (1,'a')`)
	a, err := st.Begin(ctx, 2)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.ExecContext(ctx, `INSERT INTO kv VALUES (2,'b')`); err != nil {
		t.Fatal(err)
	}
	// The batch sees its own writes; readers see committed data only.
	rows, err := a.QueryContext(ctx, `SELECT count(*) FROM kv`)
	if err != nil {
		t.Fatal(err)
	}
	var n int
	rows.Next()
	rows.Scan(&n)
	rows.Close()
	if n != 2 {
		t.Fatalf("batch sees %d rows, want 2", n)
	}
	if got := query(t, st.ReadDB(), `SELECT count(*) FROM kv`); got != "1\n" {
		t.Fatalf("reader sees %q before commit", got)
	}
	if err := a.Commit(2); err != nil {
		t.Fatal(err)
	}
	if got := query(t, st.ReadDB(), `SELECT k, v FROM kv ORDER BY k`); got != "1|a\n2|b\n" {
		t.Fatalf("after commit: %q", got)
	}
	if got := st.Applied(); got != 2 {
		t.Fatalf("Applied = %d after Commit(2)", got)
	}
	// Commit(0) keeps the recorded index.
	if a, err = st.Begin(ctx, 0); err != nil {
		t.Fatal(err)
	}
	if err := a.Commit(0); err != nil {
		t.Fatal(err)
	}
	if got := st.Applied(); got != 2 {
		t.Fatalf("Applied = %d after Commit(0), want 2", got)
	}
	if _, err := st.ReadDB().ExecContext(ctx, `INSERT INTO kv VALUES (3,'c')`); err == nil {
		t.Fatal("the read pool accepted a write")
	}
}

func testRollback(t *testing.T, newEngine func(*testing.T) engine.Engine) {
	ctx := context.Background()
	st := newStore(t, newEngine, "rb")
	mustBatch(t, st, 1, `CREATE TABLE kv(k INTEGER PRIMARY KEY, v TEXT)`)
	if !newEngine(t).Caps().Transactional {
		// Without transactions the contract is that a replay of the same batch
		// leaves the same rows.
		for range 2 {
			if _, err := batch(t, st, 2, func(ctx context.Context, a engine.Apply) error {
				_, err := a.ExecContext(ctx, `INSERT INTO kv VALUES (1,'x') ON CONFLICT(k) DO UPDATE SET v = 'x'`)
				return err
			}); err != nil {
				t.Fatal(err)
			}
		}
		if got := query(t, st.ReadDB(), `SELECT k, v FROM kv`); got != "1|x\n" {
			t.Fatalf("rows = %q", got)
		}
		return
	}
	a, err := st.Begin(ctx, 2)
	if err != nil {
		t.Fatal(err)
	}
	a.ExecContext(ctx, `INSERT INTO kv VALUES (1,'x')`)
	a.ExecContext(ctx, `UPDATE conf_meta SET applied = 2 WHERE id = 1`)
	if err := a.Rollback(); err != nil {
		t.Fatal(err)
	}
	if got := query(t, st.ReadDB(), `SELECT count(*) FROM kv`); got != "0\n" {
		t.Fatalf("rows after rollback: %q", got)
	}
	if got := query(t, st.ReadDB(), `SELECT applied FROM conf_meta`); got != "1\n" {
		t.Fatalf("applied index after rollback: %q", got)
	}
	if got := st.Applied(); got != 1 {
		t.Fatalf("Applied = %d after rollback, want 1", got)
	}
	// A new batch can begin right away.
	mustBatch(t, st, 2, `INSERT INTO kv VALUES (1,'y')`)
}

func testReplay(t *testing.T, newEngine func(*testing.T) engine.Engine) {
	st := newStore(t, newEngine, "replay")
	mustBatch(t, st, 1, `CREATE TABLE kv(k INTEGER PRIMARY KEY, v INTEGER)`, `CREATE TABLE log(n INTEGER)`)
	body := func(ctx context.Context, a engine.Apply) error {
		for _, q := range []string{
			`INSERT INTO kv VALUES (1, 10)`,
			`UPDATE kv SET v = 99 WHERE k = 1`,
			`DELETE FROM kv WHERE k = 7`,
			`INSERT INTO log VALUES (1)`,
		} {
			if _, err := a.ExecContext(ctx, q); err != nil {
				return err
			}
		}
		return nil
	}
	ran, err := batch(t, st, 2, body)
	if err != nil || !ran {
		t.Fatalf("first apply: ran=%v err=%v", ran, err)
	}
	ran, err = batch(t, st, 2, body)
	if err != nil || ran {
		t.Fatalf("second apply of index 2: ran=%v err=%v, want skipped", ran, err)
	}
	if got := query(t, st.ReadDB(), `SELECT k, v FROM kv`); got != "1|99\n" {
		t.Fatalf("kv = %q", got)
	}
	if got := query(t, st.ReadDB(), `SELECT count(*) FROM log`); got != "1\n" {
		t.Fatalf("log rows = %q", got)
	}
}

func testCopyWhileApplying(t *testing.T, newEngine func(*testing.T) engine.Engine) {
	ctx := context.Background()
	src := newStore(t, newEngine, "copy")
	mustBatch(t, src, 1, `CREATE TABLE kv(k INTEGER PRIMARY KEY)`)
	var last atomic.Uint64
	stop := make(chan struct{})
	var wg sync.WaitGroup
	var applyErr atomic.Value
	wg.Add(1)
	go func() {
		defer wg.Done()
		for idx := uint64(2); ; idx++ {
			select {
			case <-stop:
				return
			default:
			}
			i := idx
			if _, err := batch(t, src, idx, func(ctx context.Context, a engine.Apply) error {
				_, err := a.ExecContext(ctx, `INSERT INTO kv VALUES (?)`, int64(i))
				return err
			}); err != nil {
				applyErr.Store(err)
				return
			}
			last.Store(idx)
		}
	}()
	defer func() {
		close(stop)
		wg.Wait()
		if err, _ := applyErr.Load().(error); err != nil {
			t.Errorf("applier: %v", err)
		}
	}()
	for last.Load() < 3 {
		time.Sleep(time.Millisecond)
	}
	for round := range 5 {
		dir := t.TempDir()
		files, err := src.Copy(ctx, dir)
		if err != nil {
			t.Fatalf("copy %d: %v", round, err)
		}
		if len(files) == 0 {
			t.Fatal("copy returned no files")
		}
		for _, f := range files {
			data, err := os.ReadFile(dir + "/" + f.Name)
			if err != nil {
				t.Fatal(err)
			}
			if int64(len(data)) != f.Size || fmt.Sprintf("%x", sha256.Sum256(data)) != f.SHA256 {
				t.Fatalf("file %s does not match its size and hash", f.Name)
			}
		}
		dst := newStore(t, newEngine, "copy")
		if err := dst.Install(ctx, dir, files); err != nil {
			t.Fatalf("install %d: %v", round, err)
		}
		// The copy is one state: the stored index is the highest key.
		got := query(t, dst.ReadDB(), `SELECT (SELECT applied FROM conf_meta), count(*), max(k) FROM kv`)
		var applied, n, mx int
		if _, err := fmt.Sscanf(got, "%d|%d|%d", &applied, &n, &mx); err != nil {
			t.Fatalf("parse %q: %v", got, err)
		}
		if applied != mx || n != mx-1 {
			t.Fatalf("round %d: applied %d, %d rows, max key %d", round, applied, n, mx)
		}
		time.Sleep(3 * time.Millisecond)
	}
}

func testInstallReplaces(t *testing.T, newEngine func(*testing.T) engine.Engine) {
	ctx := context.Background()
	src := newStore(t, newEngine, "inst")
	mustBatch(t, src, 1, `CREATE TABLE only_src(v TEXT)`, `INSERT INTO only_src VALUES ('s1'),('s2')`)
	dst := newStore(t, newEngine, "inst")
	mustBatch(t, dst, 1, `CREATE TABLE only_dst(v TEXT)`, `INSERT INTO only_dst VALUES ('d1')`)
	mustBatch(t, dst, 2, `INSERT INTO only_dst VALUES ('d2')`)
	rdb := dst.ReadDB()
	if got := query(t, rdb, `SELECT count(*) FROM only_dst`); got != "2\n" {
		t.Fatalf("before install: %q", got)
	}
	dir := t.TempDir()
	files, err := src.Copy(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := dst.Install(ctx, dir, files); err != nil {
		t.Fatal(err)
	}
	// The reader pool taken before the install serves the new content.
	if got := query(t, rdb, `SELECT v FROM only_src ORDER BY v`); got != "s1\ns2\n" {
		t.Fatalf("after install: %q", got)
	}
	if _, err := rdb.QueryContext(ctx, `SELECT * FROM only_dst`); err == nil {
		t.Fatal("old table still readable after install")
	}
	if got := query(t, rdb, `SELECT applied FROM conf_meta`); got != "1\n" {
		t.Fatalf("applied index after install = %q, want the installed one", got)
	}
	if got := dst.Applied(); got != 1 {
		t.Fatalf("Applied = %d after install, want the installed 1", got)
	}
	// The installed store takes the next batch.
	mustBatch(t, dst, 2, `INSERT INTO only_src VALUES ('s3')`)
	if got := query(t, dst.ReadDB(), `SELECT count(*) FROM only_src`); got != "3\n" {
		t.Fatalf("after next batch: %q", got)
	}
}

func testQuiesce(t *testing.T, newEngine func(*testing.T) engine.Engine) {
	ctx := context.Background()
	st := newStore(t, newEngine, "q")
	other := newStore(t, newEngine, "other")
	mustBatch(t, st, 1, `CREATE TABLE kv(k INTEGER PRIMARY KEY)`, `INSERT INTO kv VALUES (1)`)
	mustBatch(t, other, 1, `CREATE TABLE kv(k INTEGER PRIMARY KEY)`)
	paths, err := st.Quiesce(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) == 0 {
		t.Fatal("Quiesce returned no files")
	}
	hash := func() map[string]string {
		h := map[string]string{}
		for _, p := range paths {
			data, err := os.ReadFile(p)
			if err != nil {
				t.Fatal(err)
			}
			h[p] = fmt.Sprintf("%x", sha256.Sum256(data))
		}
		return h
	}
	before := hash()

	// A writer on the quiesced store does not get through.
	short, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	if a, err := st.Begin(short, 2); err == nil {
		a.Rollback()
		t.Fatal("Begin succeeded on a quiesced store")
	}
	cancel()
	// Reads keep working.
	if got := query(t, st.ReadDB(), `SELECT count(*) FROM kv`); got != "1\n" {
		t.Fatalf("read while quiesced: %q", got)
	}

	// The caller keeps applying through the second store while the files of
	// the first stay byte for byte the same.
	d := 5 * time.Second
	if testing.Short() {
		d = time.Second
	}
	deadline := time.Now().Add(d)
	idx := uint64(2)
	for time.Now().Before(deadline) {
		i := idx
		if _, err := batch(t, other, idx, func(ctx context.Context, a engine.Apply) error {
			_, err := a.ExecContext(ctx, `INSERT INTO kv VALUES (?)`, int64(i))
			return err
		}); err != nil {
			t.Fatal(err)
		}
		idx++
		time.Sleep(10 * time.Millisecond)
	}
	for p, h := range hash() {
		if before[p] != h {
			t.Fatalf("%s changed while quiesced", p)
		}
	}
	if err := st.Resume(ctx); err != nil {
		t.Fatal(err)
	}
	mustBatch(t, st, 2, `INSERT INTO kv VALUES (2)`)
	if got := query(t, st.ReadDB(), `SELECT count(*) FROM kv`); got != "2\n" {
		t.Fatalf("after resume: %q", got)
	}
}

func testCheckStatement(t *testing.T, newEngine func(*testing.T) engine.Engine) {
	ctx := context.Background()
	st := newStore(t, newEngine, "check")
	if err := st.CheckStatement(ctx, `SELECT 1`); errors.Is(err, engine.ErrUnsupported) {
		t.Skip("engine replicates no statement lists")
	}
	for _, q := range []string{`INSERT INTO kv(k, v) VALUES (1, 'a')`, `UPDATE kv SET v = 'b' WHERE k = 1`, `DELETE FROM kv WHERE k = 1`} {
		if err := st.CheckStatement(ctx, q); err != nil {
			t.Fatalf("CheckStatement(%q) = %v, want accepted", q, err)
		}
	}
	if !newEngine(t).Caps().ChangeCapture {
		// Replicating statements means rejecting what differs between nodes.
		for _, q := range []string{`INSERT INTO kv(k, v) VALUES (1, random())`, `INSERT INTO kv(k, v) VALUES (1, datetime('now'))`} {
			if err := st.CheckStatement(ctx, q); err == nil {
				t.Fatalf("CheckStatement(%q) accepted a nondeterministic statement", q)
			}
		}
	}
}

func testDraftAndApplyChange(t *testing.T, newEngine func(*testing.T) engine.Engine) {
	ctx := context.Background()
	caps := newEngine(t).Caps()
	leader, follower := newStore(t, newEngine, "leader"), newStore(t, newEngine, "follower")
	const schema = `CREATE TABLE items(id INTEGER PRIMARY KEY, name TEXT, n INTEGER)`
	mustBatch(t, leader, 1, schema)
	mustBatch(t, follower, 1, schema)

	d, err := leader.Draft(ctx)
	if errors.Is(err, engine.ErrUnsupported) {
		t.Skip("engine has no Draft")
	}
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.ExecContext(ctx, `INSERT INTO items(id, name, n) VALUES (?, ?, ?), (?, ?, ?)`, 1, "a", 10, 2, "b", 20); err != nil {
		t.Fatal(err)
	}
	// Statements in the draft see the draft's earlier writes.
	rows, err := d.QueryContext(ctx, `SELECT count(*) FROM items`)
	if err != nil {
		t.Fatal(err)
	}
	var n int
	rows.Next()
	rows.Scan(&n)
	rows.Close()
	if n != 2 {
		t.Fatalf("draft sees %d rows, want 2", n)
	}
	if _, err := d.ExecContext(ctx, `UPDATE items SET n = n + 1 WHERE id = 2`); err != nil {
		t.Fatal(err)
	}
	c, err := d.Commit()
	if err != nil {
		t.Fatal(err)
	}
	if caps.ChangeCapture && c.Kind != engine.Changeset {
		t.Fatalf("kind = %v, want Changeset for an engine with change capture", c.Kind)
	}
	if !caps.ChangeCapture && c.Kind != engine.Statements {
		t.Fatalf("kind = %v, want Statements for an engine without change capture", c.Kind)
	}
	// The draft left nothing behind on the leader.
	if got := query(t, leader.ReadDB(), `SELECT count(*) FROM items`); got != "0\n" {
		t.Fatalf("leader has %q rows after the draft", got)
	}
	for i, st := range []engine.Store{leader, follower} {
		ran, err := batch(t, st, 2, func(ctx context.Context, a engine.Apply) error {
			return st.ApplyChange(ctx, a, c)
		})
		if err != nil || !ran {
			t.Fatalf("store %d: ran=%v err=%v", i, ran, err)
		}
	}
	const q = `SELECT id, name, n FROM items ORDER BY id`
	if l, f := query(t, leader.ReadDB(), q), query(t, follower.ReadDB(), q); l != f || l != "1|a|10\n2|b|21\n" {
		t.Fatalf("leader %q follower %q", l, f)
	}

	// A draft that only reads has no change; one that rolls back has none either.
	d, err = leader.Draft(ctx)
	if err != nil {
		t.Fatal(err)
	}
	r, err := d.QueryContext(ctx, `SELECT * FROM items`)
	if err != nil {
		t.Fatal(err)
	}
	r.Close()
	c, err = d.Commit()
	if err != nil {
		t.Fatal(err)
	}
	if caps.ChangeCapture && c.Kind != engine.NoChange {
		t.Fatalf("read-only draft kind = %v, want NoChange", c.Kind)
	}
	d, err = leader.Draft(ctx)
	if err != nil {
		t.Fatal(err)
	}
	d.ExecContext(ctx, `DELETE FROM items`)
	if err := d.Rollback(); err != nil {
		t.Fatal(err)
	}
	if got := query(t, leader.ReadDB(), `SELECT count(*) FROM items`); got != "2\n" {
		t.Fatalf("rows after rolled back draft: %q", got)
	}

	// A schema change replicates and runs on the follower.
	d, err = leader.Draft(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.ExecContext(ctx, `CREATE TABLE extra(id INTEGER PRIMARY KEY, v TEXT)`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.ExecContext(ctx, `INSERT INTO extra VALUES (1, 'x')`); err != nil {
		t.Fatal(err)
	}
	c, err = d.Commit()
	if err != nil {
		t.Fatal(err)
	}
	if c.Kind != engine.Statements || len(c.Stmts) == 0 {
		t.Fatalf("schema change kind = %v with %d statements, want Statements", c.Kind, len(c.Stmts))
	}
	for i, st := range []engine.Store{leader, follower} {
		if ran, err := batch(t, st, 3, func(ctx context.Context, a engine.Apply) error { return st.ApplyChange(ctx, a, c) }); err != nil || !ran {
			t.Fatalf("store %d: ran=%v err=%v", i, ran, err)
		}
	}
	if l, f := query(t, leader.ReadDB(), `SELECT * FROM extra`), query(t, follower.ReadDB(), `SELECT * FROM extra`); l != f || l != "1|x\n" {
		t.Fatalf("leader %q follower %q", l, f)
	}
}

func testChangeConflict(t *testing.T, newEngine func(*testing.T) engine.Engine) {
	if !newEngine(t).Caps().ChangeCapture {
		t.Skip("engine without change capture has no row conflicts")
	}
	ctx := context.Background()
	leader, follower := newStore(t, newEngine, "leader"), newStore(t, newEngine, "follower")
	if d, err := leader.Draft(ctx); errors.Is(err, engine.ErrUnsupported) {
		t.Skip("engine has no Draft")
	} else if err == nil {
		d.Rollback()
	}
	const schema = `CREATE TABLE t(id INTEGER PRIMARY KEY, v TEXT)`
	mustBatch(t, leader, 1, schema, `INSERT INTO t VALUES (1,'a'),(2,'b')`)
	mustBatch(t, follower, 1, schema, `INSERT INTO t VALUES (1,'a'),(2,'b')`)
	draft := func(stmts ...string) engine.Change {
		d, err := leader.Draft(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, q := range stmts {
			if _, err := d.ExecContext(ctx, q); err != nil {
				t.Fatal(err)
			}
		}
		c, err := d.Commit()
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	bad := draft(`UPDATE t SET v = 'A' WHERE id = 1`, `UPDATE t SET v = 'B' WHERE id = 2`)
	good := draft(`INSERT INTO t VALUES (3,'c')`)
	// The follower's row 2 is no longer what the leader saw.
	mustBatch(t, follower, 2, `UPDATE t SET v = 'zz' WHERE id = 2`)

	a, err := follower.Begin(ctx, 3)
	if err != nil {
		t.Fatal(err)
	}
	if err := follower.ApplyChange(ctx, a, bad); !errors.Is(err, engine.ErrChangeConflict) {
		a.Rollback()
		t.Fatalf("ApplyChange = %v, want ErrChangeConflict", err)
	}
	// The failed change left no partial rows in the batch, which stays usable.
	rows, err := a.QueryContext(ctx, `SELECT v FROM t WHERE id = 1`)
	if err != nil {
		t.Fatal(err)
	}
	var v string
	rows.Next()
	rows.Scan(&v)
	rows.Close()
	if v != "a" {
		t.Fatalf("row 1 = %q after the failed change, want a", v)
	}
	if err := follower.ApplyChange(ctx, a, good); err != nil {
		t.Fatal(err)
	}
	if err := a.Commit(3); err != nil {
		t.Fatal(err)
	}
	if got := query(t, follower.ReadDB(), `SELECT id, v FROM t ORDER BY id`); got != "1|a\n2|zz\n3|c\n" {
		t.Fatalf("rows = %q", got)
	}
}

func testReadLinker(t *testing.T, newEngine func(*testing.T) engine.Engine) {
	ctx := context.Background()
	a, b := newStore(t, newEngine, "a"), newStore(t, newEngine, "b")
	la, ok := a.(engine.ReadLinker)
	pa, ok2 := b.(engine.Pather)
	if !ok || !ok2 {
		t.Skip("engine has no cross database reads")
	}
	mustBatch(t, a, 1, `CREATE TABLE u(id INTEGER PRIMARY KEY, name TEXT)`, `INSERT INTO u VALUES (1,'ann')`)
	mustBatch(t, b, 1, `CREATE TABLE o(id INTEGER PRIMARY KEY, uid INTEGER, item TEXT)`, `INSERT INTO o VALUES (1,1,'pen')`)
	if err := la.LinkReadDBs(ctx, map[string]string{"bdb": pa.Path()}); err != nil {
		t.Fatal(err)
	}
	const q = `SELECT u.name, o.item FROM u JOIN bdb.o o ON o.uid = u.id`
	if got := query(t, a.ReadDB(), q); got != "ann|pen\n" {
		t.Fatalf("join = %q", got)
	}
	mustBatch(t, b, 2, `UPDATE o SET item = 'ink'`)
	if got := query(t, a.ReadDB(), q); got != "ann|ink\n" {
		t.Fatalf("join after commit on the sibling = %q", got)
	}
}

func testReopen(t *testing.T, newEngine func(*testing.T) engine.Engine) {
	dir := t.TempDir()
	st, err := newEngine(t).Open(context.Background(), engine.OpenOptions{Dir: dir, Name: "re"})
	if err != nil {
		t.Fatal(err)
	}
	mustBatch(t, st, 1, `CREATE TABLE t(v INTEGER)`, `INSERT INTO t VALUES (42)`)
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	st = openStore(t, newEngine, dir, "re")
	if got := query(t, st.ReadDB(), `SELECT v FROM t`); got != "42\n" {
		t.Fatalf("after reopen: %q", got)
	}
	if got := query(t, st.ReadDB(), `SELECT applied FROM conf_meta`); got != "1\n" {
		t.Fatalf("applied index after reopen: %q", got)
	}
	if got := st.Applied(); got != 1 {
		t.Fatalf("Applied = %d after reopen, want 1", got)
	}
}
