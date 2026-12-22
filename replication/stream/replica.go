package stream

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"

	pqserver "github.com/LeanFoundry/pqlite/server"

	"github.com/LeanFoundry/pqlite/internal/repl/nodeutil"
	"github.com/LeanFoundry/pqlite/internal/repl/peerlink"
	"github.com/LeanFoundry/pqlite/internal/repl/wire"
	"github.com/LeanFoundry/pqlite/replication/engine"
)

// replicaState is what a replica knows of its primary.
type replicaState struct {
	connected    atomic.Bool        // the primary has answered the hello and the stream goes on
	primaryIndex atomic.Uint64      // the highest index that the primary has said it has
	baseCopies   atomic.Int64       // copies of the primary's database since the node started
	forceCopy    atomic.Bool        // a change did not apply: the next hello asks for a copy
	cancel       context.CancelFunc // stops the receiver
	done         chan struct{}      // closed when the receiver has stopped
	lag          nodeutil.LagTracker
}

// Backoff of the replica's dial: from streamRetryMin, doubling to streamRetryMax, and back after a stream that went on.
const (
	streamRetryMin = 100 * time.Millisecond
	streamRetryMax = 10 * time.Second
)

// startReceiver starts the receiver of a replica: it runs until ctx of its own ends, which Promote does, or the node
// closes.
func (s *StreamNode) startReceiver() {
	ctx, cancel := context.WithCancel(s.ctx)
	done := make(chan struct{})
	s.rep.cancel, s.rep.done = cancel, done
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer close(done)
		s.receiveLoop(ctx)
	}()
}

// receiveLoop keeps a stream to the primary open until ctx ends: it dials, says hello with the stream id and
// applied index in its database, and takes what the primary sends.
func (s *StreamNode) receiveLoop(ctx context.Context) {
	backoff := streamRetryMin
	for ctx.Err() == nil {
		streamed, err := s.receiveOnce(ctx)
		s.rep.connected.Store(false)
		if ctx.Err() != nil {
			return
		}
		s.log.Warn("the stream from the primary ended", "primary", s.cfg.Primary, "err", err)
		if streamed {
			backoff = streamRetryMin
		}
		if nodeutil.SleepCtx(ctx, backoff) != nil {
			return
		}
		backoff = min(2*backoff, streamRetryMax)
	}
}

