package stream

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	pqserver "github.com/LeanFoundry/pqlite/server"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"

	"github.com/LeanFoundry/pqlite/internal/repl/nodeutil"
	"github.com/LeanFoundry/pqlite/internal/repl/peerlink"
	"github.com/LeanFoundry/pqlite/replication/engine"
	"github.com/LeanFoundry/pqlite/replication/engine/pqlite"
)

// StreamNode is a pqlite server that does not run Raft: one node that serves
// PostgreSQL clients from pqlite.db in its data directory. Without a cluster
// key it is plain pqlite, with no Commit hook, no routing and no internal
// tables: the one-node server of pgserve. With one it is the primary of a
// primary and replicas setup (log.go, primary.go), or, with Config.Primary, a
// replica that copies the primary's database and follows its changes
// (replica.go). With Config.S3Stream it keeps the change log without a key too,
// for the uploader.
type StreamNode struct {
	cfg    Config
	log    *slog.Logger
	nodeID string
	// retiredRaft is set while the first copy of a replica that took over a Raft node's directory is pending
	// (the firstCopyFile marker): its database is the old replica's, which the replica copies again.
	retiredRaft bool

	ctx    context.Context
	cancel context.CancelFunc

	store  *pqlite.Store
	reg    prometheus.Registerer
	failed chan error
	wg     sync.WaitGroup

	// applied is the highest change index in the database (pqlite.AppliedIndex), which a commit with the log on advances.
	applied atomic.Uint64

	// The change log (log.go) is on when the node has a cluster key or streams to S3; the peer link, when it has a
	// cluster key.
	logged   bool
	peers    bool
	ident    atomic.Pointer[streamIdent]
	logBytes atomic.Int64
	mu       sync.Mutex // slots, conns and wake
	slots    map[string]*streamSlot
	wake     chan struct{} // closed, and replaced, by each commit that adds a change

	// needBase is what the S3 uploader calls when the segments need a new base (OnNeedBase).
	needBase atomic.Pointer[func(reason, history string, index uint64)]
	// baseIndex reads the index of the newest base of a history (SetBaseIndex).
	baseIndex atomic.Pointer[func(ctx context.Context, history string) (uint64, bool, error)]
	// sinceBase is the bytes of segments that the uploader has put or found after the base with index sinceBaseOf.
	// Only the uploader reads and writes them.
	sinceBase   int64
	sinceBaseOf uint64
	// wantReason and wantIndex are the base that the uploader asks for until the catalog holds one that covers it:
	// "start" (any base of the history) when it starts on a history, "gap" (a base at or after wantIndex) after a gap in
	// the segments. A gap replaces a start, and a later gap a lower one. Only the uploader uses them.
	wantReason string
	wantIndex  uint64
	// covered are the hour segments whose minute segments are still to delete. Only the uploader uses it.
	covered []coveredSegments
	// s3Memory is how many bytes of a segment the uploader keeps in memory (spoolMemory).
	s3Memory int64

	// The peer link, which a primary serves its replicas on and a replica dials the primary on.
	link    *peerlink.Link
	lis     net.Listener
	conns   map[string]*replicaConn // the stream of each replica that is connected, by node ID
	baseSem chan struct{}           // one base copy at a time
	rep     replicaState

	// backupsErr is the failure to open the standalone backups, nil when there is none (SetBackupsError).
	backupsErr atomic.Pointer[string]

	promoteMu    sync.Mutex // one promotion at a time
	promoted     chan struct{}
	promotedOnce sync.Once

	closeOnce sync.Once
	closeErr  error
}

// StreamStatus is what a StreamNode reports on GET /status. A primary with a cluster key adds its replicas and
// its log, a replica its view of the primary.
type StreamStatus struct {
	NodeID       string `json:"node_id"`
	State        string `json:"state"` // primary or replica
	AppliedIndex uint64 `json:"applied_index"`

	// S3UploadedIndex is the highest index in a segment in S3, with the S3 stream on.
	S3UploadedIndex uint64 `json:"s3_uploaded_index,omitempty"`

	// BackupsError is why the standalone backups of a promoted node did not open (SetBackupsError); it is gone once
	// they open.
	BackupsError string `json:"backups_error,omitempty"`

	Replica  *ReplicaState    `json:"replica,omitempty"`
	Replicas []ReplicaSlot    `json:"replicas,omitempty"`
	Log      *StreamLogStatus `json:"log,omitempty"`
}

// ReplicaState is what a replica reports of itself.
type ReplicaState struct {
	Primary      string `json:"primary"`
	Connected    bool   `json:"connected"`
	PrimaryIndex uint64 `json:"primary_index"` // the highest index the primary has said it has
	LagEntries   uint64 `json:"lag_entries"`
	LagMs        int64  `json:"lag_ms"`
	BaseCopies   int64  `json:"base_copies"` // times it copied the database since it started
}

