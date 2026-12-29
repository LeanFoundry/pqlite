package stream

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/LeanFoundry/pqlite/internal/repl/backup"
	"github.com/LeanFoundry/pqlite/internal/repl/nodeutil"
	"github.com/LeanFoundry/pqlite/replication/backups"
)

// restoreRig is a node that streams to a directory store, and the archive in the same directory that holds its bases.
type restoreRig struct {
	t       *testing.T
	s       *StreamNode
	store   backup.Objects
	archive *backups.BackupArchive
	root    string
	exec    func(stmts ...string)
}

func newRestoreRig(t *testing.T, mutate ...func(*Config)) *restoreRig {
	t.Helper()
	root := t.TempDir()
	r := &restoreRig{t: t, store: backup.DirObjects(root), archive: backups.NewDirArchive(root), root: root}
	r.s = streamS3(t, t.TempDir(), time.Hour, r.store, mutate...) // the test uploads when it says
	c := streamConnect(t, r.s)
	r.exec = func(stmts ...string) { t.Helper(); pgExec(t, c, stmts...) }
	r.exec(`CREATE TABLE t (id int PRIMARY KEY)`)
	return r
}

// insert adds the rows from..to and returns the index of the last change.
func (r *restoreRig) insert(from, to int) uint64 {
	r.t.Helper()
	for i := from; i <= to; i++ {
		r.exec(fmt.Sprintf(`INSERT INTO t VALUES (%d)`, i))
	}
	return r.s.applied.Load()
}

func (r *restoreRig) upload() {
	r.t.Helper()
	if err := r.s.s3Upload(context.Background()); err != nil {
		r.t.Fatal(err)
	}
}

// base takes a standalone backup of the node into the archive, as pgserve does, and returns the index it records.
func (r *restoreRig) base() uint64 {
	r.t.Helper()
	ctx := context.Background()
	b, err := backups.OpenStandaloneBackups(ctx, backups.StandaloneBackupConfig{
		Capture: backups.SQLiteCapture(r.s.DB()), CapturedIndex: CopiedIndex,
		State: backups.FileBackupState(filepath.Join(r.t.TempDir(), "state.json")), StagingDir: r.t.TempDir(),
		OpenArchive: func(backups.BackupConfig) (*backups.BackupArchive, error) { return r.archive, nil }})
	if err != nil {
		r.t.Fatal(err)
	}
	defer b.Close()
	if err := b.ConfigureBackup(ctx, backups.BackupConfig{S3: "s3://bucket/x", Endpoint: "https://s3.example", AccessKey: "a", SecretKey: "b"}); err != nil {
		r.t.Fatal(err)
	}
	j, err := b.StartBackup(ctx, fmt.Sprint(time.Now().UnixNano()))
	if err != nil {
		r.t.Fatal(err)
	}
	var m []backups.Manifest
	waitFor(r.t, "the base", 30*time.Second, func() bool {
		got, err := b.BackupJob(ctx, j.JobID)
		if err == nil && got.State == "failed" {
			r.t.Fatalf("the base failed: %s", got.Error)
		}
		m, _ = b.BackupCatalog(ctx)
		return err == nil && got.State == "complete"
	})
	for _, x := range m {
		if x.BackupID == j.JobID {
			return x.AppliedIndex
		}
	}
	r.t.Fatal("the base is not in the catalog")
	return 0
}

func (r *restoreRig) options(dir string) RestoreOptions {
	return RestoreOptions{Archive: r.archive, Objects: r.store, Database: "pg", Dir: dir}
}

