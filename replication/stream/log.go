package stream

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"strings"
	"time"

	pqserver "github.com/LeanFoundry/pqlite/server"

	"github.com/LeanFoundry/pqlite/internal/repl/nodeutil"
	"github.com/LeanFoundry/pqlite/internal/repl/wire"
	"github.com/LeanFoundry/pqlite/replication/engine/pqlite"
)

// A primary with a cluster key, or that streams to S3, keeps a change log in the database file, in the transaction
// that makes each change:
//
//	_pqlite_stream  one row: the stream id (32 hex digits, new each time replication is enabled) and the role
//	_pqlite_changes idx, change: the entry of a commit, encoded as a Raft entry is
//	_pqlite_slots   node_id, acked: the highest index that a replica has applied, as the primary last wrote it
//	_pqlite_applied an index at or below the newest row of _pqlite_changes, or the applied index when that is
//	                 empty: whoever deletes rows records it first (recordNewest); a replica's applied index
//
// A primary that opens with neither a key nor the S3 stream drops the first three tables, so the next time it opens
// with one it starts a new stream and replicas copy the database again.
const streamSchema = `
CREATE TABLE IF NOT EXISTS _pqlite_stream (k INTEGER PRIMARY KEY CHECK (k = 0), id TEXT NOT NULL, role TEXT NOT NULL CHECK (role IN ('primary','replica')));
CREATE TABLE IF NOT EXISTS _pqlite_changes (idx INTEGER PRIMARY KEY, change BLOB NOT NULL);
CREATE TABLE IF NOT EXISTS _pqlite_slots (node_id TEXT PRIMARY KEY, acked INTEGER NOT NULL, seen_at INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS _pqlite_applied (k INTEGER PRIMARY KEY CHECK (k = 0), applied INTEGER NOT NULL);
`

// recordNewest keeps the index of the newest row of the log in _pqlite_applied. It runs before a delete from the log,
// which holds the applied index of a primary (pqlite.AppliedIndex): a commit does not write the index twice.
const recordNewest = `INSERT INTO _pqlite_applied (k, applied) SELECT 0, m FROM (SELECT max(idx) AS m FROM _pqlite_changes) WHERE m IS NOT NULL
	ON CONFLICT (k) DO UPDATE SET applied = excluded.applied WHERE excluded.applied > applied`

// recordIndex runs recordNewest on the closed database at path. Releases before 2026-12-22 read the applied index only
// from _pqlite_applied, so they can open the database after a clean stop.
func recordIndex(path string) error {
	db, err := sql.Open("sqlite", nodeutil.SQLiteDSN(path, "mode=rw", "_pragma=busy_timeout(5000)"))
	if err != nil {
		return err
	}
	if _, err := db.Exec(recordNewest); err != nil {
		db.Close()
		return err
	}
	return db.Close()
}

// maxChange is the most bytes of one row of _pqlite_changes: pqlite's limit on a row, 8 MiB, less the row's header.
const maxChange = 8<<20 - 16

// pruneEvery is how often the primary drops the log rows that no slot needs.
const pruneEvery = time.Second

// streamIdent is the stream id and the role of a node: what _pqlite_stream holds, which a node reads without a lock.
// A replica that has not copied the primary's database has neither, and the role is "".
type streamIdent struct{ id, role string }

// isPrimary is true for a node that takes writes: a primary, and a node with no change log.
func (s *StreamNode) isPrimary() bool { return !s.logged || s.ident.Load().role == "primary" }

// internalSlot says whether the slot id is the uploader's or the hourly merge's: they hold the log for S3 and are not
// replicas, so no replica view, metric or log counts them.
func internalSlot(id string) bool { return id == s3Slot || id == s3HourSlot }

// streamSlot is what the primary knows of one replica: the highest index it acknowledged, by name. A slot holds the
// log rows after it.
type streamSlot struct {
	acked     uint64
	seenAt    time.Time
	persisted int64 // acked as _pqlite_slots has it, -1 if it has no row
}

