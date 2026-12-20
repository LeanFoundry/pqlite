package stream

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/LeanFoundry/pqlite/internal/repl/backup"
	"github.com/LeanFoundry/pqlite/internal/repl/nodeutil"
	"github.com/LeanFoundry/pqlite/replication/backups"
)

// histRig is a restoreRig over a data directory that a test closes and opens again with the stream on or off.
type histRig struct {
	*restoreRig
	dir string
}

func newHistRig(t *testing.T, interval time.Duration) *histRig {
	t.Helper()
	root := t.TempDir()
	h := &histRig{restoreRig: &restoreRig{t: t, store: backup.DirObjects(root), archive: backups.NewDirArchive(root), root: root}, dir: t.TempDir()}
	h.open(interval)
	h.exec(`CREATE TABLE t (id int PRIMARY KEY)`)
	return h
}

// open starts the node on the data directory, with the stream on every interval, or off with 0.
func (h *histRig) open(interval time.Duration) {
	h.t.Helper()
	if h.s != nil {
		h.s.Close()
	}
	h.s = streamS3(h.t, h.dir, interval, h.store)
	c := streamConnect(h.t, h.s)
	h.exec = func(stmts ...string) { h.t.Helper(); pgExec(h.t, c, stmts...) }
}

// segmentHistories are the histories that the segments in the store are under.
func segmentHistories(t *testing.T, store backup.Objects) []string {
	t.Helper()
	seen := map[string]bool{}
	var out []string
	for _, hour := range []bool{false, true} {
		for _, o := range segmentsOf(t, store, hour) {
			if !seen[o.History] {
				seen[o.History] = true
				out = append(out, o.History)
			}
		}
	}
	return out
}

func restoreIDs(t *testing.T, r *restoreRig, mutate ...func(*RestoreOptions)) []int {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "restored")
	o := r.options(dir)
	for _, m := range mutate {
		m(&o)
	}
	if _, err := Restore(context.Background(), o); err != nil {
		t.Fatal(err)
	}
	return restoredIDs(t, dir)
}

// A base taken before the change log started on its database (the upgrade of a database that existed) records index 0
// and no history: a restore must not apply the segments of the log that started later to it, which would lose the
// writes in between. It restores the base alone and says so, and refuses an index past the base. The test runs in a
// process of its own.
func TestS3StreamRestoreBaseBeforeLog(t *testing.T) {
	if inPQLiteChild(t) {
		return
	}
	h := newHistRig(t, 0) // no stream yet
	h.exec(`INSERT INTO t VALUES (1)`, `INSERT INTO t VALUES (2)`, `INSERT INTO t VALUES (3)`)
	if idx := h.base(); idx != 0 {
		t.Fatalf("a base of a database with no log is at index %d, want 0", idx)
	}
	h.exec(`INSERT INTO t VALUES (4)`, `INSERT INTO t VALUES (5)`) // in no segment and in no base
	h.open(time.Hour)                                              // the stream starts on the existing database
	h.exec(`INSERT INTO t VALUES (6)`, `INSERT INTO t VALUES (7)`)
	h.upload()

	dir := filepath.Join(t.TempDir(), "restored")
	res, err := Restore(context.Background(), h.options(dir))
	if err != nil {
		t.Fatal(err)
	}
	if got := restoredIDs(t, dir); !reflect.DeepEqual(got, seq(1, 3)) || res.Segments != 0 || res.Note == "" {
		t.Fatalf("restore of a base with no history: rows %v, %d segments, note %q; want the base alone, 1..3, and a note", got, res.Segments, res.Note)
	}
	o := h.options(filepath.Join(t.TempDir(), "later"))
	o.Index = 2
	if _, err := Restore(context.Background(), o); err == nil || !strings.Contains(err.Error(), "no change log history") {
		t.Fatalf("restore past a base with no history: %v, want an error that says it has none", err)
	}
}