// restoredIDs are the ids in table t of the database that Restore built in dir.
func restoredIDs(t *testing.T, dir string) []int {
	t.Helper()
	db, err := sql.Open("sqlite", nodeutil.SQLiteDSN(filepath.Join(dir, "pqlite.db"), "mode=ro"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	rows, err := db.Query(`SELECT c1 FROM t16384 ORDER BY 1`) // the first user table is numbered 16384
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var ids []int
	for rows.Next() {
		var id int
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	return ids
}

func seq(from, to int) []int {
	var out []int
	for i := from; i <= to; i++ {
		out = append(out, i)
	}
	return out
}

// Restore takes the newest base that is not after the bound and the segments after it: to the end, to an index, and to
// a time, the database holds the rows that were there; a node opens on the result and goes on. The test runs in a
// process of its own.
func TestS3StreamRestore(t *testing.T) {
	if inPQLiteChild(t) {
		return
	}
	ctx := context.Background()
	r := newRestoreRig(t)
	r.insert(1, 3)
	r.upload()
	baseIdx := r.base()
	r.insert(4, 6)
	r.upload()
	time.Sleep(50 * time.Millisecond)
	mid := time.Now()
	time.Sleep(50 * time.Millisecond)
	idx6 := r.s.applied.Load()
	r.insert(7, 9)
	r.upload()
	end := r.s.applied.Load()

	for _, tc := range []struct {
		name  string
		opts  func(RestoreOptions) RestoreOptions
		ids   []int
		index uint64
	}{
		{"to the end", func(o RestoreOptions) RestoreOptions { return o }, seq(1, 9), end},
		{"to an index", func(o RestoreOptions) RestoreOptions { o.Index = idx6; return o }, seq(1, 6), idx6},
		{"to a time", func(o RestoreOptions) RestoreOptions { o.Time = mid; return o }, seq(1, 6), idx6},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "restored")
			res, err := Restore(ctx, tc.opts(r.options(dir)))
			if err != nil {
				t.Fatal(err)
			}
			if res.BaseIndex != baseIdx || res.Index != tc.index {
				t.Fatalf("restore %+v: base index %d and index %d, want %d and %d", res, res.BaseIndex, res.Index, baseIdx, tc.index)
			}
			if got := restoredIDs(t, dir); !reflect.DeepEqual(got, tc.ids) {
				t.Fatalf("rows %v, want %v", got, tc.ids)
			}
		})
	}

	// A base after the bound is not used: to the index of the first base's own state, the base is the one at that index.
	if res, err := Restore(ctx, func() RestoreOptions { o := r.options(filepath.Join(t.TempDir(), "d")); o.Index = baseIdx; return o }()); err != nil || res.Index != baseIdx || res.Segments != 0 {
		t.Fatalf("restore to the base itself: %+v, %v; want index %d from the base alone", res, err, baseIdx)
	}
	// The segments end before the index asked for.
	if _, err := Restore(ctx, func() RestoreOptions { o := r.options(filepath.Join(t.TempDir(), "e")); o.Index = end + 50; return o }()); err == nil || !strings.Contains(err.Error(), "end at index") {
		t.Fatalf("restore past the end: %v, want an error saying the segments end", err)
	}
	// With no base before the point there is nothing to restore.
	if _, err := Restore(ctx, func() RestoreOptions {
		o := r.options(filepath.Join(t.TempDir(), "f"))
		o.Time = time.Unix(1, 0)
		return o
	}()); err == nil || !strings.Contains(err.Error(), "no base") {
		t.Fatalf("restore before every base: %v, want an error saying there is no base", err)
	}

	// A node opens on the restored directory, holds the rows, takes writes and uploads them: the log tables of the
	// node that took the base are empty, so that its upload starts at the index of the database.
	dir := filepath.Join(t.TempDir(), "node")
	res, err := Restore(ctx, r.options(dir))
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", nodeutil.SQLiteDSN(filepath.Join(dir, "pqlite.db"), "mode=ro"))
	if err != nil {
		t.Fatal(err)
	}
	var logRows, slots int
	if err := db.QueryRow(`SELECT (SELECT count(*) FROM _pqlite_changes), (SELECT count(*) FROM _pqlite_slots)`).Scan(&logRows, &slots); err != nil || logRows != 0 || slots != 0 {
		t.Fatalf("the restored database has %d log rows and %d slots, %v; want none", logRows, slots, err)
	}
	db.Close()
	fresh := backup.DirObjects(t.TempDir())
	s := streamS3(t, dir, 20*time.Millisecond, fresh)
	c := streamConnect(t, s)
	pgExec(t, c, `INSERT INTO t VALUES (10)`)
	var n int
	if err := c.QueryRow(ctx, `SELECT count(*) FROM t`).Scan(&n); err != nil || n != 10 {
		t.Fatalf("the node on the restored directory has %d rows, %v; want 10", n, err)
	}
	waitFor(t, "the upload of the first write after the restore", 10*time.Second, func() bool { return s.Status().S3UploadedIndex == res.Index+1 })
	if segs := segmentsOf(t, fresh, false); len(segs) != 1 || segs[0].First != res.Index+1 {
		t.Fatalf("segments %+v, want one that starts after the restored index %d", segs, res.Index)
	}
}