// openLog sets up the stream tables when the primary keeps a log, and drops them when it does not.
func (s *StreamNode) openLog(ctx context.Context) error {
	db := s.store.ReadDB()
	if !s.logged {
		var n int
		if err := db.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_schema WHERE name IN ('_pqlite_stream', '_pqlite_changes', '_pqlite_slots')`).Scan(&n); err != nil || n == 0 {
			return err
		}
		return s.write(ctx, func(w *pqserver.Writer) error {
			for _, stmt := range []string{recordNewest, `DROP TABLE _pqlite_stream`, `DROP TABLE _pqlite_changes`, `DROP TABLE _pqlite_slots`} {
				if _, err := w.Exec(ctx, stmt); err != nil {
					return err
				}
			}
			return nil
		})
	}
	if s.cfg.Primary != "" && !s.retiredRaft {
		// A database with objects of its own (PostgreSQL's user OIDs start at 16384) and no change log is not a
		// replica's, unless it was a Raft replica's (retiredRaft): the first copy would replace it.
		var own, logged int
		if err := db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM pg_class WHERE oid >= 16384), (SELECT count(*) FROM sqlite_schema WHERE name = '_pqlite_stream')`).Scan(&own, &logged); err != nil {
			return err
		}
		if logged > 0 {
			db.QueryRowContext(ctx, `SELECT count(*) FROM _pqlite_stream`).Scan(&logged)
		}
		if own > 0 && logged == 0 {
			return fmt.Errorf("stream: %s holds a database with tables of its own and no change log; a replica would replace it with the primary's: move pqlite.db* aside to copy, or start it without a primary address to run it as a primary", s.cfg.DataDir)
		}
	}
	err := s.write(ctx, func(w *pqserver.Writer) error {
		for _, stmt := range strings.Split(strings.TrimSpace(streamSchema), "\n") {
			if _, err := w.Exec(ctx, stmt); err != nil {
				return err
			}
		}
		if s.cfg.Primary != "" {
			return nil // a replica gets its stream id from the primary's database
		}
		_, err := w.Exec(ctx, `INSERT OR IGNORE INTO _pqlite_stream (k, id, role) VALUES (0, ?, 'primary')`, nodeutil.RandHex(16))
		return err
	})
	if err != nil {
		return fmt.Errorf("stream: change log tables: %w", err)
	}
	var ident streamIdent
	if err := db.QueryRowContext(ctx, `SELECT id, role FROM _pqlite_stream`).Scan(&ident.id, &ident.role); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if s.cfg.Primary != "" && ident.role == "primary" {
		return fmt.Errorf("stream: %s holds a primary's database (stream %s, index %d); a replica needs it moved away: move pqlite.db* aside to copy again, or start it without a primary address to run it as the primary",
			s.cfg.DataDir, ident.id, s.applied.Load())
	}
	s.ident.Store(&ident)
	if ident.role == "replica" && firstCopyPending(s.cfg.DataDir) { // a stop between the copy and the removal
		if err := clearFirstCopyPending(s.cfg.DataDir); err != nil {
			return err
		}
	}
	var bytes int64
	if err := db.QueryRowContext(ctx, `SELECT coalesce(sum(length(change)), 0) FROM _pqlite_changes`).Scan(&bytes); err != nil {
		return err
	}
	s.logBytes.Store(bytes)
	rows, err := db.QueryContext(ctx, `SELECT node_id, acked, seen_at FROM _pqlite_slots`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var acked, seen int64
		if err := rows.Scan(&id, &acked, &seen); err != nil {
			return err
		}
		s.slots[id] = &streamSlot{acked: uint64(acked), seenAt: time.UnixMilli(seen), persisted: acked}
	}
	return rows.Err()
}

// write runs f in a write transaction on the writer, outside the capture of the Commit hook, and commits it; an
// error from f rolls it back.
func (s *StreamNode) write(ctx context.Context, f func(w *pqserver.Writer) error) error {
	w, err := s.store.Server().BeginWrite(ctx)
	if err != nil {
		return err
	}
	if err := f(w); err != nil {
		w.Rollback()
		return err
	}
	return w.Commit()
}

// appendChange is the Commit hook of a primary with the log on: it writes the change into _pqlite_changes, under
// the next index, in the transaction of the commit. Only after the commit does it advance the applied index and wake whoever waits for a change. A transaction that changed no rows commits as it is. A replica
// takes no writes of clients.
func (s *StreamNode) appendChange(ctx context.Context, segs []pqserver.Segment, w *pqserver.Writer) error {
	if !s.isPrimary() {
		return pqserver.Errorf("25006", "cannot execute a write transaction on a replica")
	}
	if len(segs) == 0 {
		return w.Commit()
	}
	// The same bytes as an entry of the Raft log.
	data, err := wire.EncodeChange(time.Now(), s.cfg.Database, pqlite.SegmentsChange(segs))
	if err != nil {
		return err
	}
	if len(data) > maxChange {
		return pqserver.Errorf("54000", "the transaction is too big: its changes take %d bytes in the change log, maximum size %d", len(data), maxChange)
	}
	idx := s.applied.Load() + 1
	if _, err := w.Exec(ctx, `INSERT INTO _pqlite_changes (idx, change) VALUES (?, ?)`, int64(idx), data); err != nil {
		return err
	}
	if err := w.Commit(); err != nil {
		return err
	}
	s.applied.Store(idx)
	s.logBytes.Add(int64(len(data)))
	s.mu.Lock()
	close(s.wake)
	s.wake = make(chan struct{})
	s.mu.Unlock()
	return nil
}

// changed returns a channel that closes at the next commit that adds a change.
func (s *StreamNode) changed() <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.wake
}

// ackSlot records that the replica id has applied up to idx, making its slot if it has none. A slot only moves
// forward.
func (s *StreamNode) ackSlot(id string, idx uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sl := s.slots[id]
	if sl == nil {
		sl = &streamSlot{acked: idx, persisted: -1}
		s.slots[id] = sl
	} else if idx > sl.acked {
		sl.acked = idx
	}
	sl.seenAt = time.Now()
}