// The stream turned off and on again starts a history of its own, in its own prefix: a restore from a base of the
// first history stops where that history stopped, and does not apply the segments of the second on a base that lacks
// the writes of the time it was off; once a base of the second history exists, the restore goes through it. The test
// runs in a process of its own.
func TestS3StreamHistoryAfterOffAndOn(t *testing.T) {
	if inPQLiteChild(t) {
		return
	}
	h := newHistRig(t, time.Hour)
	h.exec(`INSERT INTO t VALUES (1)`, `INSERT INTO t VALUES (2)`, `INSERT INTO t VALUES (3)`)
	h.upload()
	h.base()
	h.open(0) // off: the log tables go
	h.exec(`INSERT INTO t VALUES (4)`, `INSERT INTO t VALUES (5)`)
	h.open(time.Hour) // on again
	h.exec(`INSERT INTO t VALUES (6)`)
	h.upload()
	if hist := segmentHistories(t, h.store); len(hist) != 2 {
		t.Fatalf("segments under %d histories %v, want one for each time the log started", len(hist), hist)
	}
	if got := restoreIDs(t, h.restoreRig); !reflect.DeepEqual(got, seq(1, 3)) {
		t.Fatalf("restore without a base of the second history: rows %v, want 1..3, where the first history stopped", got)
	}
	h.base()
	h.exec(`INSERT INTO t VALUES (7)`)
	h.upload()
	if got := restoreIDs(t, h.restoreRig); !reflect.DeepEqual(got, seq(1, 7)) {
		t.Fatalf("restore from a base of the second history: rows %v, want 1..7", got)
	}
}

// A restored database is a new history: the node that starts on it writes its segments under another id, and the segments
// of the history that the base came from stay as they were, so that a restore from the same base gives the same
// result. The test runs in a process of its own.
func TestS3StreamRestoredNodeStartsNewHistory(t *testing.T) {
	if inPQLiteChild(t) {
		return
	}
	h := newHistRig(t, time.Hour)
	h.exec(`INSERT INTO t VALUES (1)`, `INSERT INTO t VALUES (2)`, `INSERT INTO t VALUES (3)`)
	h.upload()
	h.base()
	first := h.s.ident.Load().id

	dir := filepath.Join(t.TempDir(), "restored")
	if _, err := Restore(context.Background(), h.options(dir)); err != nil {
		t.Fatal(err)
	}
	if id, err := CopiedHistory(context.Background(), filepath.Join(dir, "pqlite.db")); err != nil || id != "" {
		t.Fatalf("the restored file has the history %q (%v), want none", id, err)
	}
	restored := streamS3(t, dir, time.Hour, h.store)
	rc := streamConnect(t, restored)
	pgExec(t, rc, `INSERT INTO t VALUES (4)`)
	if err := restored.s3Upload(context.Background()); err != nil {
		t.Fatal(err)
	}
	if id := restored.ident.Load().id; id == "" || id == first {
		t.Fatalf("the restored node's history is %q, the original's %q: want a new one", id, first)
	}
	if hist := segmentHistories(t, h.store); len(hist) != 2 {
		t.Fatalf("segments under %d histories %v, want 2", len(hist), hist)
	}
	if got := restoreIDs(t, h.restoreRig); !reflect.DeepEqual(got, seq(1, 3)) {
		t.Fatalf("restore after the restored node wrote: rows %v, want 1..3 (its row 4 is another history)", got)
	}
}

