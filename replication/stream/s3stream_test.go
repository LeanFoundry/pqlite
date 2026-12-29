package stream

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/LeanFoundry/pqlite/internal/repl/backup"
	"github.com/LeanFoundry/pqlite/internal/repl/nodeutil"
	"github.com/LeanFoundry/pqlite/internal/repl/wire"
	"github.com/LeanFoundry/pqlite/replication/backups"
)

// streamS3 is a node with no cluster key that streams to the directory store dir every interval; an interval of 0
// leaves the stream off. With an interval of an hour the test does the uploader's work: the uploader of a primary is
// held where it starts, so that the two never run at once, and streamS3 does its first pass.
func streamS3(t *testing.T, dataDir string, interval time.Duration, store backup.Objects, mutate ...func(*Config)) *StreamNode {
	t.Helper()
	cfg := Config{DataDir: dataDir, Database: "pg", S3Stream: S3Stream{Objects: store, Interval: interval}}
	for _, m := range mutate {
		m(&cfg)
	}
	var held *heldUploader
	if cfg.S3Stream.on() && cfg.S3Stream.Interval == time.Hour && cfg.Primary == "" {
		held = &heldUploader{Objects: cfg.S3Stream.Objects, held: make(chan struct{})}
		cfg.S3Stream.Objects = held
	}
	s, err := Open(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	if held != nil {
		<-held.held
		if err := errors.Join(s.s3Resume(s.ctx), s.s3Pass(s.ctx)); err != nil {
			t.Logf("the first pass: %v", err) // the uploader logs it and goes on too
		}
	}
	return s
}

// heldUploader is a store whose first List, the first call of an uploader, returns only when the node closes.
type heldUploader struct {
	backup.Objects
	once sync.Once
	held chan struct{}
}

func (h *heldUploader) List(ctx context.Context, prefix string) ([]backup.ObjectInfo, error) {
	first := false
	h.once.Do(func() { first = true })
	if first {
		close(h.held)
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return h.Objects.List(ctx, prefix)
}

// With the S3 stream on and no cluster key the node keeps the change log: each commit adds a row, the slot s3 holds
// them, and no peer link listens. With no store or an interval of 0 there are no log tables, as in plain pqlite. The
// test runs in a process of its own.
func TestStreamLogOnWithS3(t *testing.T) {
	if inPQLiteChild(t) {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	dir := t.TempDir()
	s := streamS3(t, dir, time.Hour, backup.DirObjects(t.TempDir()))
	c := streamConnect(t, s)
	pgExec(t, c, `CREATE TABLE t (id int PRIMARY KEY, v text)`, `INSERT INTO t VALUES (1, 'one')`)
	idx := logIndexes(t, s)
	if len(idx) != 2 || idx[1] != 2 {
		t.Fatalf("change log indexes %v after two commits, want [1 2]", idx)
	}
	if st := s.Status(); st.AppliedIndex != 2 || st.Log == nil || st.Log.LastIndex != 2 || st.State != "primary" {
		t.Fatalf("status %+v", st)
	}
	if acked, ok := s.slotAcked(s3Slot); !ok || acked != 0 {
		t.Fatalf("slot %s: acked %d, present %v; want 0, true", s3Slot, acked, ok)
	}
	if s.link != nil {
		t.Fatal("a node without a cluster key opened the peer link")
	}
	// The slot holds the rows through a prune.
	if err := s.prune(ctx); err != nil {
		t.Fatal(err)
	}
	if got := logIndexes(t, s); len(got) != 2 {
		t.Fatalf("prune left %v, want both rows: the s3 slot has not passed them", got)
	}
	s.Close()

	// The same directory with the stream off drops the tables; the store alone, or the interval alone, is off.
	for i, off := range []struct {
		name   string
		mutate func(*Config)
	}{
		{"interval 0", func(c *Config) { c.S3Stream.Interval = 0 }},
		{"no store", func(c *Config) { c.S3Stream.Objects = nil }},
	} {
		name, mutate := off.name, off.mutate
		s := streamS3(t, dir, time.Hour, backup.DirObjects(t.TempDir()), mutate)
		var tables int
		if err := s.DB().QueryRow(`SELECT count(*) FROM sqlite_schema WHERE name IN ('_pqlite_stream', '_pqlite_changes', '_pqlite_slots')`).Scan(&tables); err != nil || tables != 0 {
			t.Fatalf("%s: %d change log tables, want none: %v", name, tables, err)
		}
		pgExec(t, streamConnect(t, s), fmt.Sprintf(`INSERT INTO t VALUES (%d, 'more')`, 10+i))
		if st := s.Status(); st.Log != nil {
			t.Fatalf("%s: status has a log: %+v", name, st.Log)
		}
		s.Close()
	}
}

// readStoredSegments decodes every plain segment under log/pg/ (the history is the stream id, which a segment holds as
// its cluster id) and returns them in key order.
func readStoredSegments(t *testing.T, store backup.Objects) []segment {
	t.Helper()
	list, err := store.List(context.Background(), "log/pg/")
	if err != nil {
		t.Fatal(err)
	}
	var out []segment
	for _, o := range list {
		rc, err := store.Open(context.Background(), o.Key)
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			t.Fatal(err)
		}
		seg, err := decodeSegment(data)
		if err != nil {
			t.Fatalf("%s: %v", o.Key, err)
		}
		parsed, _ := parseSegmentKey(o.Key)
		if want := fmt.Sprintf("log/pg/%s/%020d-%020d.seg", seg.ClusterID, seg.First, seg.Last); parsed.History != seg.ClusterID || o.Key != want {
			t.Fatalf("segment %s is named %s", want, o.Key)
		}
		out = append(out, seg)
	}
	return out
}

// storedIndexes is the index of every entry in the segments of store, which must follow each other.
func storedIndexes(t *testing.T, store backup.Objects) []uint64 {
	t.Helper()
	var out []uint64
	for _, seg := range readStoredSegments(t, store) {
		for _, e := range seg.Entries {
			if n := len(out); n > 0 && e.Index != out[n-1]+1 {
				t.Fatalf("the segments have index %d after %d", e.Index, out[n-1])
			}
			out = append(out, e.Index)
		}
	}
	return out
}

func waitFor(t *testing.T, what string, timeout time.Duration, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("%s did not happen within %v", what, timeout)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// The uploader puts the change log as segments named by their indexes, which together hold every row once and in
// order, each entry with the row's bytes, commit time and kind; the slot s3 follows, the log rows go after it, and
// the status and the lag metric say where the upload is. The test runs in a process of its own.
func TestS3StreamUploads(t *testing.T) {
	if inPQLiteChild(t) {
		return
	}
	store := backup.DirObjects(t.TempDir())
	s := streamS3(t, t.TempDir(), 20*time.Millisecond, store)
	c := streamConnect(t, s)
	pgExec(t, c, `CREATE TABLE t (id int PRIMARY KEY, v text)`)
	for i := 0; i < 20; i++ {
		pgExec(t, c, fmt.Sprintf(`INSERT INTO t VALUES (%d, 'row')`, i))
		if i%7 == 0 {
			time.Sleep(60 * time.Millisecond) // more than one segment
		}
	}
	applied := s.Status().AppliedIndex
	waitFor(t, "the upload of every change", 10*time.Second, func() bool { return s.Status().S3UploadedIndex == applied })
	idx := storedIndexes(t, store)
	if uint64(len(idx)) != applied || idx[0] != 1 {
		t.Fatalf("the segments hold %d entries from %d, want 1..%d", len(idx), idx[0], applied)
	}
	segs := readStoredSegments(t, store)
	if len(segs) < 2 {
		t.Fatalf("%d segment, want the changes to go in more than one", len(segs))
	}
	for _, seg := range segs {
		if seg.Database != "pg" || seg.ClusterID != s.ident.Load().id || seg.ClusterID == "" {
			t.Fatalf("segment header %+v, want database pg and the stream id %q", seg.segmentHeader, s.ident.Load().id)
		}
		for _, e := range seg.Entries {
			var data []byte
			if err := s.DB().QueryRow(`SELECT change FROM _pqlite_changes WHERE idx = ?`, e.Index).Scan(&data); err == nil && !bytes.Equal(data, e.Data) {
				t.Fatalf("entry %d differs from the log row", e.Index)
			}
			if kind, at, _ := wire.Header(e.Data); kind != e.Kind || !at.Equal(e.At) {
				t.Fatalf("entry %d: kind %d at %v, the change says %d at %v", e.Index, e.Kind, e.At, kind, at)
			}
		}
	}
	// The slot s3-hour holds the rows of the hour until it is merged; once it has passed them and prune has run, the
	// log is empty: nothing else holds it.
	time.Sleep(50 * time.Millisecond)
	if n := len(logIndexes(t, s)); uint64(n) != applied {
		t.Fatalf("%d rows in the log, want the %d that the slot s3-hour holds", n, applied)
	}
	s.ackSlot(s3HourSlot, applied)
	waitFor(t, "prune of the uploaded rows", 10*time.Second, func() bool { return len(logIndexes(t, s)) == 0 })
	if _, body := streamAdminGet(t, s.HealthHandler(), "/metrics"); !strings.Contains(body, "pqlite_s3_stream_lag_seconds 0\n") {
		t.Fatalf("/metrics has no lag of 0 after the upload:\n%s", body)
	}
}

// A node that starts with segments in the store whose last index is past its slot goes on after them: it lists
// log/pg/ and puts only the rows after. The test runs in a process of its own.
func TestS3StreamResumesFromListing(t *testing.T) {
	if inPQLiteChild(t) {
		return
	}
	store := backup.DirObjects(t.TempDir())
	dir := t.TempDir()
	s := streamS3(t, dir, time.Hour, store) // never uploads
	c := streamConnect(t, s)
	pgExec(t, c, `CREATE TABLE t (id int PRIMARY KEY)`)
	for i := 0; i < 5; i++ {
		pgExec(t, c, fmt.Sprintf(`INSERT INTO t VALUES (%d)`, i))
	}
	rows, err := logRows(s, 0)
	if err != nil || len(rows) != 6 {
		t.Fatalf("%d rows, %v", len(rows), err)
	}
	// What an earlier run put before it was stopped: rows 1..4, and a persisted slot that has not moved.
	h := segmentHeader{ClusterID: s.ident.Load().id, Database: "pg", First: 1, Last: 4}
	enc, err := encodeSegment(h, rows[:4])
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.PutIfAbsent(context.Background(), s.segmentKey(1, 4, false), bytes.NewReader(enc), int64(len(enc))); err != nil {
		t.Fatal(err)
	}
	s.Close()

	s = streamS3(t, dir, 20*time.Millisecond, store)
	waitFor(t, "the upload of rows 5 and 6", 10*time.Second, func() bool { return s.Status().S3UploadedIndex == 6 })
	segs := readStoredSegments(t, store)
	if len(segs) != 2 || segs[0].Last != 4 || segs[1].First != 5 || segs[1].Last != 6 {
		t.Fatalf("segments %d..%d and %d..%d (%d in all), want 1..4 and 5..6", segs[0].First, segs[0].Last, segs[len(segs)-1].First, segs[len(segs)-1].Last, len(segs))
	}
}

// failingStore fails PutIfAbsent while fail is set and times each attempt.
type failingStore struct {
	backup.Objects
	mu       sync.Mutex
	fail     bool
	attempts []time.Time
}

func (f *failingStore) PutIfAbsent(ctx context.Context, key string, r io.ReadSeeker, size int64) (bool, error) {
	f.mu.Lock()
	f.attempts = append(f.attempts, time.Now())
	fail := f.fail
	f.mu.Unlock()
	if fail {
		return false, errors.New("the store is down")
	}
	return f.Objects.PutIfAbsent(ctx, key, r, size)
}

func (f *failingStore) setFail(v bool) {
	f.mu.Lock()
	f.fail = v
	f.mu.Unlock()
}

func (f *failingStore) times() []time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]time.Time(nil), f.attempts...)
}