// receiveOnce runs one stream to the primary until it ends, and says whether the primary accepted it. A batch of
// changes or a copy that has started is finished when ctx ends, so that a promotion does not stop in the middle of one.
func (s *StreamNode) receiveOnce(ctx context.Context) (streamed bool, err error) {
	conn, _, err := s.link.Dial(ctx, s.cfg.Primary, peerlink.ChanStream)
	if err != nil {
		return false, err
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()

	id := s.ident.Load()
	if id.role != "replica" || s.rep.forceCopy.Load() {
		id = &streamIdent{} // a database that is not a replica's copy, or that has diverged: ask for one
	}
	if err := writeStreamFrame(conn, &helloFrame{Version: streamVersion, StreamID: id.id, Applied: s.applied.Load()}); err != nil {
		return false, err
	}
	for {
		conn.SetReadDeadline(time.Now().Add(streamReadTimeout))
		f, err := readStreamFrame(conn)
		if err != nil {
			return streamed, err
		}
		switch f := f.(type) {
		case *startFrame:
			if f.StreamID != id.id || f.From != s.applied.Load() {
				return streamed, fmt.Errorf("stream: the primary starts stream %q at %d, the replica is at %q, %d", f.StreamID, f.From, id.id, s.applied.Load())
			}
			s.rep.primaryIndex.Store(max(s.rep.primaryIndex.Load(), f.From))
		case *baseFrame:
			if err := s.receiveBase(s.ctx, conn, f); err != nil {
				return streamed, err
			}
		case *changesFrame:
			if !streamed {
				return false, errors.New("stream: changes before the start of the stream")
			}
			if err := s.applyChanges(s.ctx, f); err != nil {
				if errors.Is(err, engine.ErrChangeConflict) {
					s.log.Warn("a change does not apply to the replica's rows: it copies the primary's database again", "err", err)
					s.rep.forceCopy.Store(true)
				}
				return streamed, err
			}
		case *keepaliveFrame:
			s.rep.primaryIndex.Store(max(s.rep.primaryIndex.Load(), f.Applied))
			continue
		case *errorFrame:
			return streamed, fmt.Errorf("stream: the primary refused the stream: %s: %s", f.Code, f.Message)
		default:
			return streamed, fmt.Errorf("stream: unexpected frame %q from the primary", f.frameType())
		}
		streamed = true
		s.rep.connected.Store(true)
		if err := writeStreamFrame(conn, &ackFrame{Applied: s.applied.Load()}); err != nil {
			return streamed, err
		}
	}
}

// receiveBase takes the primary's database from the chunks that follow b, checks it, and puts it in place of this
// node's: the replica then is at the index of the copy, in the primary's stream.
func (s *StreamNode) receiveBase(ctx context.Context, conn net.Conn, b *baseFrame) error {
	dir := filepath.Join(s.cfg.DataDir, "tmp", "stream-base")
	if err := os.RemoveAll(dir); err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, pqserver.DBFile)
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	h := sha256.New()
	for got := uint64(0); got < b.Size; {
		conn.SetReadDeadline(time.Now().Add(streamReadTimeout))
		fr, err := readStreamFrame(conn)
		if err != nil {
			return err
		}
		c, ok := fr.(*chunkFrame)
		if !ok || got+uint64(len(c.Data)) > b.Size {
			return fmt.Errorf("stream: a copy of %d bytes ended after %d with a frame %q", b.Size, got, fr.frameType())
		}
		if _, err := f.Write(c.Data); err != nil {
			return err
		}
		h.Write(c.Data)
		got += uint64(len(c.Data))
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if got := h.Sum(nil); string(got) != string(b.SHA256[:]) {
		return errors.New("stream: the copy of the primary's database does not match its SHA-256")
	}
	if err := markReplicaCopy(ctx, path); err != nil {
		return err
	}
	st, err := os.Stat(path)
	if err != nil {
		return err
	}
	if err := s.store.Install(ctx, dir, []engine.File{{Name: pqserver.DBFile, Size: st.Size()}}); err != nil {
		return err
	}
	if got := s.store.Applied(); got != b.Index {
		return fmt.Errorf("stream: the copy is at index %d, the primary said %d", got, b.Index)
	}
	s.applied.Store(b.Index)
	s.logBytes.Store(0)
	s.ident.Store(&streamIdent{id: b.StreamID, role: "replica"})
	s.rep.primaryIndex.Store(max(s.rep.primaryIndex.Load(), b.Index))
	s.rep.baseCopies.Add(1)
	s.rep.forceCopy.Store(false)
	if err := clearFirstCopyPending(s.cfg.DataDir); err != nil {
		s.log.Warn("removing the first-copy marker", "err", err) // the next open removes it: the database has a stream id
	}
	s.log.Info("copied the primary's database", "stream", nodeutil.ShortID(b.StreamID), "reason", b.Reason, "index", b.Index, "bytes", b.Size)
	return nil
}

// markReplicaCopy turns the copy of a primary's database at path into a replica's: no change log and no slots of
// its own, and the role replica.
func markReplicaCopy(ctx context.Context, path string) error {
	db, err := sql.Open("sqlite", nodeutil.SQLiteDSN(path, "mode=rw", "_pragma=busy_timeout(5000)"))
	if err != nil {
		return err
	}
	defer db.Close()
	for _, q := range []string{recordNewest, `DELETE FROM _pqlite_changes`, `DELETE FROM _pqlite_slots`, `UPDATE _pqlite_stream SET role = 'replica'`} {
		if _, err := db.ExecContext(ctx, q); err != nil {
			return fmt.Errorf("stream: preparing the copy of the primary's database: %w", err)
		}
	}
	return nil
}

// applyChanges applies the changes of f, in one transaction, and records the last index. The changes must follow the
// applied index without a gap.
func (s *StreamNode) applyChanges(ctx context.Context, f *changesFrame) error {
	if len(f.Changes) == 0 {
		return nil
	}
	a, err := s.store.Begin(ctx, 0)
	if err != nil {
		return err
	}
	last := s.applied.Load()
	for _, c := range f.Changes {
		if c.Idx != last+1 {
			a.Rollback()
			return fmt.Errorf("stream: change %d after %d: the stream has a gap", c.Idx, last)
		}
		e, err := wire.Decode(c.Data)
		if err == nil && e.Kind != wire.KindChange {
			err = fmt.Errorf("entry kind %d is not a change", e.Kind)
		}
		if err == nil {
			err = s.store.ApplyChange(ctx, a, e.Change)
		}
		if err != nil {
			a.Rollback()
			return fmt.Errorf("stream: applying change %d: %w", c.Idx, err)
		}
		last = c.Idx
	}
	if err := a.Commit(last); err != nil {
		return err
	}
	s.applied.Store(last)
	s.rep.primaryIndex.Store(max(s.rep.primaryIndex.Load(), last))
	return nil
}