// A replica that is promoted starts a history of its own. Its writes are uploaded under it even when the old primary
// had put segments past the replica's index, and a base of the promoted node restores them. The new history asks for a
// base at once. The test runs in a process of its own.
func TestS3StreamPromotedReplicaHistory(t *testing.T) {
	if inPQLiteChild(t) {
		return
	}
	root := t.TempDir()
	store := backup.DirObjects(root)
	paddr, raddr := freePort(t), freePort(t)
	p := streamKeyed(t, t.TempDir(), func(c *Config) { c.Listen = paddr })
	pc := streamConnect(t, p)
	pgExec(t, pc, `CREATE TABLE t (id int PRIMARY KEY)`, `INSERT INTO t VALUES (1)`, `INSERT INTO t VALUES (2)`, `INSERT INTO t VALUES (3)`)
	r := streamKeyed(t, t.TempDir(), func(c *Config) {
		c.Listen, c.Primary = raddr, paddr
		c.S3Stream = S3Stream{Objects: store, Interval: 20 * time.Millisecond}
	})
	until(t, 30*time.Second, "the replica copies the database", caughtUp(p, r))
	oldID := r.ident.Load().id
	// What the old primary put that the replica never got: segments past the replica's index.
	if _, err := store.PutIfAbsent(context.Background(), r.segmentKey(r.applied.Load()+1, r.applied.Load()+8, false), strings.NewReader("x"), 1); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var asked []string
	r.OnNeedBase(func(reason, history string, index uint64) {
		mu.Lock()
		asked = append(asked, fmt.Sprintf("%s %d", reason, index))
		mu.Unlock()
	})
	p.Close()
	if err := r.Promote(context.Background()); err != nil {
		t.Fatal(err)
	}
	rc := streamConnect(t, r)
	pgExec(t, rc, `INSERT INTO t VALUES (4)`, `INSERT INTO t VALUES (5)`)
	newID := r.ident.Load().id
	if newID == oldID {
		t.Fatal("promotion kept the stream id")
	}
	applied := r.applied.Load()
	until(t, 10*time.Second, "the upload of the promoted node's own writes under its history", func() bool {
		segs, _ := listSegmentObjects(context.Background(), store, "pg", newID)
		return len(segs) > 0 && segs[len(segs)-1].Last == applied
	})
	mu.Lock()
	start := false
	for _, a := range asked {
		start = start || strings.HasPrefix(a, "start")
	}
	mu.Unlock()
	if !start {
		t.Fatalf("asked for %v, want a base to start the new history", asked)
	}

	rig := &restoreRig{t: t, s: r, store: store, archive: backups.NewDirArchive(root), root: root}
	rig.exec = func(stmts ...string) { t.Helper(); pgExec(t, rc, stmts...) }
	rig.base()
	rig.exec(`INSERT INTO t VALUES (6)`)
	until(t, 10*time.Second, "the upload of row 6", func() bool { return r.Status().S3UploadedIndex == r.applied.Load() })
	if got := restoreIDs(t, rig); !reflect.DeepEqual(got, seq(1, 6)) {
		t.Fatalf("restore of the promoted node: rows %v, want 1..6", got)
	}
}

// CopiedHistory reads the stream id of a file that has the log, and nothing from one that has not or whose
// _pqlite_stream is empty. The test runs in a process of its own.
func TestCopiedHistory(t *testing.T) {
	if inPQLiteChild(t) {
		return
	}
	ctx := context.Background()
	h := newHistRig(t, time.Hour)
	path := filepath.Join(t.TempDir(), "copy.db")
	if err := backups.SQLiteCapture(h.s.DB())(ctx, path); err != nil {
		t.Fatal(err)
	}
	if id, err := CopiedHistory(ctx, path); err != nil || id == "" || id != h.s.ident.Load().id {
		t.Fatalf("history of a copy %q, %v; want the stream id %q", id, err, h.s.ident.Load().id)
	}
	db, err := sql.Open("sqlite", nodeutil.SQLiteDSN(path, "_pragma=busy_timeout(5000)"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`DELETE FROM _pqlite_stream`); err != nil {
		t.Fatal(err)
	}
	if id, err := CopiedHistory(ctx, path); err != nil || id != "" {
		t.Fatalf("history of a copy with an empty _pqlite_stream %q, %v; want none", id, err)
	}
	if _, err := db.Exec(`DROP TABLE _pqlite_stream`); err != nil {
		t.Fatal(err)
	}
	if id, err := CopiedHistory(ctx, path); err != nil || id != "" {
		t.Fatalf("history of a copy with no _pqlite_stream %q, %v; want none", id, err)
	}
}