// With the store down the uploader tries again after a wait that doubles, the slot does not move, writes go on at
// their usual speed, and the lag metric grows; when the store is back the next try puts everything. The test runs in
// a process of its own.
func TestS3StreamBacksOffWithoutAck(t *testing.T) {
	if inPQLiteChild(t) {
		return
	}
	store := &failingStore{Objects: backup.DirObjects(t.TempDir()), fail: true}
	s := streamS3(t, t.TempDir(), 25*time.Millisecond, store)
	c := streamConnect(t, s)
	start := time.Now()
	pgExec(t, c, `CREATE TABLE t (id int PRIMARY KEY)`)
	for i := 0; i < 30; i++ {
		pgExec(t, c, fmt.Sprintf(`INSERT INTO t VALUES (%d)`, i))
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("31 writes took %v with the store down", d)
	}
	waitFor(t, "five failed attempts", 10*time.Second, func() bool { return len(store.times()) >= 5 })
	at := store.times()
	gaps := make([]time.Duration, 0, 4)
	for i := 1; i < 5; i++ {
		gaps = append(gaps, at[i].Sub(at[i-1]))
	}
	if gaps[3] < 2*gaps[0] || gaps[3] < 100*time.Millisecond {
		t.Fatalf("the waits between attempts %v do not grow with a doubling from 25ms", gaps)
	}
	if acked, _ := s.slotAcked(s3Slot); acked != 0 {
		t.Fatalf("the slot moved to %d without an upload", acked)
	}
	if got := len(logIndexes(t, s)); got != 31 {
		t.Fatalf("the log holds %d rows, want all 31 while nothing is uploaded", got)
	}
	if lag := s.s3LagSeconds(); lag <= 0 {
		t.Fatalf("lag %v with 31 changes waiting", lag)
	}
	store.setFail(false)
	waitFor(t, "the upload after the store is back", 10*time.Second, func() bool { return s.Status().S3UploadedIndex == 31 })
	if idx := storedIndexes(t, store.Objects); len(idx) != 31 {
		t.Fatalf("the store holds %d entries, want 31", len(idx))
	}
}