// ReplicaSlot is what a primary reports of one replica.
type ReplicaSlot struct {
	NodeID     string    `json:"node_id"`
	Remote     string    `json:"remote,omitempty"` // the address it connects from, while it is connected
	Connected  bool      `json:"connected"`
	AckedIndex uint64    `json:"acked_index"`
	LagEntries uint64    `json:"lag_entries"`
	LastAckAt  time.Time `json:"last_ack_at"`
}

// StreamLogStatus is what a primary reports of its change log.
type StreamLogStatus struct {
	FirstIndex uint64 `json:"first_index"` // 0 when the log holds no rows
	LastIndex  uint64 `json:"last_index"`
	Bytes      int64  `json:"bytes"`
	MaxBytes   int64  `json:"max_bytes"`
}

// The defaults of Config.Listen and Config.ReplicationMaxLog.
const (
	DefaultListen            = ":8301"
	DefaultReplicationMaxLog = 1 << 30
)

// Config configures Open. The zero value of Listen, ReplicationMaxLog and Logger
// takes the default of package sqlraft (":8301", 1 GiB, no logging).
type Config struct {
	DataDir           string
	Listen            string // the address a primary serves its replicas on
	Primary           string // the peer address of the primary of a replica
	ClusterKeys       [][]byte
	ReplicationMaxLog int64
	Database          string // the name of the database in DataDir
	PQLiteSettings    map[string]string
	Logger            *slog.Logger
	Metrics           prometheus.Registerer

	// User, Password, Auth, Version and Log are the fields of pqlite's server.Config of the same names that a server
	// for clients outside the cluster needs: the user that may connect (default "postgres"), its password, "trust"
	// (the default) or "scram-sha-256", the build version the sessions report and the logger of the pqlite server.
	User     string
	Password string
	Auth     string
	Version  string
	Log      *log.Logger

	// S3Stream turns the change log on for the stream of changes to S3, with or without a cluster key.
	S3Stream S3Stream
	// RetiredRaft is set when the caller retired a Raft node's state in
	// DataDir before it opened the node: the database is the old replica's,
	// which a replica copies again. Open keeps that in a marker file in
	// DataDir until the first copy, so that a stop before it does not lose it;
	// a caller that must not lose it between the retire and Open writes the
	// marker first with MarkFirstCopyPending.
	RetiredRaft bool
}

