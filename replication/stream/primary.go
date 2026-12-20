package stream

import (
	"context"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"time"

	"github.com/LeanFoundry/pqlite/internal/repl/nodeutil"
	"github.com/LeanFoundry/pqlite/internal/repl/peerlink"
	"github.com/LeanFoundry/pqlite/replication/engine"
)

// How long a peer has to say its hello, how long a replica waits for a frame of the primary (the primary says
// something each second), and how long the primary stays quiet before it sends a keepalive.
const (
	streamHelloTimeout = 10 * time.Second
	streamReadTimeout  = 10 * time.Second
	streamKeepalive    = time.Second
)

// replicaConn is the stream of one connected replica.
type replicaConn struct {
	conn   net.Conn
	remote string
}

// startLink opens the peer link of a node with a cluster key, serves it on Config.Listen, and has the primary
// answer the streams of replicas (peerlink.ChanStream). A replica serves the link too: a replica that is promoted
// needs no restart to take replicas.
func (s *StreamNode) startLink() error {
	link, err := peerlink.New(peerlink.Config{NodeID: s.nodeID, Nonce: nodeutil.RandHex(8), ClusterKeys: s.cfg.ClusterKeys, Logger: s.log})
	if err != nil {
		return fmt.Errorf("stream: peer link: %w", err)
	}
	ln, err := net.Listen("tcp", s.cfg.Listen)
	if err != nil {
		link.Close()
		return fmt.Errorf("stream: listen %s: %w", s.cfg.Listen, err)
	}
	s.link, s.lis = link, ln
	streams := link.Listen(peerlink.ChanStream)
	s.wg.Add(2)
	go func() {
		defer s.wg.Done()
		if err := link.Serve(ln); err != nil && s.ctx.Err() == nil {
			s.log.Error("peer listener stopped", "err", err)
		}
	}()
	go func() {
		defer s.wg.Done()
		for {
			c, err := streams.Accept()
			if err != nil {
				return
			}
			s.wg.Add(1)
			go func() {
				defer s.wg.Done()
				s.serveReplica(c)
			}()
		}
	}()
	return nil
}

// closeConn closes the stream of the replica id, if it has one.
func (s *StreamNode) closeConn(id string) {
	s.mu.Lock()
	c := s.conns[id]
	s.mu.Unlock()
	if c != nil {
		c.conn.Close()
	}
}

// ackFrom records an acknowledgement of the replica id, unless its stream is no longer rc: a replica that
// reconnected, or one that was cut off.
func (s *StreamNode) ackFrom(id string, rc *replicaConn, idx uint64) {
	s.mu.Lock()
	current := s.conns[id] == rc
	s.mu.Unlock()
	if current {
		s.ackSlot(id, idx)
	}
}

// resetSlot makes the slot id hold the log after idx, even when it held more.
func (s *StreamNode) resetSlot(id string, idx uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if sl := s.slots[id]; sl != nil {
		sl.acked = idx
		sl.seenAt = time.Now()
		return
	}
	s.slots[id] = &streamSlot{acked: idx, seenAt: time.Now(), persisted: -1}
}

// serveReplica answers one replica's stream: its hello, then a copy of the database when it needs one, then the
// changes as they commit, until either side ends the stream. A second stream of the same replica ends the first.
func (s *StreamNode) serveReplica(conn net.Conn) {
	ctx, cancel := context.WithCancel(s.ctx)
	defer cancel()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	defer conn.Close()
	id, _ := peerlink.IdentityOf(conn)
	log := s.log.With("replica", nodeutil.ShortID(id.NodeID))

	conn.SetReadDeadline(time.Now().Add(streamHelloTimeout))
	f, err := readStreamFrame(conn)
	conn.SetReadDeadline(time.Time{})
	if err != nil {
		if errors.Is(err, errStreamVersion) {
			writeStreamFrame(conn, &errorFrame{Code: "version", Message: err.Error()})
		}
		log.Debug("stream: no hello", "err", err)
		return
	}
	h, ok := f.(*helloFrame)
	if !ok {
		log.Debug("stream: a frame before the hello", "type", string(f.frameType()))
		return
	}
	if !s.isPrimary() {
		writeStreamFrame(conn, &errorFrame{Code: "not_primary", Message: "this node is a replica"})
		return
	}
	rc := &replicaConn{conn: conn, remote: conn.RemoteAddr().String()}
	s.mu.Lock()
	old := s.conns[id.NodeID]
	s.conns[id.NodeID] = rc
	s.mu.Unlock()
	if old != nil {
		old.conn.Close()
	}
	defer func() {
		s.mu.Lock()
		if s.conns[id.NodeID] == rc {
			delete(s.conns, id.NodeID)
		}
		s.mu.Unlock()
	}()
	go func() { // the acknowledgements
		defer cancel()
		for {
			f, err := readStreamFrame(conn)
			if err != nil {
				return
			}
			if a, ok := f.(*ackFrame); ok {
				s.ackFrom(id.NodeID, rc, a.Applied)
			}
		}
	}()

	pos, err := s.startStream(ctx, conn, id.NodeID, h)
	if err == nil {
		err = s.streamChanges(ctx, conn, pos)
	}
	if err != nil && ctx.Err() == nil {
		log.Warn("stream to a replica ended", "err", err)
	}
}