// A segment that is already at its key, put by a run that did not move the slot, is read: with the same entries the
// slot moves, and with others the upload stops with an error and the slot stays. The test runs in a process of its
// own.
func TestS3StreamExistingKey(t *testing.T) {
	if inPQLiteChild(t) {
		return
	}
	ctx := context.Background()
	store := backup.DirObjects(t.TempDir())
	s := streamS3(t, t.TempDir(), time.Hour, store)
	c := streamConnect(t, s)
	pgExec(t, c, `CREATE TABLE t (id int PRIMARY KEY)`, `INSERT INTO t VALUES (1)`)
	rows, err := logRows(s, 0)
	if err != nil || len(rows) != 2 {
		t.Fatalf("%d rows, %v", len(rows), err)
	}
	key := s.segmentKey(1, 2, false)
	put := func(entries []segmentEntry) {
		enc, err := encodeSegment(segmentHeader{ClusterID: "x", Database: "pg", First: 1, Last: 2}, entries)
		if err != nil {
			t.Fatal(err)
		}
		if created, err := store.PutIfAbsent(ctx, key, bytes.NewReader(enc), int64(len(enc))); err != nil || !created {
			t.Fatalf("put: %v, %v", created, err)
		}
	}
	other := []segmentEntry{rows[0], {Index: 2, At: rows[1].At, Kind: rows[1].Kind, Data: append([]byte("x"), rows[1].Data...)}}
	put(other)
	if err := s.s3Upload(ctx); err == nil || !strings.Contains(err.Error(), "differs") {
		t.Fatalf("upload over a different segment: %v, want an error saying it differs", err)
	}
	if acked, _ := s.slotAcked(s3Slot); acked != 0 {
		t.Fatalf("the slot moved to %d over a different segment", acked)
	}
	if err := store.Delete(ctx, key); err != nil {
		t.Fatal(err)
	}
	put(rows)
	if err := s.s3Upload(ctx); err != nil {
		t.Fatalf("upload over the same segment: %v", err)
	}
	if acked, _ := s.slotAcked(s3Slot); acked != 2 {
		t.Fatalf("the slot is at %d after the same segment was found, want 2", acked)
	}
}

// The log over its cap drops the slot s3 with the rows it held: the uploader sees the gap, resumes after the oldest
// row that is left, and asks for a new base. The test runs in a process of its own.
func TestS3StreamGapAsksForBase(t *testing.T) {
	if inPQLiteChild(t) {
		return
	}
	ctx := context.Background()
	store := backup.DirObjects(t.TempDir())
	s := streamS3(t, t.TempDir(), time.Hour, store, func(c *Config) { c.ReplicationMaxLog = 1 })
	var asked struct {
		sync.Mutex
		reason string
		index  uint64
	}
	s.OnNeedBase(func(reason, history string, index uint64) {
		asked.Lock()
		asked.reason, asked.index = reason, index
		asked.Unlock()
	})
	c := streamConnect(t, s)
	pgExec(t, c, `CREATE TABLE t (id int PRIMARY KEY)`)
	for i := 0; i < 3; i++ {
		pgExec(t, c, fmt.Sprintf(`INSERT INTO t VALUES (%d)`, i))
	}
	if err := s.prune(ctx); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.slotAcked(s3Slot); ok {
		t.Fatal("the slot s3 is still there with the log over a cap of 1 byte")
	}
	if err := s.s3Pass(ctx); err != nil { // the upload finds the gap, and the check asks for the base
		t.Fatal(err)
	}
	asked.Lock()
	defer asked.Unlock()
	if asked.reason != "gap" {
		t.Fatalf("no base was asked for (reason %q)", asked.reason)
	}
	first, _ := s.firstLogIndex(ctx)
	if acked, ok := s.slotAcked(s3Slot); !ok || acked != s.applied.Load() || asked.index != first-1 {
		t.Fatalf("slot at %d (%v), resume after %d, first row %d, applied %d", acked, ok, asked.index, first, s.applied.Load())
	}
}

// A request for a base stays pending until a base that covers it is in the catalog: each pass asks again, so that a
// request that was lost (a queue that was full, a backup that failed) is made again. A base before the gap does not
// cover it. The test runs in a process of its own.
func TestS3StreamPendingBaseRetried(t *testing.T) {
	if inPQLiteChild(t) {
		return
	}
	ctx := context.Background()
	s := streamS3(t, t.TempDir(), time.Hour, backup.DirObjects(t.TempDir()), func(c *Config) { c.ReplicationMaxLog = 1 })
	var mu sync.Mutex
	var asked []string
	var base uint64
	var found bool
	s.OnNeedBase(func(reason, history string, index uint64) {
		mu.Lock()
		asked = append(asked, fmt.Sprintf("%s %d", reason, index))
		mu.Unlock()
	})
	s.SetBaseIndex(func(context.Context, string) (uint64, bool, error) {
		mu.Lock()
		defer mu.Unlock()
		return base, found, nil
	})
	c := streamConnect(t, s)
	pgExec(t, c, `CREATE TABLE t (id int PRIMARY KEY)`)
	for i := 0; i < 3; i++ {
		pgExec(t, c, fmt.Sprintf(`INSERT INTO t VALUES (%d)`, i))
	}
	if err := s.prune(ctx); err != nil {
		t.Fatal(err)
	}
	first, _ := s.firstLogIndex(ctx)
	gap := fmt.Sprintf("gap %d", first-1)
	// pass runs a pass and says how often it asked for the gap.
	pass := func() (n int) {
		mu.Lock()
		asked = nil
		mu.Unlock()
		if err := s.s3Pass(ctx); err != nil {
			t.Fatal(err)
		}
		mu.Lock()
		defer mu.Unlock()
		for _, a := range asked {
			if a == gap {
				n++
			}
		}
		return n
	}
	if n := pass(); n == 0 {
		t.Fatalf("the pass that found the gap did not ask for %q", gap)
	}
	if n := pass(); n == 0 {
		t.Fatalf("the next pass did not ask for %q again, with no base in the catalog", gap)
	}
	mu.Lock()
	base, found = first-2, true // a base from before the gap
	mu.Unlock()
	if n := pass(); n == 0 {
		t.Fatalf("a pass did not ask for %q with a base at %d, before the gap", gap, first-2)
	}
	mu.Lock()
	base = first - 1
	mu.Unlock()
	if n := pass(); n != 0 {
		t.Fatalf("a pass asked for %q again with a base at %d that covers it (asked %v)", gap, first-1, asked)
	}
	mu.Lock()
	defer mu.Unlock()
	for _, a := range asked {
		t.Errorf("a pass asked for %q with the base in the catalog", a)
	}
}