// Open opens the pqlite database in cfg.DataDir and returns the node. With a
// cluster key the node keeps a change log and serves its replicas on
// cfg.Listen; with cfg.Primary it is a replica of that primary and needs the
// cluster key. A data directory that holds the Raft state of a Node must be
// drained or retired first, which package sqlraft does in OpenStreamNode.
func Open(ctx context.Context, cfg Config) (*StreamNode, error) {
	if cfg.Primary != "" && len(cfg.ClusterKeys) == 0 {
		return nil, errors.New("stream: a replica (Config.Primary) needs the cluster key")
	}
	if cfg.Listen == "" {
		cfg.Listen = DefaultListen
	}
	if cfg.ReplicationMaxLog == 0 {
		cfg.ReplicationMaxLog = DefaultReplicationMaxLog
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	if err := os.MkdirAll(cfg.DataDir, 0o700); err != nil {
		return nil, err
	}
	if cfg.RetiredRaft && cfg.Primary != "" {
		if err := MarkFirstCopyPending(cfg.DataDir); err != nil {
			return nil, err
		}
	}
	retiredRaft := cfg.Primary != "" && firstCopyPending(cfg.DataDir)
	nodeID, err := nodeutil.LoadNodeID(cfg.DataDir)
	if err != nil {
		return nil, err
	}
	s := &StreamNode{cfg: cfg, log: cfg.Logger.With("node", nodeutil.ShortID(nodeID)), nodeID: nodeID, retiredRaft: retiredRaft, failed: make(chan error, 1),
		logged: len(cfg.ClusterKeys) > 0 || cfg.S3Stream.on(), peers: len(cfg.ClusterKeys) > 0, slots: map[string]*streamSlot{}, wake: make(chan struct{}),
		conns: map[string]*replicaConn{}, baseSem: make(chan struct{}, 1), promoted: make(chan struct{})}
	s.ident.Store(&streamIdent{})
	s.ctx, s.cancel = context.WithCancel(context.Background())
	pc := streamPQConfig(cfg, nodeID)
	if s.logged {
		pc.Commit = s.appendChange
		if err := os.RemoveAll(filepath.Join(cfg.DataDir, "tmp")); err != nil { // base copies that a stop left behind
			s.cancel()
			return nil, err
		}
	}
	if cfg.Primary != "" {
		pc.ReadOnly = func() bool { return !s.isPrimary() }
		pc.InRecovery = pc.ReadOnly
		pc.Promote = s.pgPromote
	}
	st, err := pqlite.New(pc).Open(ctx, engine.OpenOptions{Dir: cfg.DataDir, Name: cfg.Database, Logger: s.log})
	if err != nil {
		s.cancel()
		return nil, fmt.Errorf("stream: open database %s: %w", cfg.Database, err)
	}
	s.store = st.(*pqlite.Store)
	s.applied.Store(s.store.Applied())
	if err := s.openLog(ctx); err != nil {
		s.cancel()
		s.store.Close()
		return nil, err
	}
	s.registerMetrics()
	if _, ok := s.slotAcked(s3Slot); !ok && s.logged && cfg.S3Stream.on() {
		// The slots of the uploader and of the hourly merge hold the log from the start, so that no row goes before
		// they have the row: from its first row, which a cap that dropped the slots before this start left behind.
		from, err := s.firstLogIndex(ctx)
		if err != nil {
			s.cancel()
			s.store.Close()
			return nil, err
		}
		s.ackSlot(s3Slot, from-1)
		s.ackSlot(s3HourSlot, from-1)
		if err := s.prune(ctx); err != nil { // saves the slot: a crash must not lose where the uploader starts
			s.cancel()
			s.store.Close()
			return nil, err
		}
	}
	if s.peers {
		if err := s.startLink(); err != nil {
			s.cancel()
			s.store.Close()
			return nil, err
		}
	}
	if s.logged {
		s.wg.Add(1)
		go s.pruneLoop()
	}
	if s.logged && cfg.S3Stream.on() {
		limit := s.store.Server().Setting("pqlite.memory_limit") << 10
		s.s3Memory = spoolMemory(limit)
		s.log.Info("S3 stream: a segment over segment_memory bytes goes through a file on disk", "segment_memory", s.s3Memory, "memory_limit", limit, "dir", filepath.Join(cfg.DataDir, "tmp"))
		s.wg.Add(1)
		go s.s3Loop()
	}
	if s.peers && cfg.Primary != "" {
		s.startReceiver()
	}
	if s.logged && cfg.Primary == "" && s.ident.Load().role == "replica" {
		s.log.Info("the database is a replica's and no primary address is set: promoting it")
		if err := s.Promote(ctx); err != nil {
			s.Close()
			return nil, err
		}
	}
	if s.isPrimary() {
		s.markPromoted()
	}
	return s, nil
}

// streamPQConfig is the configuration of the pqlite server of a primary: no
// hooks, so that a write costs what it costs in plain pqlite. A commit is
// always synced (no RelaxedSync): no log replays a lost commit.
func streamPQConfig(cfg Config, nodeID string) pqserver.Config {
	return pqserver.Config{Settings: cfg.PQLiteSettings, NodeID: nodeID, User: cfg.User, Password: cfg.Password, Auth: cfg.Auth, Version: cfg.Version, Log: cfg.Log}
}

// registerMetrics makes the registry that HealthHandler serves: the Go runtime
// series, when the node made the registry, the applied index and, with the
// change log, the replication lag.
func (s *StreamNode) registerMetrics() {
	s.reg = s.cfg.Metrics
	if s.reg == nil {
		r := prometheus.NewRegistry()
		r.MustRegister(collectors.NewGoCollector())
		s.reg = r
	}
	s.reg.MustRegister(prometheus.NewGaugeFunc(
		prometheus.GaugeOpts{Name: "pqlite_applied_index", Help: "Highest log index committed to the database."},
		func() float64 { return float64(s.applied.Load()) }))
	s.reg.MustRegister(prometheus.NewGaugeFunc(
		prometheus.GaugeOpts{Name: "pqlite_backup_open_failed", Help: "1 while the standalone backups of a promoted node failed to open, 0 otherwise."},
		func() float64 {
			if s.backupsErr.Load() != nil {
				return 1
			}
			return 0
		}))
	if s.logged && s.cfg.S3Stream.on() {
		s.registerS3Metrics()
	}
	if s.peers {
		s.reg.MustRegister(prometheus.NewGaugeFunc(
			prometheus.GaugeOpts{Name: "pqlite_replication_lag_entries", Help: "Entries a replica has not applied yet that the primary has; on a primary, the most that any replica is behind."},
			func() float64 { return float64(s.lagEntries()) }))
	}
}

// lagEntries is how far behind this node's replication is: for a replica, the primary's index less its own; for a
// primary, the most that a replica is behind.
func (s *StreamNode) lagEntries() uint64 {
	applied := s.applied.Load()
	if !s.isPrimary() {
		if p := s.rep.primaryIndex.Load(); p > applied {
			return p - applied
		}
		return 0
	}
	var lag uint64
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, sl := range s.slots {
		if !internalSlot(id) && applied > sl.acked {
			lag = max(lag, applied-sl.acked)
		}
	}
	return lag
}

// SetBackupsError records that the standalone backups of this node did not open, or with nil that they did: the error
// is in the status as backups_error and the metric pqlite_backup_open_failed is 1 until then.
func (s *StreamNode) SetBackupsError(err error) {
	if err == nil {
		s.backupsErr.Store(nil)
		return
	}
	msg := err.Error()
	s.backupsErr.Store(&msg)
}

// NodeID is this node's ID, in its data directory's node-id file.
func (s *StreamNode) NodeID() string { return s.nodeID }

// DB is the read-only pool of the database.
func (s *StreamNode) DB() *sql.DB { return s.store.ReadDB() }

// Status reports the node's ID, its state, the applied index and, with a cluster key, what a replica knows of its
// primary or a primary of its replicas and its log.
func (s *StreamNode) Status() StreamStatus {
	st := StreamStatus{NodeID: s.nodeID, State: "primary", AppliedIndex: s.applied.Load()}
	if e := s.backupsErr.Load(); e != nil {
		st.BackupsError = *e
	}
	if !s.logged {
		return st
	}
	if !s.isPrimary() {
		st.State = "replica"
		lag, ms := s.rep.lag.Observe(s.rep.primaryIndex.Load(), st.AppliedIndex, time.Now())
		st.Replica = &ReplicaState{Primary: s.cfg.Primary, Connected: s.rep.connected.Load(), PrimaryIndex: s.rep.primaryIndex.Load(),
			LagEntries: lag, LagMs: ms, BaseCopies: s.rep.baseCopies.Load()}
		return st
	}
	if s.cfg.S3Stream.on() {
		st.S3UploadedIndex, _ = s.slotAcked(s3Slot)
	}
	st.Log = &StreamLogStatus{LastIndex: st.AppliedIndex, Bytes: s.logBytes.Load(), MaxBytes: s.cfg.ReplicationMaxLog}
	ctx, cancel := context.WithTimeout(s.ctx, 5*time.Second)
	defer cancel()
	var first int64
	if s.store.ReadDB().QueryRowContext(ctx, `SELECT coalesce(min(idx), 0) FROM _pqlite_changes`).Scan(&first) == nil {
		st.Log.FirstIndex = uint64(first)
	}
	s.mu.Lock()
	for id, sl := range s.slots {
		if internalSlot(id) {
			continue
		}
		r := ReplicaSlot{NodeID: id, AckedIndex: sl.acked, LastAckAt: sl.seenAt}
		if st.AppliedIndex > sl.acked {
			r.LagEntries = st.AppliedIndex - sl.acked
		}
		if c := s.conns[id]; c != nil {
			r.Connected, r.Remote = true, c.remote
		}
		st.Replicas = append(st.Replicas, r)
	}
	s.mu.Unlock()
	sort.Slice(st.Replicas, func(i, j int) bool { return st.Replicas[i].NodeID < st.Replicas[j].NodeID })
	return st
}

// Ready returns nil while the node is open, and, for a replica, once it has copied the database of its primary.
func (s *StreamNode) Ready() error {
	if s.ctx.Err() != nil {
		return nodeutil.ErrClosed
	}
	if s.logged && s.ident.Load().role == "" {
		return nodeutil.NotReady("copying: the replica has not copied the primary's database yet")
	}
	return nil
}

// Failed returns a channel that receives the reason when the node must stop
// after Open returned. Nothing sends on it yet.
func (s *StreamNode) Failed() <-chan error { return s.failed }

// ServePG serves PostgreSQL clients on ln until the node closes.
func (s *StreamNode) ServePG(ln net.Listener) error { return s.store.Server().Serve(ln) }

// Close ends the sessions and closes the database.
func (s *StreamNode) Close() error {
	s.closeOnce.Do(func() {
		s.cancel()
		if s.link != nil {
			s.link.Close()
			s.lis.Close()
		}
		s.wg.Wait()
		s.closeErr = s.store.Close()
		if id := s.ident.Load(); s.closeErr == nil && s.logged && id != nil && id.role == "primary" {
			if err := recordIndex(s.store.Path()); err != nil {
				s.log.Warn("recording the index of the change log for an earlier release", "err", err)
			}
		}
	})
	return s.closeErr
}
