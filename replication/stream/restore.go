package stream

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	pqserver "github.com/LeanFoundry/pqlite/server"

	"github.com/LeanFoundry/pqlite/internal/repl/backup"
	"github.com/LeanFoundry/pqlite/internal/repl/nodeutil"
	"github.com/LeanFoundry/pqlite/internal/repl/wire"
	"github.com/LeanFoundry/pqlite/replication/backups"
	"github.com/LeanFoundry/pqlite/replication/engine"
	"github.com/LeanFoundry/pqlite/replication/engine/pqlite"
)

// restoreBatch is how many changes of a restore go in one transaction.
const restoreBatch = 1000

// RestoreOptions says what Restore builds and from what.
type RestoreOptions struct {
	Archive  *backups.BackupArchive // the bases: standalone backups at the root of the target
	Objects  backup.Objects         // the segments, under log/<Database>/<history>/
	Database string                 // the name of the database, as in Config.Database
	Dir      string                 // the data directory to build; it must not hold the database yet
	// Index and Time bound the result. Index, when not 0, is the last change that is applied; Time, when not zero, is
	// the last commit time that is applied. With neither, Restore goes to the end of the segments.
	Index uint64
	Time  time.Time
}

// RestoreResult is what Restore built.
type RestoreResult struct {
	BackupID  string    // the base
	BaseIndex uint64    // the index the base holds
	Index     uint64    // the index of the database in Dir
	At        time.Time // the commit time of the last change applied, zero if none
	Segments  int       // segments read
	History   string    // the history of the base, whose segments were used; empty when the base has none
	Note      string    // what the caller should be told: the base was restored alone because it has no history
}

// Restore builds the database in o.Dir: the newest base that is not after the bound, then the changes of the segments
// of the base's history after it, applied as a replica applies them. A base with no history (taken before the change
// log started on its database) gets no segments: the result is the base alone, and Note says so; an Index past the
// base is then an error. The history of Dir is reset, so that a node that starts on it makes a new one. A hole in the segments after the base is an error, and so is an Index
// that the segments do not reach. Dir then opens as a node's data directory.
func Restore(ctx context.Context, o RestoreOptions) (RestoreResult, error) {
	var res RestoreResult
	// RestoreFile checks the base with SQLite before pqlite opens it, and pqlite must set SQLite up first.
	if err := pqserver.InitProcess(""); err != nil {
		return res, err
	}
	catalog, err := o.Archive.Catalog(ctx)
	if err != nil {
		return res, err
	}
	base, ok := chooseBase(catalog, o.Index, o.Time)
	if !ok {
		return res, fmt.Errorf("stream: no base of %d backups is at or before the point to restore to", len(catalog))
	}
	if err := os.MkdirAll(o.Dir, 0o700); err != nil {
		return res, err
	}
	dbPath := filepath.Join(o.Dir, pqserver.DBFile)
	if err := o.Archive.RestoreFile(ctx, base.BackupID, dbPath, nil); err != nil {
		return res, err
	}
	res.BackupID, res.BaseIndex, res.Index = base.BackupID, base.AppliedIndex, base.AppliedIndex
	if res.History, err = CopiedHistory(ctx, dbPath); err != nil {
		return res, err
	}
	if res.History == "" {
		if o.Index > res.BaseIndex {
			return res, fmt.Errorf("stream: backup %s has no change log history (it was taken before the log started on its database), so no segment applies to it: restore it alone with --index %d", base.BackupID, res.BaseIndex)
		}
		res.Note = fmt.Sprintf("backup %s has no change log history (it was taken before the log started on its database): restored the base alone, with no segments", base.BackupID)
		return res, clearLog(ctx, dbPath)
	}
	segs, err := listSegmentObjects(ctx, o.Objects, o.Database, res.History)
	if err != nil {
		return res, err
	}
	if !needsSegments(segs, res.Index, o) {
		return res, clearLog(ctx, dbPath)
	}
	st, err := pqlite.New(pqserver.Config{}).Open(ctx, engine.OpenOptions{Dir: o.Dir, Name: o.Database})
	if err != nil {
		return res, fmt.Errorf("stream: open the restored base: %w", err)
	}
	store := st.(*pqlite.Store)
	err = applySegments(ctx, store, segs, o, &res)
	if cerr := store.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = clearLog(ctx, dbPath)
	}
	return res, err
}