// A VACUUM INTO copy taken while writes go on holds one snapshot: the index in _pqlite_applied, the last row of the
// change log and the user rows agree, and CopiedIndex reads that index. A file with no log tables is at index 0. The
// test runs in a process of its own.
func TestCopiedIndexMatchesLog(t *testing.T) {
	if inPQLiteChild(t) {
		return
	}
	ctx := context.Background()
	s := streamS3(t, t.TempDir(), time.Hour, backup.DirObjects(t.TempDir())) // the rows stay in the log
	c := streamConnect(t, s)
	pgExec(t, c, `CREATE TABLE t (id int PRIMARY KEY)`) // index 1; each insert after it is one index and one row
	stop := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		for i := 0; ; i++ {
			select {
			case <-stop:
				done <- nil
				return
			default:
			}
			if _, err := c.Exec(ctx, fmt.Sprintf(`INSERT INTO t VALUES (%d)`, i)); err != nil {
				done <- err
				return
			}
		}
	}()
	capture := backups.SQLiteCapture(s.DB())
	var last uint64
	for i := 0; i < 8; i++ {
		time.Sleep(20 * time.Millisecond)
		path := filepath.Join(t.TempDir(), "copy.db")
		if err := capture(ctx, path); err != nil {
			t.Fatal(err)
		}
		idx, err := CopiedIndex(ctx, path)
		if err != nil {
			t.Fatal(err)
		}
		db, err := sql.Open("sqlite", nodeutil.SQLiteDSN(path, "mode=ro"))
		if err != nil {
			t.Fatal(err)
		}
		var maxIdx, rows int64
		// t16384 is the table t: the first user table is numbered 16384, as in PostgreSQL.
		err = db.QueryRow(`SELECT (SELECT max(idx) FROM _pqlite_changes), (SELECT count(*) FROM t16384)`).Scan(&maxIdx, &rows)
		db.Close()
		if err != nil {
			t.Fatal(err)
		}
		if uint64(maxIdx) != idx || uint64(rows) != idx-1 || idx < last {
			t.Fatalf("copy %d: index %d, last log row %d, %d user rows (want %d), previous copy at %d", i, idx, maxIdx, rows, idx-1, last)
		}
		last = idx
	}
	close(stop)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if last < 3 {
		t.Fatalf("the copies saw only %d changes: the writes did not overlap them", last)
	}
	plain, err := sql.Open("sqlite", nodeutil.SQLiteDSN(filepath.Join(t.TempDir(), "plain.db"), "mode=rwc"))
	if err != nil {
		t.Fatal(err)
	}
	defer plain.Close()
	var plainPath string
	plain.QueryRow(`SELECT file FROM pragma_database_list WHERE name = 'main'`).Scan(&plainPath)
	if _, err := plain.Exec(`CREATE TABLE x (a)`); err != nil {
		t.Fatal(err)
	}
	if idx, err := CopiedIndex(ctx, plainPath); err != nil || idx != 0 {
		t.Fatalf("a file with no _pqlite_applied is at index %d, %v; want 0", idx, err)
	}
	// A database that a Raft node wrote has the index in _pqlite_meta alone, until the stream's first commit.
	for _, step := range []struct {
		stmt string
		want uint64
	}{
		{`CREATE TABLE _pqlite_meta (key TEXT PRIMARY KEY, value TEXT NOT NULL) WITHOUT ROWID`, 0},
		{`INSERT INTO _pqlite_meta VALUES ('applied_index', '77')`, 77},
		{`CREATE TABLE _pqlite_applied (k INTEGER PRIMARY KEY CHECK (k = 0), applied INTEGER NOT NULL)`, 77},
		{`INSERT INTO _pqlite_applied VALUES (0, 78)`, 78},
		{`CREATE TABLE _pqlite_changes (idx INTEGER PRIMARY KEY, change BLOB NOT NULL)`, 78},
		{`INSERT INTO _pqlite_changes VALUES (78, x'00'), (79, x'00'), (80, x'00')`, 80},
		{recordNewest, 80},
		{`DELETE FROM _pqlite_changes`, 80},
		{recordNewest, 80},
		{`INSERT INTO _pqlite_changes VALUES (3, x'00')`, 80},
		{recordNewest, 80},
	} {
		if _, err := plain.Exec(step.stmt); err != nil {
			t.Fatal(err)
		}
		if idx, err := CopiedIndex(ctx, plainPath); err != nil || idx != step.want {
			t.Fatalf("after %s: index %d, %v; want %d", step.stmt, idx, err, step.want)
		}
	}
}