// startStream answers the hello: Start when the replica holds a prefix of this primary's stream that the log still
// continues, else a copy of the database, Base, and returns the index after which changes follow.
func (s *StreamNode) startStream(ctx context.Context, conn net.Conn, replica string, h *helloFrame) (uint64, error) {
	ident := s.ident.Load()
	applied := s.applied.Load()
	reason := ""
	switch {
	case h.StreamID != ident.id && h.StreamID == "":
		reason = "new"
	case h.StreamID != ident.id:
		reason = "stream_changed"
	case h.Applied > applied:
		reason = "ahead"
	default:
		// The slot holds the rows that the replica needs, while this checks that the log still has them.
		s.ackSlot(replica, h.Applied)
		if h.Applied < applied {
			var first int64
			if err := s.store.ReadDB().QueryRowContext(ctx, `SELECT coalesce(min(idx), 0) FROM _pqlite_changes`).Scan(&first); err != nil {
				return 0, err
			}
			if first == 0 || uint64(first) > h.Applied+1 {
				reason = "pruned"
			}
		}
	}
	if reason == "" {
		return h.Applied, writeStreamFrame(conn, &startFrame{StreamID: ident.id, From: h.Applied})
	}
	// The copy is at this index or later, so the log after this index is what the replica needs after the copy.
	s.resetSlot(replica, applied)
	s.log.Info("a replica copies the database", "replica", nodeutil.ShortID(replica), "reason", reason, "index", applied)
	return s.sendBase(ctx, conn, ident.id, reason)
}

// sendBase copies the database, one copy at a time, and sends it as a Base frame and chunks, keeping the stream
// alive with keepalives while the copy is made. It returns the index of the copy.
func (s *StreamNode) sendBase(ctx context.Context, conn net.Conn, streamID, reason string) (uint64, error) {
	type copied struct {
		dir   string
		file  engine.File
		index uint64
		err   error
	}
	done := make(chan copied, 1)
	go func() {
		select {
		case s.baseSem <- struct{}{}:
			defer func() { <-s.baseSem }()
		case <-ctx.Done():
			done <- copied{err: ctx.Err()}
			return
		}
		dir, err := os.MkdirTemp(s.tmpDir(), "stream-base-")
		if err != nil {
			done <- copied{err: err}
			return
		}
		files, err := s.store.Copy(ctx, dir)
		var idx uint64
		if err == nil {
			idx, err = CopiedIndex(ctx, filepath.Join(dir, files[0].Name))
		}
		if err != nil {
			os.RemoveAll(dir)
			done <- copied{err: err}
			return
		}
		done <- copied{dir: dir, file: files[0], index: idx}
	}()
	tick := time.NewTicker(streamKeepalive)
	defer tick.Stop()
	var c copied
	for waiting := true; waiting; {
		select {
		case c = <-done:
			waiting = false
		case <-tick.C:
			if err := writeStreamFrame(conn, &keepaliveFrame{Applied: s.applied.Load(), UnixNanos: time.Now().UnixNano()}); err != nil {
				s.wg.Add(1)
				go func() { // the copy ends with the stream's context, or on its own, and goes
					defer s.wg.Done()
					if c := <-done; c.dir != "" {
						os.RemoveAll(c.dir)
					}
				}()
				return 0, err
			}
		}
	}
	if c.err != nil {
		return 0, c.err
	}
	defer os.RemoveAll(c.dir)
	b := &baseFrame{StreamID: streamID, Index: c.index, Size: uint64(c.file.Size), Reason: reason}
	sum, err := hex.DecodeString(c.file.SHA256)
	if err != nil || copy(b.SHA256[:], sum) != len(b.SHA256) {
		return 0, fmt.Errorf("stream: base copy has the hash %q", c.file.SHA256)
	}
	if err := writeStreamFrame(conn, b); err != nil {
		return 0, err
	}
	f, err := os.Open(filepath.Join(c.dir, c.file.Name))
	if err != nil {
		return 0, err
	}
	defer f.Close()
	buf := make([]byte, streamChunkSize)
	for {
		n, err := io.ReadFull(f, buf)
		if n > 0 {
			if werr := writeStreamFrame(conn, &chunkFrame{Data: buf[:n]}); werr != nil {
				return 0, werr
			}
		}
		if err == io.EOF || err == io.ErrUnexpectedEOF {
			return c.index, nil
		}
		if err != nil {
			return 0, err
		}
	}
}