// clearLog empties the change log and the slots in the database file at path and removes its stream id. They belong to
// the node that took the base: its rows stop at the index of the base, its slots point into its own history, and the
// changes that Restore applied are not in the log. A node that starts on the restored directory starts its log, and its
// upload, at the index of the database, under a new stream id, so that its segments are a history of their own and
// never mix with the segments that this base was restored from.
func clearLog(ctx context.Context, path string) error {
	db, err := sql.Open("sqlite", nodeutil.SQLiteDSN(path, "_pragma=busy_timeout(5000)"))
	if err != nil {
		return err
	}
	defer db.Close()
	for _, q := range []string{recordNewest, `DELETE FROM _pqlite_changes`, `DELETE FROM _pqlite_slots`, `DELETE FROM _pqlite_stream`} {
		if _, err := db.ExecContext(ctx, q); err != nil && !strings.Contains(err.Error(), "no such table") {
			return err
		}
	}
	return nil
}

// chooseBase is the base with the highest index among those taken at or before the time and holding at most the index.
func chooseBase(catalog []backups.Manifest, index uint64, at time.Time) (backups.Manifest, bool) {
	var best backups.Manifest
	found := false
	for _, m := range catalog {
		taken := m.CapturedAt
		if taken.IsZero() {
			taken = m.CreatedAt
		}
		if index > 0 && m.AppliedIndex > index || !at.IsZero() && taken.After(at) {
			continue
		}
		if !found || m.AppliedIndex > best.AppliedIndex || m.AppliedIndex == best.AppliedIndex && taken.After(best.CapturedAt) {
			best, found = m, true
		}
	}
	return best, found
}

// needsSegments says whether anything is left to apply after index.
func needsSegments(segs []segmentObject, index uint64, o RestoreOptions) bool {
	if o.Index > 0 && index >= o.Index {
		return false
	}
	for _, g := range segs {
		if g.Last > index {
			return true
		}
	}
	return false
}

// applySegments applies the changes after the store's index, from the segments in order, until a bound or the end.
func applySegments(ctx context.Context, store *pqlite.Store, segs []segmentObject, o RestoreOptions, res *RestoreResult) error {
	if got := store.Applied(); got != res.BaseIndex {
		return fmt.Errorf("stream: backup %s says it holds index %d, its database holds %d", res.BackupID, res.BaseIndex, got)
	}
	sort.Slice(segs, func(i, j int) bool { return segs[i].First < segs[j].First })
	applied := res.BaseIndex
	for o.Index == 0 || applied < o.Index {
		g, ok := segmentAfter(segs, applied)
		if !ok {
			for _, later := range segs {
				if later.First > applied+1 && applied == res.BaseIndex {
					return fmt.Errorf("stream: the point to restore to is older than the segments that are kept: the base %s holds index %d and the first segment after it starts at %d; restore the base alone with --index %d, or a point after index %d",
						res.BackupID, applied, later.First, applied, later.First)
				}
				if later.First > applied+1 {
					return fmt.Errorf("stream: the segments have a gap after index %d: the next one starts at %d; restore a base from after the gap", applied, later.First)
				}
			}
			if o.Index > 0 {
				return fmt.Errorf("stream: the segments end at index %d, before %d", applied, o.Index)
			}
			return nil
		}
		stopped, err := applySegment(ctx, store, g.Key, &applied, o, res)
		if err != nil || stopped {
			return err
		}
	}
	return nil
}

