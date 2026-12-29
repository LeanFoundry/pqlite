package stream

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/klauspost/compress/zstd"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/LeanFoundry/pqlite/internal/repl/backup"
	"github.com/LeanFoundry/pqlite/internal/repl/nodeutil"
	"github.com/LeanFoundry/pqlite/internal/repl/wire"
)

// The change log goes to S3 as segments under log/<database>/<history>/, named <first>-<last>.seg with both indexes as
// 20 digits, so that a listing sorts them. The history is the stream id (_pqlite_stream): one continuous run of the
// change log, which a new id starts whenever the log begins without a continuous predecessor (the first start of the
// log on a database, the stream turned on again after it was off, the promotion of a replica, a restored database).
// A base file carries the id in its _pqlite_stream table, and a restore applies only the segments of the base's
// history, so that indexes of two histories never mix. One goroutine, the uploader, puts them from the slot s3: every
// S3Stream.Interval it reads the log rows after the slot, puts them as one segment with If-None-Match, and moves the
// slot past them. A write never waits for it. A failed pass is tried again after a backoff that doubles up to a
// minute.

// s3Slot is the slot of the uploader: it holds the change log rows that are not in a segment in S3 yet.
const s3Slot = "s3"

// s3SegmentLimit is the most bytes of log rows that one segment takes; more go in the next one, at once. It bounds what
// a failed upload sends again and the disk space of a segment, not memory: see spool.
var s3SegmentLimit int64 = 256 << 20

// s3BaseEvery is how many bytes of segments after the newest base make a new base worth taking: a restore applies all
// of them.
var s3BaseEvery int64 = 1 << 30

// S3Stream configures the stream of the change log to S3, which a node with no cluster key keeps the log for. It is
// off without Objects or with a zero Interval.
type S3Stream struct {
	Objects  backup.Objects   // where the segments go, under log/<database>/<history>/
	Interval time.Duration    // how often the changes since the last segment go
	Now      func() time.Time // the clock of the hourly merge; nil is time.Now
}

func (c S3Stream) on() bool { return c.Objects != nil && c.Interval > 0 }

// OnNeedBase sets what the uploader calls when a new base is due, with the history it is due for (the stream id).
// Reason "start" means the uploader began on a history that has no base yet (a base file carries its history, so a
// restore takes the segments of the history of the base it starts from), and index is 0. Reason "gap" means the
// segments in S3 have a gap that only a new base closes, and index is the index after which the segments go on. A
// start or a gap comes again after each pass until the base catalog (SetBaseIndex) holds a base that covers it: any
// base of the history for a start, one at or after index for a gap. Reason "size" means the segments after the newest
// base are over s3BaseEvery bytes, and index is that base's index; the call comes again after each pass until a base
// is taken, and only when no start or gap is pending. The function
// must not block.
func (s *StreamNode) OnNeedBase(f func(reason, history string, index uint64)) { s.needBase.Store(&f) }

// SetBaseIndex sets how the uploader learns the index that the newest base of a history holds, and whether there is
// one. Without it the uploader never asks for a base because of the size of the segments, and asks for the first base
// of a history without looking whether there is one.
func (s *StreamNode) SetBaseIndex(f func(ctx context.Context, history string) (index uint64, ok bool, err error)) {
	s.baseIndex.Store(&f)
}

// segmentPrefix is the key prefix of the segments of this node's database in its current history.
func (s *StreamNode) segmentPrefix() string {
	return segmentPrefixOf(s.cfg.Database, s.ident.Load().id)
}

// segmentPrefixOf is the key prefix of the segments of database in history.
func segmentPrefixOf(database, history string) string { return "log/" + database + "/" + history + "/" }

// segmentKey is the key of the segment of the rows first..last; an hourly one ends in .h.seg.
func (s *StreamNode) segmentKey(first, last uint64, hour bool) string {
	ext := ".seg"
	if hour {
		ext = ".h.seg"
	}
	return fmt.Sprintf("%s%020d-%020d%s", s.segmentPrefix(), first, last, ext)
}

// segmentObject is a segment in the store, as its key names it.
type segmentObject struct {
	Key         string
	History     string
	First, Last uint64
	Hour        bool
	Size        int64
}