// tmpDir is the directory of the files that a stream makes, made if it is not there.
func (s *StreamNode) tmpDir() string {
	dir := filepath.Join(s.cfg.DataDir, "tmp")
	os.MkdirAll(dir, 0o700)
	return dir
}

// CopiedIndex is the index in _pqlite_applied of the database file at path: what the copy holds.
func CopiedIndex(ctx context.Context, path string) (uint64, error) {
	db, err := sql.Open("sqlite", nodeutil.SQLiteDSN(path, "mode=ro", "_pragma=busy_timeout(5000)"))
	if err != nil {
		return 0, err
	}
	defer db.Close()
	var n int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_schema WHERE name = '_pqlite_applied'`).Scan(&n); err != nil || n == 0 {
		return 0, err
	}
	var v int64
	err = db.QueryRowContext(ctx, `SELECT coalesce(max(applied), 0) FROM _pqlite_applied`).Scan(&v)
	return uint64(v), err
}

// CopiedHistory is the history of the database file at path: the stream id in its _pqlite_stream, which names the
// segments that follow the file. It is empty when the file has no change log, as one taken before the log started.
func CopiedHistory(ctx context.Context, path string) (string, error) {
	db, err := sql.Open("sqlite", nodeutil.SQLiteDSN(path, "mode=ro", "_pragma=busy_timeout(5000)"))
	if err != nil {
		return "", err
	}
	defer db.Close()
	var n int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_schema WHERE name = '_pqlite_stream'`).Scan(&n); err != nil || n == 0 {
		return "", err
	}
	var id string
	err = db.QueryRowContext(ctx, `SELECT id FROM _pqlite_stream`).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return id, err
}

// streamChanges sends the rows of the change log after pos as they commit, in frames of up to maxStreamChanges
// changes, and a keepalive after each streamKeepalive with nothing to send.
func (s *StreamNode) streamChanges(ctx context.Context, conn net.Conn, pos uint64) error {
	for {
		wake := s.changed()
		batch, err := s.readChanges(ctx, pos)
		if err != nil {
			return err
		}
		if len(batch) > 0 {
			if err := writeStreamFrame(conn, &changesFrame{Changes: batch}); err != nil {
				return err
			}
			pos = batch[len(batch)-1].Idx
			continue
		}
		t := time.NewTimer(streamKeepalive)
		select {
		case <-ctx.Done():
			t.Stop()
			return nil
		case <-wake:
			t.Stop()
		case <-t.C:
			if err := writeStreamFrame(conn, &keepaliveFrame{Applied: s.applied.Load(), UnixNanos: time.Now().UnixNano()}); err != nil {
				return err
			}
		}
	}
}

// readChanges reads the log rows after pos that go in one Changes frame. A row that is not the next index means
// that the log no longer holds what the replica needs.
func (s *StreamNode) readChanges(ctx context.Context, pos uint64) ([]streamChange, error) {
	rows, err := s.store.ReadDB().QueryContext(ctx, `SELECT idx, change FROM _pqlite_changes WHERE idx > ? ORDER BY idx LIMIT ?`, int64(pos), maxStreamChanges)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []streamChange
	size := 0
	for rows.Next() {
		var idx int64
		var data []byte
		if err := rows.Scan(&idx, &data); err != nil {
			return nil, err
		}
		if want := pos + 1 + uint64(len(out)); uint64(idx) != want {
			return nil, fmt.Errorf("stream: the change log has index %d where the replica needs %d: it was pruned", idx, want)
		}
		if len(out) > 0 && size+len(data) > maxStreamBatch {
			break
		}
		out = append(out, streamChange{Idx: uint64(idx), Data: data})
		size += len(data)
	}
	return out, rows.Err()
}