// A hole between the base and the end is an error that names the index, unless a base after the hole is used. The test
// runs in a process of its own.
func TestS3StreamRestoreRefusesGap(t *testing.T) {
	if inPQLiteChild(t) {
		return
	}
	ctx := context.Background()
	r := newRestoreRig(t)
	r.insert(1, 2)
	r.upload()
	r.base()
	first := r.s.applied.Load()
	r.insert(3, 4)
	r.upload()
	r.insert(5, 6)
	r.upload()
	r.insert(7, 8)
	r.upload()
	segs, err := listSegmentObjects(ctx, r.store, "pg", r.s.ident.Load().id)
	if err != nil || len(segs) != 4 {
		t.Fatalf("%d segments, %v; want 4", len(segs), err)
	}
	if err := r.store.Delete(ctx, segs[2].Key); err != nil { // the segment with rows 5 and 6
		t.Fatal(err)
	}
	_, err = Restore(ctx, r.options(filepath.Join(t.TempDir(), "gap")))
	want := fmt.Sprintf("a gap after index %d", segs[1].Last)
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("restore over a gap: %v, want an error with %q", err, want)
	}
	// Up to the hole it works.
	dir := filepath.Join(t.TempDir(), "upto")
	if res, err := Restore(ctx, func() RestoreOptions { o := r.options(dir); o.Index = segs[1].Last; return o }()); err != nil || res.Index != segs[1].Last || first >= segs[1].Last {
		t.Fatalf("restore up to the hole: %+v, %v", res, err)
	}
	if got := restoredIDs(t, dir); !reflect.DeepEqual(got, seq(1, 4)) {
		t.Fatalf("rows %v, want 1..4", got)
	}
	// A base after the hole closes it.
	r.base()
	dir = filepath.Join(t.TempDir(), "after")
	if _, err := Restore(ctx, r.options(dir)); err != nil {
		t.Fatalf("restore from a base after the hole: %v", err)
	}
	if got := restoredIDs(t, dir); !reflect.DeepEqual(got, seq(1, 8)) {
		t.Fatalf("rows %v, want 1..8", got)
	}
	if _, err := os.Stat(filepath.Join(dir, "pqlite.db")); err != nil {
		t.Fatal(err)
	}
}

// A point older than the segments that are kept (a monthly base, whose segments the retention deleted) is refused with
// a message that says so and names the base to restore alone with --index, not with "restore a base from after the
// gap". The test runs in a process of its own.
func TestS3StreamRestoreOlderThanSegments(t *testing.T) {
	if inPQLiteChild(t) {
		return
	}
	ctx := context.Background()
	r := newRestoreRig(t)
	r.insert(1, 2)
	r.upload()
	old := r.base()
	r.insert(3, 4)
	r.upload()
	r.insert(5, 6)
	r.upload()
	newer := r.base()
	r.insert(7, 8)
	r.upload()
	if err := pruneSegmentObjects(ctx, r.store, "pg", r.s.ident.Load().id, map[string]uint64{r.s.ident.Load().id: newer}); err != nil { // what the retention does
		t.Fatal(err)
	}
	o := r.options(filepath.Join(t.TempDir(), "old"))
	o.Index = old + 1
	_, err := Restore(ctx, o)
	if err == nil || !strings.Contains(err.Error(), "older than the segments") || !strings.Contains(err.Error(), fmt.Sprintf("--index %d", old)) {
		t.Fatalf("restore of a point older than the segments: %v, want a message that says so and names --index %d", err, old)
	}
	o = r.options(filepath.Join(t.TempDir(), "base"))
	o.Index = old
	if res, err := Restore(ctx, o); err != nil || res.Index != old {
		t.Fatalf("restore of the base alone: %+v, %v", res, err)
	}
}