// slotAcked is the index that the slot id holds the log after, and whether there is such a slot.
func (s *StreamNode) slotAcked(id string) (uint64, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if sl := s.slots[id]; sl != nil {
		return sl.acked, true
	}
	return 0, false
}

// pruneLoop prunes the log every pruneEvery until the node closes.
func (s *StreamNode) pruneLoop() {
	defer s.wg.Done()
	t := time.NewTicker(pruneEvery)
	defer t.Stop()
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-t.C:
			if err := s.prune(s.ctx); err != nil && s.ctx.Err() == nil {
				s.log.Warn("pruning the change log", "err", err)
			}
		}
	}
}

// prune saves the slots, deletes the log rows that every slot has acknowledged (all of them with no slot), and
// above Config.ReplicationMaxLog the oldest rows that are left, with the slots that needed them. It writes only when
// it has something to write.
func (s *StreamNode) prune(ctx context.Context) error {
	type saved struct {
		id    string
		acked uint64
		seen  time.Time
	}
	s.mu.Lock()
	keep := s.applied.Load()
	var dirty []saved
	for id, sl := range s.slots {
		keep = min(keep, sl.acked)
		if sl.persisted != int64(sl.acked) {
			dirty = append(dirty, saved{id, sl.acked, sl.seenAt})
		}
	}
	s.mu.Unlock()
	maxLog := s.cfg.ReplicationMaxLog
	over := s.logBytes.Load() > maxLog
	var old bool
	if err := s.store.ReadDB().QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM _pqlite_changes WHERE idx <= ?)`, int64(keep)).Scan(&old); err != nil {
		return err
	}
	if len(dirty) == 0 && !old && !over {
		return nil
	}
	var freed int64
	var cut uint64
	var lost []string
	err := s.write(ctx, func(w *pqserver.Writer) error {
		for _, d := range dirty {
			if _, err := w.Exec(ctx, `INSERT INTO _pqlite_slots (node_id, acked, seen_at) VALUES (?, ?, ?) ON CONFLICT (node_id) DO UPDATE SET acked = excluded.acked, seen_at = excluded.seen_at`,
				d.id, int64(d.acked), d.seen.UnixMilli()); err != nil {
				return err
			}
		}
		// The rows that no slot needs, and then the oldest of the rest above the cap.
		cutTo := func(upTo uint64) error {
			n, err := queryInt(ctx, w, `SELECT coalesce(sum(length(change)), 0) FROM _pqlite_changes WHERE idx <= ?`, int64(upTo))
			if err != nil {
				return err
			}
			if _, err := w.Exec(ctx, `DELETE FROM _pqlite_changes WHERE idx <= ?`, int64(upTo)); err != nil {
				return err
			}
			freed += n
			return nil
		}
		if _, err := w.Exec(ctx, recordNewest); err != nil {
			return err
		}
		if err := cutTo(keep); err != nil {
			return err
		}
		if left := s.logBytes.Load() - freed; left > maxLog {
			// The newest rows that fit in the cap stay: cut is the newest row that does not.
			v, err := queryInt(ctx, w, `SELECT coalesce(max(idx), 0) FROM (SELECT idx, sum(length(change)) OVER (ORDER BY idx DESC) AS total FROM _pqlite_changes) WHERE total > ?`, maxLog)
			if err != nil {
				return err
			}
			cut = uint64(v)
			if cut > 0 {
				if err := cutTo(cut); err != nil {
					return err
				}
				s.mu.Lock()
				for id, sl := range s.slots {
					if sl.acked < cut {
						lost = append(lost, id)
					}
				}
				s.mu.Unlock()
				for _, id := range lost {
					if _, err := w.Exec(ctx, `DELETE FROM _pqlite_slots WHERE node_id = ?`, id); err != nil {
						return err
					}
				}
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	s.logBytes.Add(-freed)
	s.mu.Lock()
	for _, d := range dirty {
		if sl := s.slots[d.id]; sl != nil {
			sl.persisted = int64(d.acked)
		}
	}
	for _, id := range lost {
		delete(s.slots, id)
	}
	s.mu.Unlock()
	for _, id := range lost {
		if internalSlot(id) {
			continue // the uploader sees its slot gone and says so
		}
		s.log.Warn("the change log is over its cap: a replica that needed the rows dropped is cut off and copies the database again",
			"replica", nodeutil.ShortID(id), "cap", maxLog, "dropped_up_to", cut)
		s.closeConn(id)
	}
	return nil
}

// queryInt runs a statement that returns one integer.
func queryInt(ctx context.Context, w *pqserver.Writer, query string, args ...any) (int64, error) {
	vals := make([]driver.Value, len(args))
	for i, a := range args {
		vals[i] = a
	}
	rows, err := w.Query(ctx, query, vals...)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	dest := make([]driver.Value, 1)
	if err := rows.Next(dest); err != nil {
		return 0, err
	}
	n, ok := dest[0].(int64)
	if !ok {
		return 0, fmt.Errorf("stream: %s returned %T, want an integer", query, dest[0])
	}
	return n, nil
}