// segmentAfter is the segment that holds index+1, the one that reaches furthest if more than one does, and an hour
// segment if two reach as far.
func segmentAfter(segs []segmentObject, index uint64) (segmentObject, bool) {
	var best segmentObject
	found := false
	for _, g := range segs {
		if g.First <= index+1 && g.Last > index && (!found || g.Last > best.Last || g.Last == best.Last && g.Hour && !best.Hour) {
			best, found = g, true
		}
	}
	return best, found
}

// applySegment applies the entries of the segment key after *applied. It copies the segment and checks all of it before
// it applies the first entry, and holds one entry in memory at a time.
func applySegment(ctx context.Context, store *pqlite.Store, key string, applied *uint64, o RestoreOptions, res *RestoreResult) (stopped bool, err error) {
	sp := &spool{dir: o.Dir, limit: spoolMemory(store.Server().Setting("pqlite.memory_limit") << 10)}
	defer sp.close()
	rc, err := o.Objects.Open(ctx, key)
	if err != nil {
		return false, err
	}
	_, err = io.Copy(sp, rc)
	rc.Close()
	if err != nil {
		return false, err
	}
	if err := eachEntry(sp.reader(), func(segmentEntry) error { return nil }); err != nil {
		return false, fmt.Errorf("stream: %s: %w", key, err)
	}
	res.Segments++
	sr, closeSegment, err := openSegment(sp.reader())
	if err != nil {
		return false, err
	}
	defer closeSegment()
	return applyEntries(ctx, store, sr.entry, applied, o, res)
}

// eachEntry calls f with each entry of the compressed segment in r, and then checks the segment's SHA-256.
func eachEntry(r io.Reader, f func(segmentEntry) error) error {
	sr, closeSegment, err := openSegment(r)
	if err != nil {
		return err
	}
	defer closeSegment()
	for {
		e, err := sr.entry()
		if err == io.EOF {
			return nil
		}
		if err == nil {
			err = f(e)
		}
		if err != nil {
			return err
		}
	}
}

// applyEntries applies the entries that next returns, up to io.EOF, after *applied in batches and moves *applied. It
// says whether a bound stopped it.
func applyEntries(ctx context.Context, store *pqlite.Store, next func() (segmentEntry, error), applied *uint64, o RestoreOptions, res *RestoreResult) (stopped bool, err error) {
	var a engine.Apply
	var last uint64
	var lastAt time.Time
	commit := func() error {
		if a == nil {
			return nil
		}
		err := a.Commit(last)
		a = nil
		if err == nil {
			*applied, res.Index = last, last
			res.At = lastAt
		}
		return err
	}
	for {
		e, err := next()
		if err == io.EOF {
			break
		}
		if err != nil {
			if a != nil {
				a.Rollback()
			}
			return false, err
		}
		if e.Index <= *applied && a == nil {
			continue
		}
		if o.Index > 0 && e.Index > o.Index || !o.Time.IsZero() && e.At.After(o.Time) {
			stopped = true
			break
		}
		if a == nil {
			if e.Index != *applied+1 {
				return false, fmt.Errorf("stream: change %d after %d: the segments have a gap", e.Index, *applied)
			}
			if a, err = store.Begin(ctx, 0); err != nil {
				return false, err
			}
		} else if e.Index != last+1 {
			a.Rollback()
			return false, fmt.Errorf("stream: change %d after %d: the segments have a gap", e.Index, last)
		}
		w, err := wire.Decode(e.Data)
		if err == nil && w.Kind != wire.KindChange {
			err = fmt.Errorf("entry kind %d is not a change", w.Kind)
		}
		if err == nil {
			err = store.ApplyChange(ctx, a, w.Change)
		}
		if err != nil {
			a.Rollback()
			return false, fmt.Errorf("stream: applying change %d: %w", e.Index, err)
		}
		last, lastAt = e.Index, e.At
		if last-*applied >= restoreBatch {
			if err := commit(); err != nil {
				return false, err
			}
		}
	}
	return stopped, commit()
}