// A restore reads the hour segment instead of the minute segments that it covers, whether those are still there or
// not, and a restore that stops inside the hour applies only the rows up to the bound. The test runs in a process of
// its own.
func TestS3StreamRestoreWithHourly(t *testing.T) {
	if inPQLiteChild(t) {
		return
	}
	ctx := context.Background()
	clock := &testClock{t: time.Now().UTC()}
	root := t.TempDir()
	r := &restoreRig{t: t, store: backup.DirObjects(root), archive: backups.NewDirArchive(root), root: root}
	r.s = streamS3(t, t.TempDir(), time.Hour, r.store, withClock(clock))
	c := streamConnect(t, r.s)
	r.exec = func(stmts ...string) { t.Helper(); pgExec(t, c, stmts...) }
	r.exec(`CREATE TABLE t (id int PRIMARY KEY)`)
	r.insert(1, 2)
	r.upload()
	baseIdx := r.base()
	for i := 3; i <= 8; i++ { // a minute segment each
		r.insert(i, i)
		r.upload()
	}
	end := r.s.applied.Load()
	hours := logHours(t, r.s)
	clock.Advance(2 * time.Hour)
	if err := r.s.s3Merge(ctx); err != nil {
		t.Fatal(err)
	}
	if len(segmentsOf(t, r.store, true)) != len(hours) || len(segmentsOf(t, r.store, false)) != 7 {
		t.Fatalf("%d hour and %d minute segments, want %d and 7", len(segmentsOf(t, r.store, true)), len(segmentsOf(t, r.store, false)), len(hours))
	}
	check := func(name string, o RestoreOptions, ids []int, index uint64, segments int) {
		t.Helper()
		res, err := Restore(ctx, o)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if res.Index != index || res.BaseIndex != baseIdx || res.Segments != segments {
			t.Fatalf("%s: %+v, want index %d from base %d in %d segments", name, res, index, baseIdx, segments)
		}
		if got := restoredIDs(t, o.Dir); !reflect.DeepEqual(got, ids) {
			t.Fatalf("%s: rows %v, want %v", name, got, ids)
		}
	}
	// Whether the hour is in one hour segment or in two, a restore reads as few segments as the hours it spans.
	check("with the minute segments", r.options(filepath.Join(t.TempDir(), "a")), seq(1, 8), end, len(hours))
	check("to an index in the hour", func() RestoreOptions { o := r.options(filepath.Join(t.TempDir(), "b")); o.Index = end - 2; return o }(), seq(1, 6), end-2, len(hours))
	clock.Advance(31 * time.Minute)
	if err := r.s.s3Merge(ctx); err != nil {
		t.Fatal(err)
	}
	if n := len(segmentsOf(t, r.store, false)); n != 0 {
		t.Fatalf("%d minute segments left", n)
	}
	check("without the minute segments", r.options(filepath.Join(t.TempDir(), "c")), seq(1, 8), end, len(hours))
}

// TestS3StreamRestoreFreshProcess restores in a process that has opened no database yet, as pgserver restore does:
// the base is checked with SQLite before pqlite opens it.
func TestS3StreamRestoreFreshProcess(t *testing.T) {
	if root := os.Getenv("SQLRAFT_TEST_RESTORE_FROM"); root != "" {
		o := RestoreOptions{Archive: backups.NewDirArchive(root), Objects: backup.DirObjects(root), Database: "pg", Dir: t.TempDir()}
		if _, err := Restore(context.Background(), o); err != nil {
			t.Fatal(err)
		}
		if got := restoredIDs(t, o.Dir); !reflect.DeepEqual(got, seq(1, 6)) {
			t.Fatalf("restored ids %v, want 1..6", got)
		}
		return
	}
	if inPQLiteChild(t) {
		return
	}
	r := newRestoreRig(t)
	r.insert(1, 3)
	r.upload()
	r.base()
	r.insert(4, 6)
	r.upload()
	cmd := exec.Command(os.Args[0], "-test.run=^"+t.Name()+"$", "-test.count=1")
	cmd.Env = append(os.Environ(), "SQLRAFT_TEST_RESTORE_FROM="+r.root)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("restore in a fresh process: %v\n%s", err, out)
	}
}