// parseSegmentKey reads the indexes and the kind out of the last element of a segment's key, and the history out of the
// one before it.
func parseSegmentKey(key string) (o segmentObject, ok bool) {
	name := key[strings.LastIndex(key, "/")+1:]
	name, o.Hour = strings.CutSuffix(name, ".h.seg")
	if !o.Hour {
		var cut bool
		if name, cut = strings.CutSuffix(name, ".seg"); !cut {
			return o, false
		}
	}
	a, b, found := strings.Cut(name, "-")
	if !found || len(a) != 20 || len(b) != 20 {
		return o, false
	}
	var err1, err2 error
	o.First, err1 = strconv.ParseUint(a, 10, 64)
	o.Last, err2 = strconv.ParseUint(b, 10, 64)
	o.Key = key
	if dir := key[:max(strings.LastIndex(key, "/"), 0)]; dir != "" {
		o.History = dir[strings.LastIndex(dir, "/")+1:]
	}
	return o, err1 == nil && err2 == nil && o.First > 0 && o.First <= o.Last
}

// listSegments lists the segments of this node's database in its current history, in key order.
func (s *StreamNode) listSegments(ctx context.Context) ([]segmentObject, error) {
	return listSegmentObjects(ctx, s.cfg.S3Stream.Objects, s.cfg.Database, s.ident.Load().id)
}

// listSegmentObjects lists the segments of database in history in objects, in key order.
func listSegmentObjects(ctx context.Context, objects backup.Objects, database, history string) ([]segmentObject, error) {
	infos, err := objects.List(ctx, segmentPrefixOf(database, history))
	if err != nil {
		return nil, err
	}
	var out []segmentObject
	for _, i := range infos {
		if o, ok := parseSegmentKey(i.Key); ok {
			o.Size = i.Size
			out = append(out, o)
		}
	}
	return out, nil
}

// PruneSegments deletes the segments of this node's database in the store that no retained base needs. keep holds, for
// each history that a retained base belongs to, the index of the oldest such base: its segments that end at or before
// it go. The segments of a history with no retained base go too, except those of the current history, whose first
// base may be on its way. The standalone backups call it in their retention pass.
func (s *StreamNode) PruneSegments(ctx context.Context, keep map[string]uint64) error {
	return pruneSegmentObjects(ctx, s.cfg.S3Stream.Objects, s.cfg.Database, s.ident.Load().id, keep)
}

func pruneSegmentObjects(ctx context.Context, objects backup.Objects, database, current string, keep map[string]uint64) error {
	infos, err := objects.List(ctx, "log/"+database+"/")
	if err != nil {
		return err
	}
	for _, i := range infos {
		o, ok := parseSegmentKey(i.Key)
		if !ok || o.History == "" || !strings.HasPrefix(i.Key, segmentPrefixOf(database, o.History)) {
			continue // not a segment of a history: other objects, and the flat segments of the time before histories
		}
		upto, kept := keep[o.History]
		if kept && o.Last > upto || !kept && o.History == current {
			continue
		}
		if err := objects.Delete(ctx, o.Key); err != nil {
			return err
		}
	}
	return nil
}

// s3Loop is the uploader. It starts once the node takes writes, and runs until the node closes.
func (s *StreamNode) s3Loop() {
	defer s.wg.Done()
	select {
	case <-s.promoted:
	case <-s.ctx.Done():
		return
	}
	interval := s.cfg.S3Stream.Interval
	maxWait := max(interval, time.Minute)
	wait, resumed := time.Duration(0), false
	for {
		if wait > 0 && nodeutil.SleepCtx(s.ctx, wait) != nil || s.ctx.Err() != nil {
			return
		}
		var err error
		if !resumed {
			if err = s.s3Resume(s.ctx); err == nil {
				resumed = true
			}
		}
		if err == nil {
			err = s.s3Pass(s.ctx)
		}
		switch {
		case err == nil:
			wait = interval
		case s.ctx.Err() != nil:
			return
		default:
			wait = min(max(2*wait, interval), maxWait)
			s.log.Warn("the S3 stream could not upload", "err", err, "retry_in", wait)
		}
	}
}