// The uploader asks for a base when the segments after the newest base pass s3BaseEvery bytes: never without a way to
// read the newest base, with the base index it reads, and not once a base covers the segments. The test runs in a
// process of its own.
func TestS3StreamRequestsBase(t *testing.T) {
	if inPQLiteChild(t) {
		return
	}
	ctx := context.Background()
	old := s3BaseEvery
	s3BaseEvery = 10
	t.Cleanup(func() { s3BaseEvery = old })
	s := streamS3(t, t.TempDir(), time.Hour, backup.DirObjects(t.TempDir()))
	var mu sync.Mutex // the first pass of the uploader runs on its own and may ask too
	var asked []string
	s.OnNeedBase(func(reason, history string, index uint64) {
		mu.Lock()
		asked = append(asked, fmt.Sprintf("%s %d", reason, index))
		mu.Unlock()
	})
	c := streamConnect(t, s)
	pgExec(t, c, `CREATE TABLE t (id int PRIMARY KEY)`, `INSERT INTO t VALUES (1)`)

	upload := func(what string) {
		t.Helper()
		if err := s.s3Pass(ctx); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	upload("with no way to read the base")
	if len(asked) != 1 || asked[0] != "start 0" { // the first base of the history, asked for without a look
		t.Fatalf("asked %v without a way to read the newest base, want only [start 0]", asked)
	}
	var base uint64
	s.SetBaseIndex(func(context.Context, string) (uint64, bool, error) { return base, base > 0, nil })
	upload("with no base")
	if len(asked) != 2 || asked[1] != "size 0" {
		t.Fatalf("asked %v with no base, want [start 0 size 0]", asked)
	}
	base = s.applied.Load() // a base that holds every segment so far
	upload("with a base over the segments")
	if len(asked) != 2 {
		t.Fatalf("asked %v after a base covers the segments, want no new request", asked)
	}
	pgExec(t, c, `INSERT INTO t VALUES (2)`)
	upload("with a segment after the base")
	if len(asked) != 3 || asked[2] != fmt.Sprintf("size %d", base) {
		t.Fatalf("asked %v after a segment past the base, want a second request naming base %d", asked, base)
	}
}

// PruneSegments deletes, in each history that a retained base belongs to, the segments that end at or before the index
// of the oldest such base, minute and hour ones alike; the segments of a history with no retained base, except the
// current history; and nothing else: not another database, not a base, not the flat segments of the time before
// histories.
func TestPruneSegments(t *testing.T) {
	ctx := context.Background()
	store := backup.DirObjects(t.TempDir())
	seg := func(db, h string, first, last int, hour bool) string {
		ext := ".seg"
		if hour {
			ext = ".h.seg"
		}
		return fmt.Sprintf("log/%s/%s/%020d-%020d%s", db, h, first, last, ext)
	}
	keys := []string{
		seg("pg", "cur", 1, 4, false),               // 0: current history, no base kept: stays
		seg("pg", "kept", 1, 4, false),              // 1: a history with a base at 9
		seg("pg", "kept", 5, 9, false),              // 2
		seg("pg", "kept", 1, 9, true),               // 3
		seg("pg", "kept", 10, 12, false),            // 4
		seg("pg", "kept", 13, 20, false),            // 5
		seg("pg", "old", 1, 4, false),               // 6: a history with no base: goes
		seg("other", "kept", 1, 4, false),           // 7: another database
		"bk-1/manifest.json",                        // 8: a base
		fmt.Sprintf("log/pg/%020d-%020d.seg", 1, 4), // 9: flat, before histories
	}
	for _, k := range keys {
		if _, err := store.PutIfAbsent(ctx, k, strings.NewReader("x"), 1); err != nil {
			t.Fatal(err)
		}
	}
	if err := pruneSegmentObjects(ctx, store, "pg", "cur", map[string]uint64{"kept": 9}); err != nil {
		t.Fatal(err)
	}
	var left []string
	for _, prefix := range []string{"log/", "bk-"} {
		list, err := store.List(ctx, prefix)
		if err != nil {
			t.Fatal(err)
		}
		for _, o := range list {
			left = append(left, o.Key)
		}
	}
	sort.Strings(left)
	want := []string{keys[9], keys[0], keys[4], keys[5], keys[7], keys[8]}
	sort.Strings(want)
	if strings.Join(left, " ") != strings.Join(want, " ") {
		t.Fatalf("left %v, want %v", left, want)
	}
}

// testClock is a clock that a test moves.
type testClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *testClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func withClock(c *testClock) func(*Config) { return func(cfg *Config) { cfg.S3Stream.Now = c.Now } }

// hourSegments is the .h.seg objects of the store, and minuteSegments the others.
func segmentsOf(t *testing.T, store backup.Objects, hour bool) []segmentObject {
	t.Helper()
	list, err := store.List(context.Background(), "log/pg/")
	if err != nil {
		t.Fatal(err)
	}
	var out []segmentObject
	for _, i := range list {
		if o, ok := parseSegmentKey(i.Key); ok && o.Hour == hour {
			o.Size = i.Size
			out = append(out, o)
		}
	}
	return out
}

// logHours groups the indexes of the log rows by the UTC hour of their commit time, in order.
func logHours(t *testing.T, s *StreamNode) [][2]uint64 {
	t.Helper()
	rows, err := s.DB().Query(`SELECT idx, change FROM _pqlite_changes ORDER BY idx`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out [][2]uint64
	var hour time.Time
	for rows.Next() {
		var idx uint64
		var data []byte
		if err := rows.Scan(&idx, &data); err != nil {
			t.Fatal(err)
		}
		_, at, err := wire.Header(data)
		if err != nil {
			t.Fatal(err)
		}
		if h := at.UTC().Truncate(time.Hour); len(out) == 0 || !h.Equal(hour) {
			out, hour = append(out, [2]uint64{idx, idx}), h
		} else {
			out[len(out)-1][1] = idx
		}
	}
	return out
}

// The hour segment of an hour that has passed holds that hour's rows, and appears only then; the slot s3-hour moves
// past them so that prune frees the table; the minute segments it covers go 30 minutes later and no sooner. The test
// runs in a process of its own.
func TestS3StreamHourlyMerge(t *testing.T) {
	if inPQLiteChild(t) {
		return
	}
	ctx := context.Background()
	clock := &testClock{t: time.Now().UTC()}
	store := backup.DirObjects(t.TempDir())
	s := streamS3(t, t.TempDir(), time.Hour, store, withClock(clock))
	c := streamConnect(t, s)
	pgExec(t, c, `CREATE TABLE t (id int PRIMARY KEY)`)
	for i := 0; i < 3; i++ {
		pgExec(t, c, fmt.Sprintf(`INSERT INTO t VALUES (%d)`, i))
		if err := s.s3Upload(ctx); err != nil { // a segment per change
			t.Fatal(err)
		}
	}
	minute := segmentsOf(t, store, false)
	if len(minute) != 3 {
		t.Fatalf("%d minute segments, want 3", len(minute))
	}
	hours := logHours(t, s)
	if err := s.s3Merge(ctx); err != nil {
		t.Fatal(err)
	}
	if n := len(segmentsOf(t, store, true)); n != 0 {
		t.Fatalf("%d hour segments before the hour has passed", n)
	}

	clock.Advance(2 * time.Hour)
	if err := s.s3Merge(ctx); err != nil {
		t.Fatal(err)
	}
	got := segmentsOf(t, store, true)
	if len(got) != len(hours) {
		t.Fatalf("%d hour segments for the hours %v", len(got), hours)
	}
	for i, h := range hours {
		if got[i].First != h[0] || got[i].Last != h[1] {
			t.Fatalf("hour segment %d..%d, want %d..%d", got[i].First, got[i].Last, h[0], h[1])
		}
		seg, err := readSegment(store, got[i].Key)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range seg.Entries {
			var data []byte
			if err := s.DB().QueryRow(`SELECT change FROM _pqlite_changes WHERE idx = ?`, e.Index).Scan(&data); err != nil || !bytes.Equal(data, e.Data) {
				t.Fatalf("entry %d of the hour segment is not the log row: %v", e.Index, err)
			}
		}
	}
	if acked, _ := s.slotAcked(s3HourSlot); acked != s.applied.Load() {
		t.Fatalf("the slot s3-hour is at %d, want %d", acked, s.applied.Load())
	}
	if n := len(segmentsOf(t, store, false)); n != 3 {
		t.Fatalf("%d minute segments right after the merge, want all 3 for 30 minutes", n)
	}
	clock.Advance(29 * time.Minute)
	if err := s.s3Merge(ctx); err != nil {
		t.Fatal(err)
	}
	if n := len(segmentsOf(t, store, false)); n != 3 {
		t.Fatalf("%d minute segments after 29 minutes, want 3", n)
	}
	clock.Advance(2 * time.Minute)
	if err := s.s3Merge(ctx); err != nil {
		t.Fatal(err)
	}
	if n := len(segmentsOf(t, store, false)); n != 0 {
		t.Fatalf("%d minute segments after 31 minutes, want none", n)
	}
	if n := len(segmentsOf(t, store, true)); n != len(hours) {
		t.Fatalf("%d hour segments left, want %d", n, len(hours))
	}
	if err := s.prune(ctx); err != nil {
		t.Fatal(err)
	}
	if n := len(logIndexes(t, s)); n != 0 {
		t.Fatalf("%d rows in the log after both slots passed them", n)
	}
	// A second merge puts nothing new.
	if err := s.s3Merge(ctx); err != nil || len(segmentsOf(t, store, true)) != len(hours) {
		t.Fatalf("second merge: %v, %d hour segments", err, len(segmentsOf(t, store, true)))
	}
}

// A node that was stopped in an hour and starts in a later one merges that hour at once, from the rows that the slot
// s3-hour held, and then deletes its minute segments 30 minutes on. The test runs in a process of its own.
func TestS3StreamMergeAfterRestart(t *testing.T) {
	if inPQLiteChild(t) {
		return
	}
	clock := &testClock{t: time.Now().UTC()}
	store := backup.DirObjects(t.TempDir())
	dir := t.TempDir()
	s := streamS3(t, dir, 20*time.Millisecond, store, withClock(clock))
	c := streamConnect(t, s)
	pgExec(t, c, `CREATE TABLE t (id int PRIMARY KEY)`, `INSERT INTO t VALUES (1)`, `INSERT INTO t VALUES (2)`)
	applied := s.applied.Load()
	waitFor(t, "the minute segments", 10*time.Second, func() bool { return s.Status().S3UploadedIndex == applied })
	hours := logHours(t, s)
	s.Close()
	if n := len(segmentsOf(t, store, true)); n != 0 {
		t.Fatalf("%d hour segments before the restart", n)
	}

	clock.Advance(3 * time.Hour)
	s = streamS3(t, dir, 20*time.Millisecond, store, withClock(clock))
	waitFor(t, "the hour segments after the restart", 10*time.Second, func() bool { return len(segmentsOf(t, store, true)) == len(hours) })
	if n := len(segmentsOf(t, store, false)); n == 0 {
		t.Fatal("the minute segments went at once, not 30 minutes later")
	}
	clock.Advance(31 * time.Minute)
	waitFor(t, "the deletion of the minute segments", 10*time.Second, func() bool { return len(segmentsOf(t, store, false)) == 0 })
	if got := segmentsOf(t, store, true); got[0].First != hours[0][0] || got[len(got)-1].Last != applied {
		t.Fatalf("hour segments %+v, want them to cover %d..%d", got, hours[0][0], applied)
	}
}

// writingStore commits one row through c before each put, as steady writes do between two round trips to the store.
type writingStore struct {
	backup.Objects
	t     *testing.T
	c     *pgx.Conn
	mu    sync.Mutex
	puts  int
	limit int // writes stop after this many puts, so that a pass that never ends does end in the test
}

func (w *writingStore) PutIfAbsent(ctx context.Context, key string, r io.ReadSeeker, size int64) (bool, error) {
	w.mu.Lock()
	w.puts++
	write := w.puts <= w.limit
	n := w.puts
	w.mu.Unlock()
	if write {
		if _, err := w.c.Exec(ctx, fmt.Sprintf(`INSERT INTO t VALUES (%d)`, n)); err != nil {
			w.t.Error(err)
		}
	}
	return w.Objects.PutIfAbsent(ctx, key, r, size)
}

func (w *writingStore) putCount() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.puts
}

// A pass of the uploader ends once it has put the rows that were there when it read them, even when writes land
// during each put: it does not follow the writes with one tiny segment per round trip, so that the check for a new
// base and the hourly merge run. The test runs in a process of its own.
func TestS3StreamPassEndsUnderSteadyWrites(t *testing.T) {
	if inPQLiteChild(t) {
		return
	}
	store := &writingStore{Objects: backup.DirObjects(t.TempDir()), t: t, limit: 40}
	s := streamS3(t, t.TempDir(), time.Hour, store)
	c := streamConnect(t, s)
	store.c = c
	pgExec(t, c, `CREATE TABLE t (id int PRIMARY KEY)`, `INSERT INTO t VALUES (0)`)
	if err := s.s3Upload(context.Background()); err != nil {
		t.Fatal(err)
	}
	if n := store.putCount(); n > 2 {
		t.Fatalf("one pass made %d puts under steady writes, want at most 2", n)
	}
}

// The slots s3 and s3-hour hold the log for the uploader and the hourly merge; they are not replicas: the lag metric
// does not count them, Status lists none, and a cap that drops them is not logged as a cut-off replica. The test runs
// in a process of its own.
func TestS3SlotsAreNotReplicas(t *testing.T) {
	if inPQLiteChild(t) {
		return
	}
	var logs syncBuffer
	s := streamS3(t, t.TempDir(), time.Hour, backup.DirObjects(t.TempDir()), func(c *Config) {
		c.ClusterKeys, c.Listen = [][]byte{make([]byte, 32)}, freePort(t)
		c.ReplicationMaxLog = 1
		c.Logger = slog.New(slog.NewTextHandler(&logs, nil))
	})
	c := streamConnect(t, s)
	pgExec(t, c, `CREATE TABLE t (id int PRIMARY KEY)`, `INSERT INTO t VALUES (1)`)
	if _, ok := s.slotAcked(s3Slot); !ok {
		t.Fatal("no slot s3")
	}
	if lag := s.lagEntries(); lag != 0 {
		t.Fatalf("replication lag %d with only the slots of the uploader", lag)
	}
	if _, body := streamAdminGet(t, s.HealthHandler(), "/metrics"); !strings.Contains(body, "pqlite_replication_lag_entries 0\n") {
		t.Fatalf("/metrics has a replication lag other than 0:\n%s", body)
	}
	if r := s.Status().Replicas; len(r) != 0 {
		t.Fatalf("Status lists replicas %+v, want none", r)
	}
	if err := s.prune(context.Background()); err != nil { // the cap of 1 byte drops both slots
		t.Fatal(err)
	}
	if _, ok := s.slotAcked(s3Slot); ok {
		t.Fatal("the cap did not drop the slot s3")
	}
	if strings.Contains(logs.String(), "cut off") {
		t.Fatalf("the cap logged a cut-off replica for an internal slot:\n%s", logs.String())
	}
}

// A step of a pass that fails on every pass does not stop the steps after it: with a base check that fails, the hours
// are still merged; with an hour that cannot be put (a segment with other rows is at its key), the minute segments of
// an earlier hour are still deleted and the base is still asked for. The test runs in a process of its own.
func TestS3PassStepsAreIndependent(t *testing.T) {
	if inPQLiteChild(t) {
		return
	}
	ctx := context.Background()
	old := s3BaseEvery
	s3BaseEvery = 1
	t.Cleanup(func() { s3BaseEvery = old })
	clock := &testClock{t: time.Now().UTC()}
	store := backup.DirObjects(t.TempDir())
	s := streamS3(t, t.TempDir(), time.Hour, store, withClock(clock))
	c := streamConnect(t, s)
	pgExec(t, c, `CREATE TABLE t (id int PRIMARY KEY)`)
	for i := 0; i < 3; i++ {
		pgExec(t, c, fmt.Sprintf(`INSERT INTO t VALUES (%d)`, i))
		if err := s.s3Upload(ctx); err != nil { // a segment per change
			t.Fatal(err)
		}
	}
	clock.Advance(2 * time.Hour)

	s.SetBaseIndex(func(context.Context, string) (uint64, bool, error) {
		return 0, false, errors.New("the catalog does not list")
	})
	if err := s.s3Pass(ctx); err == nil || !strings.Contains(err.Error(), "catalog") {
		t.Fatalf("pass with a failing base check: %v, want its error", err)
	}
	hours := segmentsOf(t, store, true)
	if len(hours) == 0 {
		t.Fatal("no hour was merged after the base check failed")
	}

	// The hour segment at the key of the next hour holds other rows; the minute segments of the hour merged above are
	// due for deletion.
	pgExec(t, c, `INSERT INTO t VALUES (10)`)
	clock.Advance(2 * time.Hour)
	rows, err := logRows(s, s.applied.Load()-1)
	if err != nil || len(rows) != 1 {
		t.Fatalf("%d rows, %v", len(rows), err)
	}
	other := []segmentEntry{{Index: rows[0].Index, At: rows[0].At, Kind: rows[0].Kind, Data: append([]byte("x"), rows[0].Data...)}}
	enc, err := encodeSegment(segmentHeader{ClusterID: "x", Database: "pg", First: rows[0].Index, Last: rows[0].Index}, other)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.PutIfAbsent(ctx, s.segmentKey(rows[0].Index, rows[0].Index, true), bytes.NewReader(enc), int64(len(enc))); err != nil {
		t.Fatal(err)
	}
	var asked []string
	s.OnNeedBase(func(reason, history string, index uint64) { asked = append(asked, fmt.Sprintf("%s %d", reason, index)) })
	s.SetBaseIndex(func(context.Context, string) (uint64, bool, error) { return 0, false, nil })
	clock.Advance(time.Hour)
	if err := s.s3Pass(ctx); err == nil || !strings.Contains(err.Error(), "differs") {
		t.Fatalf("pass over a differing hour segment: %v, want its error", err)
	}
	if len(asked) == 0 {
		t.Fatal("no base was asked for after the merge failed")
	}
	if n := len(segmentsOf(t, store, false)); n > 1 {
		t.Fatalf("%d minute segments left, want the ones that an hour segment covers deleted", n)
	}
}

// The bytes of segments since a base count each index range once: an hour segment and the minute segments it covers
// are one range, and a segment found at its key when the uploader puts it (a run that put it and did not move the slot)
// is not added again. The test runs in a process of its own.
func TestS3StreamSizeCountsRangesOnce(t *testing.T) {
	if inPQLiteChild(t) {
		return
	}
	ctx := context.Background()
	store := backup.DirObjects(t.TempDir())
	s := streamS3(t, t.TempDir(), time.Hour, store)
	for _, k := range []struct {
		first, last uint64
		hour        bool
		size        int
	}{{1, 4, false, 10}, {5, 9, false, 10}, {1, 9, true, 15}, {10, 12, false, 7}} {
		if _, err := store.PutIfAbsent(ctx, s.segmentKey(k.first, k.last, k.hour), bytes.NewReader(make([]byte, k.size)), int64(k.size)); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.s3Resume(ctx); err != nil {
		t.Fatal(err)
	}
	if s.sinceBase != 22 { // the hour segment 1..9 and the minute segment 10..12
		t.Fatalf("%d bytes since no base after the resume, want 22: the hour segment and the segment after it", s.sinceBase)
	}
	s.SetBaseIndex(func(context.Context, string) (uint64, bool, error) { return 4, true, nil })
	s.sinceBase = 1 << 40
	old := s3BaseEvery
	s3BaseEvery = 1
	t.Cleanup(func() { s3BaseEvery = old })
	if err := s.checkBaseDue(ctx); err != nil {
		t.Fatal(err)
	}
	if s.sinceBase != 22 { // a restore from base 4 reads the hour segment 1..9, which reaches furthest, and 10..12
		t.Fatalf("%d bytes since base 4, want 22", s.sinceBase)
	}

	// The slot is behind a segment that is already stored: the pass finds it and moves on without counting it again.
	c := streamConnect(t, s)
	pgExec(t, c, `CREATE TABLE t (id int PRIMARY KEY)`)
	rows, err := logRows(s, 0)
	if err != nil || len(rows) != 1 {
		t.Fatalf("%d rows, %v", len(rows), err)
	}
	enc, err := encodeSegment(segmentHeader{ClusterID: "x", Database: "pg", First: 1, Last: 1}, rows)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.PutIfAbsent(ctx, s.segmentKey(1, 1, false), bytes.NewReader(enc), int64(len(enc))); err != nil {
		t.Fatal(err)
	}
	s.resetSlot(s3Slot, 0)
	before := s.sinceBase
	if _, err := s.uploadSegment(ctx); err != nil {
		t.Fatal(err)
	}
	if s.sinceBase != before {
		t.Fatalf("the size grew from %d to %d for a segment that was already counted", before, s.sinceBase)
	}
}

// A restart after the cap dropped the slot s3 (before the uploader noticed) puts the slot back where the log starts,
// not at the applied index: the rows the log still holds are uploaded and none is skipped, and the segments in S3 that
// end below the slot are reported as a gap. The test runs in a process of its own.
func TestS3StreamRestartAfterSlotDropped(t *testing.T) {
	if inPQLiteChild(t) {
		return
	}
	ctx := context.Background()
	store := &failingStore{Objects: backup.DirObjects(t.TempDir())}
	dir := t.TempDir()
	s := streamS3(t, dir, time.Hour, store)
	c := streamConnect(t, s)
	pgExec(t, c, `CREATE TABLE t (id int PRIMARY KEY)`, `INSERT INTO t VALUES (1)`)
	if err := s.s3Upload(ctx); err != nil { // the segment 1..2
		t.Fatal(err)
	}
	pgExec(t, c, `INSERT INTO t VALUES (2)`, `INSERT INTO t VALUES (3)`, `INSERT INTO t VALUES (4)`)
	var keep int64 // the bytes of the last two rows: the cap that leaves rows 4 and 5
	if err := s.DB().QueryRow(`SELECT sum(length(change)) FROM _pqlite_changes WHERE idx >= 4`).Scan(&keep); err != nil {
		t.Fatal(err)
	}
	s.cfg.ReplicationMaxLog = keep
	if err := s.prune(ctx); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.slotAcked(s3Slot); ok {
		t.Fatal("the cap did not drop the slot s3")
	}
	if got := fmt.Sprint(logIndexes(t, s)); got != "[4 5]" {
		t.Fatalf("log %s after the cap, want [4 5]", got)
	}
	s.Close()

	store.setFail(true) // the first pass of the new run cannot move the slot
	s = streamS3(t, dir, time.Hour, store)
	if acked, ok := s.slotAcked(s3Slot); !ok || acked != 3 {
		t.Fatalf("the slot s3 is at %d (%v) after the restart, want 3: the log starts at row 4", acked, ok)
	}
	var asked []string
	s.OnNeedBase(func(reason, history string, index uint64) { asked = append(asked, fmt.Sprintf("%s %d", reason, index)) })
	if err := s.s3Resume(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.checkBaseDue(ctx); err != nil {
		t.Fatal(err)
	}
	if len(asked) == 0 || asked[len(asked)-1] != "gap 3" { // the first pass of the run may have asked too
		t.Fatalf("asked %v, want gap 3: the segments end at 2 and the slot is at 3", asked)
	}
	store.setFail(false)
	if err := s.s3Upload(ctx); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, o := range segmentsOf(t, store.Objects, false) {
		got = append(got, fmt.Sprintf("%d-%d", o.First, o.Last))
	}
	if fmt.Sprint(got) != "[1-2 4-5]" {
		t.Fatalf("the store holds the segments %v, want [1-2 4-5]", got)
	}
}

// logRows are the change log rows after pos as segment entries.
func logRows(s *StreamNode, pos uint64) (out []segmentEntry, err error) {
	rows, err := s.DB().Query(`SELECT idx, change FROM _pqlite_changes WHERE idx > ? ORDER BY idx`, int64(pos))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var e segmentEntry
		if err := rows.Scan(&e.Index, &e.Data); err != nil {
			return nil, err
		}
		if e.Kind, e.At, err = wire.Header(e.Data); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// readSegment is the segment at key.
func readSegment(store backup.Objects, key string) (segment, error) {
	rc, err := store.Open(context.Background(), key)
	if err != nil {
		return segment{}, err
	}
	defer rc.Close()
	data, err := io.ReadAll(rc)
	if err != nil {
		return segment{}, err
	}
	return decodeSegment(data)
}

// More rows than s3SegmentLimit go up at once as several segments, each within the limit, and a row over the limit goes
// alone. The test runs in a process of its own.
func TestS3StreamSegmentLimit(t *testing.T) {
	if inPQLiteChild(t) {
		return
	}
	s3SegmentLimit = 10 << 10
	store := backup.DirObjects(t.TempDir())
	s := streamS3(t, t.TempDir(), time.Hour, store)
	c := streamConnect(t, s)
	pgExec(t, c, `CREATE TABLE t (id int PRIMARY KEY, v text)`)
	for i, n := range []int{4000, 4000, 4000, 20000, 100} {
		pgExec(t, c, fmt.Sprintf(`INSERT INTO t VALUES (%d, repeat('x', %d))`, i, n))
	}
	if err := s.s3Upload(context.Background()); err != nil {
		t.Fatal(err)
	}
	segs := readStoredSegments(t, store)
	if len(segs) < 3 || segs[len(segs)-1].Last != s.applied.Load() {
		t.Fatalf("%d segments up to %d, want 3 at least up to %d", len(segs), segs[len(segs)-1].Last, s.applied.Load())
	}
	for i, seg := range segs {
		n := 0
		for _, e := range seg.Entries {
			n += len(e.Data)
		}
		if n > int(s3SegmentLimit) && len(seg.Entries) > 1 {
			t.Fatalf("segment %d..%d has %d bytes of rows", seg.First, seg.Last, n)
		}
		if i > 0 && seg.First != segs[i-1].Last+1 {
			t.Fatalf("segment %d..%d follows %d", seg.First, seg.Last, segs[i-1].Last)
		}
	}
}

// The start logs how much of a segment stays in memory, which follows pqlite.memory_limit. The test runs in a process
// of its own.
func TestS3StreamLogsMemory(t *testing.T) {
	if inPQLiteChild(t) {
		return
	}
	for limit, want := range map[string]string{"128MB": "segment_memory=4194304 memory_limit=134217728", "256MB": "segment_memory=8388608 memory_limit=268435456"} {
		var b bytes.Buffer
		s := streamS3(t, t.TempDir(), time.Hour, backup.DirObjects(t.TempDir()), func(c *Config) {
			c.Logger = slog.New(slog.NewTextHandler(&b, nil))
			c.PQLiteSettings = map[string]string{"pqlite.memory_limit": limit}
		})
		s.Close()
		if !strings.Contains(b.String(), want) {
			t.Fatalf("memory_limit %s: the log has no %q:\n%s", limit, want, b.String())
		}
	}
}

// peakMemory is the most resident memory that this process has had, in MiB.
func peakMemory(t *testing.T) int {
	t.Helper()
	b, err := os.ReadFile("/proc/self/status")
	if err != nil {
		t.Skip("no /proc on this system")
	}
	_, after, _ := strings.Cut(string(b), "VmHWM:")
	var kb int
	if _, err := fmt.Sscan(after, &kb); err != nil {
		t.Fatal(err)
	}
	return kb >> 10
}

// The upload, the hourly merge and the restore of 200 MiB of changes take the memory of a few rows, not of the
// changes, and the restored rows are the ones written. The test runs in a process of its own.
func TestS3StreamMemory(t *testing.T) {
	if inPQLiteChild(t) {
		return
	}
	ctx := context.Background()
	const count, size = 50, 4 << 20
	clock := &testClock{t: time.Now().UTC()}
	r := newRestoreRig(t, withClock(clock))
	r.exec(`CREATE TABLE b (id int PRIMARY KEY, v bytea)`)
	r.base()
	c := streamConnect(t, r.s)
	rnd := rand.New(rand.NewSource(1))
	data := make([]byte, size)
	for i := range count {
		rnd.Read(data)
		if _, err := c.Exec(ctx, `INSERT INTO b VALUES ($1, $2)`, i, data); err != nil {
			t.Fatal(err)
		}
	}
	before := peakMemory(t)
	step := func(name string, err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		peak := peakMemory(t)
		t.Logf("%s: peak %d MiB, %d before the first step", name, peak, before)
		if peak > before+100 {
			t.Fatalf("%s: the peak memory went from %d to %d MiB for %d MiB of changes", name, before, peak, count*size>>20)
		}
	}
	step("upload", r.s.s3Upload(ctx))
	clock.Advance(2 * time.Hour)
	step("merge", r.s.s3Merge(ctx))
	if n := len(segmentsOf(t, r.store, true)); n == 0 {
		t.Fatal("no hour segment")
	}
	dir := t.TempDir()
	res, err := Restore(ctx, r.options(dir))
	step("restore", err)
	if res.Index != r.s.applied.Load() {
		t.Fatalf("restored to %d, want %d", res.Index, r.s.applied.Load())
	}
	db, err := sql.Open("sqlite", nodeutil.SQLiteDSN(filepath.Join(dir, "pqlite.db"), "mode=ro"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var oid int
	if err := c.QueryRow(ctx, `SELECT 'b'::regclass::oid::int`).Scan(&oid); err != nil {
		t.Fatal(err)
	}
	all := fmt.Sprintf(`SELECT c1, c2 FROM t%d ORDER BY 1`, oid)
	if got, want := rowsSum(t, db, all), rowsSum(t, r.s.DB(), all); got != want {
		t.Fatalf("the restored rows %s are not the ones written, %s", got, want)
	}
}

// rowsSum is the number and the SHA-256 of the rows of an (integer, blob) query.
func rowsSum(t *testing.T, db *sql.DB, query string) string {
	t.Helper()
	rows, err := db.Query(query)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	h, n := sha256.New(), 0
	for ; rows.Next(); n++ {
		var id int64
		var v sql.RawBytes
		if err := rows.Scan(&id, &v); err != nil {
			t.Fatal(err)
		}
		fmt.Fprint(h, id, len(v))
		h.Write(v)
	}
	if err := rows.Err(); err != nil || n == 0 {
		t.Fatalf("%d rows, %v", n, err)
	}
	return fmt.Sprintf("%d %x", n, h.Sum(nil))
}
