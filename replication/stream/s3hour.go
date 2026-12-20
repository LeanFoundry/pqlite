package stream

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/LeanFoundry/pqlite/internal/repl/wire"
)

// Once an hour has passed, its changes are put again as one segment, <first>-<last>.h.seg, so that a restore reads one
// object where it read sixty. The slot s3-hour holds the log rows of the hour until then, which is why the table keeps
// up to an hour more, within the same cap. The minute segments that the hour segment covers go after s3HourKeep, so
// that a restore that listed them before it was put still finds them. A restore takes the segment that reaches
// furthest, and one that is hourly if two reach as far.

// s3HourSlot is the slot of the hourly merge: it holds the log rows of the hours that have no hour segment yet.
const s3HourSlot = "s3-hour"

// s3HourKeep is how long the minute segments of an hour stay after its hour segment is put.
const s3HourKeep = 30 * time.Minute

// s3HourLimit is the most bytes of log rows that one hour segment takes; an hour with more has no hour segment, and
// its minute segments stay.
var s3HourLimit int64 = 1 << 30

// coveredSegments are the minute segments of the range first..last to delete at due.
type coveredSegments struct {
	first, last uint64
	due         time.Time
}

// now is the clock of the merge.
func (s *StreamNode) now() time.Time {
	if f := s.cfg.S3Stream.Now; f != nil {
		return f().UTC()
	}
	return time.Now().UTC()
}

// s3Merge puts the hour segment of every hour that has passed, and deletes the minute segments that a segment put 30
// minutes ago covers, also when an hour could not be put.
func (s *StreamNode) s3Merge(ctx context.Context) error {
	var err error
	for done := false; !done && err == nil; {
		done, err = s.mergeHour(ctx)
	}
	return errors.Join(err, s.deleteCovered(ctx))
}

// mergeHour puts the hour segment of the oldest hour in the log after the slot s3-hour, if that hour has passed. It
// says whether there is no such hour.
func (s *StreamNode) mergeHour(ctx context.Context) (done bool, err error) {
	acked, ok := s.slotAcked(s3HourSlot)
	if !ok {
		from, err := s.firstLogIndex(ctx)
		if err != nil {
			return false, err
		}
		s.log.Warn("the change log went over its cap and dropped the slot s3-hour: the hours before it are not merged", "resume_after", from-1)
		s.ackSlot(s3HourSlot, from-1)
		return false, nil
	}
	rows, err := s.store.ReadDB().QueryContext(ctx, `SELECT idx, change FROM _pqlite_changes WHERE idx > ? ORDER BY idx`, int64(acked))
	if err != nil {
		return false, err
	}
	defer rows.Close()
	var entries []segmentEntry
	var size int64
	var hour time.Time
	var first, last uint64
	for rows.Next() {
		var idx int64
		var data []byte
		if err := rows.Scan(&idx, &data); err != nil {
			return false, err
		}
		kind, at, err := wire.Header(data)
		if err != nil {
			return false, fmt.Errorf("stream: change log row %d: %w", idx, err)
		}
		h := at.UTC().Truncate(time.Hour)
		if last == 0 {
			if !h.Before(s.now().Truncate(time.Hour)) {
				return true, nil // the hour of the oldest row has not passed
			}
			hour, first = h, uint64(idx)
		} else if !h.Equal(hour) {
			break // the next hour starts
		} else if uint64(idx) != last+1 {
			return false, fmt.Errorf("stream: change log rows %d and %d follow each other", last, idx)
		}
		last = uint64(idx)
		if size += int64(len(data)); size <= s3HourLimit {
			entries = append(entries, segmentEntry{Index: last, At: at, Kind: kind, Data: data})
		}
	}
	if err := rows.Err(); err != nil {
		return false, err
	}
	rows.Close() // the S3 calls below do not hold the read
	if last == 0 {
		return true, nil // no row after the slot
	}
	if first != acked+1 {
		s.log.Warn("the change log has no rows after the slot s3-hour: the hours before are not merged", "slot", acked, "first_row", first)
	}
	if size > s3HourLimit {
		s.log.Warn("an hour of the change log is too big for an hour segment: its minute segments stay", "hour", hour, "bytes", size)
	} else if err := s.putHour(ctx, entries); err != nil {
		return false, err
	}
	s.ackSlot(s3HourSlot, last)
	return false, nil
}

// putHour puts entries as an hour segment, or reads the one that is there, and schedules the deletion of the minute
// segments it covers.
func (s *StreamNode) putHour(ctx context.Context, entries []segmentEntry) error {
	first, last := entries[0].Index, entries[len(entries)-1].Index
	enc, err := encodeSegment(segmentHeader{ClusterID: s.ident.Load().id, Database: s.cfg.Database, First: first, Last: last}, entries)
	if err != nil {
		return err
	}
	key := s.segmentKey(first, last, true)
	created, err := s.cfg.S3Stream.Objects.PutIfAbsent(ctx, key, bytes.NewReader(enc), int64(len(enc)))
	if err != nil {
		return err
	}
	if !created {
		if err := s.checkExisting(ctx, key, entries); err != nil {
			return err
		}
	}
	s.covered = append(s.covered, coveredSegments{first, last, s.now().Add(s3HourKeep)})
	return nil
}

// deleteCovered deletes the minute segments inside the ranges whose time has come.
func (s *StreamNode) deleteCovered(ctx context.Context) error {
	now := s.now()
	var due []coveredSegments
	rest := s.covered[:0]
	for _, c := range s.covered {
		if now.Before(c.due) {
			rest = append(rest, c)
		} else {
			due = append(due, c)
		}
	}
	s.covered = rest
	if len(due) == 0 {
		return nil
	}
	segs, err := s.listSegments(ctx)
	if err != nil {
		s.covered = append(s.covered, due...)
		return err
	}
	for i, c := range due {
		for _, o := range segs {
			if o.Hour || o.First < c.first || o.Last > c.last {
				continue
			}
			if err := s.cfg.S3Stream.Objects.Delete(ctx, o.Key); err != nil {
				s.covered = append(s.covered, due[i:]...)
				return err
			}
		}
	}
	return nil
}

// coverHours schedules the deletion of the minute segments that the hour segments in segs cover, as 30 minutes from
// now: after a start, no one knows when they were put.
func (s *StreamNode) coverHours(segs []segmentObject) {
	s.covered = s.covered[:0]
	for _, o := range segs {
		if o.Hour {
			s.covered = append(s.covered, coveredSegments{o.First, o.Last, s.now().Add(s3HourKeep)})
		}
	}
}