// s3Resume lists the segments of the current history in the store and moves the slot past the last index they hold: what
// an earlier run already put. It also makes the next pass look for the first base of the history.
func (s *StreamNode) s3Resume(ctx context.Context) error {
	segs, err := s.listSegments(ctx)
	if err != nil {
		return err
	}
	var last uint64
	for _, o := range segs {
		last = max(last, o.Last)
	}
	s.sinceBase, s.sinceBaseOf = bytesAfter(segs, 0), 0 // with no base known, all the segments count
	s.wantBase("start", 0)
	if applied := s.applied.Load(); last > applied {
		s.log.Warn("the S3 segments go beyond the database: another history is in the bucket", "last_segment_index", last, "applied", applied)
	}
	if acked, _ := s.slotAcked(s3Slot); last > acked {
		s.ackSlot(s3Slot, last)
	} else if last > 0 && acked > last {
		s.s3Gap(acked, fmt.Sprintf("the segments in S3 end at %d, before the slot", last))
	}
	s.coverHours(segs)
	return nil
}

// s3Pass runs the steps of one pass: the upload, the check for a new base and the merge. Each runs whatever the others
// returned, so that one error that persists (the catalog does not list, a segment at an hour's key differs) does not
// stop the rest on every pass; the errors come back together.
func (s *StreamNode) s3Pass(ctx context.Context) error {
	var errs [3]error
	errs[0] = s.s3Upload(ctx)
	errs[1] = s.checkBaseDue(ctx)
	errs[2] = s.s3Merge(ctx)
	for i, step := range [...]string{"upload", "check for a base", "merge"} {
		if errs[i] != nil {
			errs[i] = fmt.Errorf("%s: %w", step, errs[i])
		}
	}
	return errors.Join(errs[:]...)
}

// s3Upload puts the log rows after the slot as segments until none is left that a full segment left behind.
func (s *StreamNode) s3Upload(ctx context.Context) error {
	for {
		more, err := s.uploadSegment(ctx)
		if err != nil || !more {
			return err
		}
	}
}

// wantBase records that a base is due, unless a request that asks for more is pending.
func (s *StreamNode) wantBase(reason string, index uint64) {
	if s.wantReason == "gap" && (reason != "gap" || index <= s.wantIndex) {
		return
	}
	s.wantReason, s.wantIndex = reason, index
}

// checkBaseDue asks for the base that is pending (see wantReason) until the catalog holds one that covers it, once
// each pass; with no way to read the catalog it asks once. When none is pending it asks for a new base when the
// segments after the newest base are over s3BaseEvery bytes: it looks the newest base up only then, and counts the
// segments after it again if it is not the base that sinceBase counts from.
func (s *StreamNode) checkBaseDue(ctx context.Context) error {
	get := s.baseIndex.Load()
	if s.wantReason != "" {
		covered := false
		if get != nil {
			base, ok, err := (*get)(ctx, s.ident.Load().id)
			if err != nil {
				return err
			}
			covered = ok && (s.wantReason == "start" || base >= s.wantIndex)
		}
		if f := s.needBase.Load(); f != nil && !covered {
			(*f)(s.wantReason, s.ident.Load().id, s.wantIndex)
			covered = get == nil
		}
		if covered {
			s.wantReason = ""
		}
	}
	if get == nil || s.wantReason != "" || s.sinceBase <= s3BaseEvery {
		return nil
	}
	base, _, err := (*get)(ctx, s.ident.Load().id)
	if err != nil {
		return err
	}
	if base != s.sinceBaseOf {
		segs, err := s.listSegments(ctx)
		if err != nil {
			return err
		}
		s.sinceBase, s.sinceBaseOf = bytesAfter(segs, base), base
	}
	if s.sinceBase > s3BaseEvery {
		if f := s.needBase.Load(); f != nil {
			(*f)("size", s.ident.Load().id, base)
		}
	}
	return nil
}

// bytesAfter is the size of the segments that a restore from the base at index base reads, each index range once: an
// hour segment counts and the minute segments inside it do not. segs are in key order.
func bytesAfter(segs []segmentObject, base uint64) int64 {
	var hours []segmentObject
	for _, o := range segs {
		if o.Hour {
			hours = append(hours, o)
		}
	}
	var n int64
	var reach uint64 // the furthest index that an hour segment starting at or before o does
	h := 0
	for _, o := range segs {
		if !o.Hour {
			for h < len(hours) && hours[h].First <= o.First {
				reach = max(reach, hours[h].Last)
				h++
			}
		}
		if o.Last > base && (o.Hour || o.Last > reach) {
			n += o.Size
		}
	}
	return n
}

// uploadSegment puts the next segment and moves the slot past it. It says whether rows are left that the segment did
// not take for its size: rows that commit meanwhile wait for the next pass.
func (s *StreamNode) uploadSegment(ctx context.Context) (more bool, err error) {
	acked, ok := s.slotAcked(s3Slot)
	if !ok {
		// The log went over its cap and dropped the slot, with the rows it held.
		from, err := s.firstLogIndex(ctx)
		if err != nil {
			return false, err
		}
		s.s3Gap(from-1, "the change log went over its cap and dropped the slot")
		return true, nil
	}
	first, last, more, err := s.nextSegment(ctx, acked)
	if err != nil || last == 0 {
		return false, err
	}
	if first != acked+1 {
		s.s3Gap(first-1, fmt.Sprintf("the change log no longer holds rows %d to %d", acked+1, first-1))
		return true, nil
	}
	size, created, err := s.putSegment(ctx, s.segmentKey(first, last, false), first, last)
	if err != nil {
		return false, err
	}
	if created { // else its size was counted when the segments were listed
		s.sinceBase += size
	}
	s.ackSlot(s3Slot, last)
	return more, nil
}

// putSegment puts the log rows first..last as the segment key, of size bytes, and says whether it did: a segment that is
// there already, put by a run that did not move the slot or by another uploader, must hold the same rows. The rows
// pass through memory one at a time.
func (s *StreamNode) putSegment(ctx context.Context, key string, first, last uint64) (size int64, created bool, err error) {
	sp := &spool{dir: s.tmpDir(), limit: s.s3Memory}
	defer sp.close()
	if err := s.writeSegment(ctx, sp, first, last); err != nil {
		return 0, false, err
	}
	created, err = s.cfg.S3Stream.Objects.PutIfAbsent(ctx, key, sp.reader(), sp.size)
	if err == nil && !created {
		err = s.checkExisting(ctx, key, sp)
	}
	return sp.size, created, err
}

// writeSegment writes the log rows first..last to w as a compressed segment.
func (s *StreamNode) writeSegment(ctx context.Context, w io.Writer, first, last uint64) error {
	enc := zstdEncoders.Get().(*zstd.Encoder)
	enc.Reset(w)
	defer func() {
		enc.Reset(nil) // does not keep w
		zstdEncoders.Put(enc)
	}()
	sw, err := newSegmentWriter(enc, segmentHeader{ClusterID: s.ident.Load().id, Database: s.cfg.Database, First: first, Last: last})
	if err != nil {
		return err
	}
	rows, err := s.store.ReadDB().QueryContext(ctx, `SELECT idx, change FROM _pqlite_changes WHERE idx BETWEEN ? AND ? ORDER BY idx`, int64(first), int64(last))
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var idx int64
		var data sql.RawBytes // valid until the next row, and not copied
		if err := rows.Scan(&idx, &data); err != nil {
			return err
		}
		kind, at, err := wire.Header(data)
		if err != nil {
			return fmt.Errorf("stream: change log row %d: %w", idx, err)
		}
		if err := sw.add(segmentEntry{Index: uint64(idx), At: at, Kind: kind, Data: data}); err != nil {
			return err
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if err := sw.close(); err != nil {
		return err
	}
	return enc.Close()
}

// checkExisting returns nil when the segment at key holds the entries of the segment in sp, and an error when it holds
// anything else.
func (s *StreamNode) checkExisting(ctx context.Context, key string, sp *spool) error {
	rc, err := s.cfg.S3Stream.Objects.Open(ctx, key)
	if err != nil {
		return err
	}
	defer rc.Close()
	got, closeGot, err := openSegment(rc)
	if err != nil {
		return fmt.Errorf("stream: %s exists and is not a segment: %w", key, err)
	}
	defer closeGot()
	want, closeWant, err := openSegment(sp.reader())
	if err != nil {
		return err
	}
	defer closeWant()
	if got.First != want.First || got.Last != want.Last {
		return fmt.Errorf("stream: %s exists with the rows %d..%d, the change log has %d..%d", key, got.First, got.Last, want.First, want.Last)
	}
	for {
		g, gerr := got.entry()
		if gerr != nil && gerr != io.EOF {
			return fmt.Errorf("stream: %s exists and is not a segment: %w", key, gerr)
		}
		w, werr := want.entry()
		if werr == io.EOF {
			return nil // both: they have the same range
		}
		if werr != nil {
			return werr
		}
		if g.Kind != w.Kind || !bytes.Equal(g.Data, w.Data) {
			return fmt.Errorf("stream: %s exists and differs from the change log at index %d", key, w.Index)
		}
	}
}

// s3Gap moves the slot to after the index that the log still holds, and asks for a new base: the segments in S3 have
// a gap that the restore of a base before it cannot cross.
func (s *StreamNode) s3Gap(after uint64, why string) {
	s.log.Warn("the S3 stream has a gap: a new base covers it", "why", why, "segments_resume_after", after)
	s.ackSlot(s3Slot, after)
	s.wantBase("gap", after)
}

// firstLogIndex is the lowest index in the change log, or the applied index plus one when it holds no row.
func (s *StreamNode) firstLogIndex(ctx context.Context) (uint64, error) {
	var first int64
	if err := s.store.ReadDB().QueryRowContext(ctx, `SELECT coalesce(min(idx), 0) FROM _pqlite_changes`).Scan(&first); err != nil {
		return 0, err
	}
	if first == 0 {
		return s.applied.Load() + 1, nil
	}
	return uint64(first), nil
}

// nextSegment is the range of the log rows after pos that the next segment takes: up to s3SegmentLimit bytes, one row
// at least. last is 0 when there is none, and more says that rows are left after it.
func (s *StreamNode) nextSegment(ctx context.Context, pos uint64) (first, last uint64, more bool, err error) {
	rows, err := s.store.ReadDB().QueryContext(ctx, `SELECT idx, length(change) FROM _pqlite_changes WHERE idx > ? ORDER BY idx`, int64(pos))
	if err != nil {
		return 0, 0, false, err
	}
	defer rows.Close()
	var size int64
	for rows.Next() {
		var idx, n int64
		if err := rows.Scan(&idx, &n); err != nil {
			return 0, 0, false, err
		}
		if size += n; last == 0 {
			first = uint64(idx)
		} else if size > s3SegmentLimit {
			return first, last, true, nil
		} else if uint64(idx) != last+1 {
			return 0, 0, false, fmt.Errorf("stream: the change log has index %d after %d", idx, last)
		}
		last = uint64(idx)
	}
	return first, last, false, rows.Err()
}

// s3LagSeconds is the age of the oldest change that is not in a segment in S3 yet, 0 when none waits.
func (s *StreamNode) s3LagSeconds() float64 {
	acked, ok := s.slotAcked(s3Slot)
	if !ok || acked >= s.applied.Load() {
		return 0
	}
	ctx, cancel := context.WithTimeout(s.ctx, 5*time.Second)
	defer cancel()
	var data []byte
	if err := s.store.ReadDB().QueryRowContext(ctx, `SELECT change FROM _pqlite_changes WHERE idx = ?`, int64(acked+1)).Scan(&data); err != nil {
		return 0
	}
	if _, at, err := wire.Header(data); err == nil {
		return max(time.Since(at).Seconds(), 0)
	}
	return 0
}

func (s *StreamNode) registerS3Metrics() {
	s.reg.MustRegister(prometheus.NewGaugeFunc(
		prometheus.GaugeOpts{Name: "pqlite_s3_stream_lag_seconds", Help: "Age of the oldest change that is not in a segment in S3 yet; 0 when none waits."},
		s.s3LagSeconds))
}
