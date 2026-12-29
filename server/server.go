// Package server runs pqlite in a program: it opens the database of a data
// directory that pqlite initdb made and serves the PostgreSQL protocol on the
// listeners it is given. The pqlite command is one such program.
package server

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net"
	"os"
	"path/filepath"
	"runtime/debug"
	"runtime/metrics"
	"syscall"
	"time"

	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/exec"
	"github.com/LeanFoundry/pqlite/internal/rewrite"
	"github.com/LeanFoundry/pqlite/internal/sched"
	"github.com/LeanFoundry/pqlite/internal/session"
	"github.com/LeanFoundry/pqlite/internal/spool"
	"github.com/LeanFoundry/pqlite/internal/sqlitex"
	"github.com/LeanFoundry/pqlite/internal/srf"
	"github.com/LeanFoundry/pqlite/internal/wire"
)

// DBFile is the database file in the data directory; its lock file adds ".lock".
const DBFile = "pqlite.db"

// Config is what Open needs.
type Config struct {
	Dir      string            // the data directory
	User     string            // the user that may connect
	Password string            // the password of User, for scram-sha-256
	Auth     string            // "trust" or "scram-sha-256"
	Settings map[string]string // settings at start, as -c name=value gives them
	Version  string            // the version the server reports
	Log      *log.Logger
	Commit   CommitHook  // commits each write transaction in place of COMMIT, if set
	ReadOnly func() bool // if set and true when a transaction starts, the transaction cannot write (25006)
	Route    Route       // if set, gives the Backend that runs each transaction that needs the writer
	// InRecovery, if set and true, makes pg_is_in_recovery() return true: the server is a standby. It does not make a
	// transaction read-only; ReadOnly does.
	InRecovery func() bool
	// Promote, if set, ends the standby state that InRecovery reports, for pg_promote(wait, wait_seconds): with wait
	// it waits up to waitSeconds for the promotion and returns whether it is done; without wait it returns true once
	// the promotion has started. An error is the call's. With none, or when InRecovery is not true, pg_promote
	// fails with 55000.
	Promote func(ctx context.Context, wait bool, waitSeconds int) (bool, error)
	// BeforeRead, if set, runs before a statement reads from a snapshot of its own (each statement of a READ COMMITTED
	// transaction, the first read of a REPEATABLE READ or SERIALIZABLE one), not for the writer, with the session's
	// settings, placeholders such as sqlraft.read_consistency included. Its error, Errorf for a SQLSTATE, is the
	// statement's.
	BeforeRead func(ctx context.Context, setting func(name string) string) error
	// RelaxedSync makes a commit return before it is on disk (synchronous NORMAL): set it only where a power loss
	// that loses the latest commits is repaired, as a log that replays them does.
	RelaxedSync bool
	// ReplicateNotify makes the Commit hook carry the notifications of each transaction (Writer.Notifications) and
	// deliver them: the hook calls Deliver on every server once the change applies there, and a commit delivers none
	// itself. A transaction that only notifies goes through the hook with no segments. LISTEN stays on the node that
	// the client is connected to.
	ReplicateNotify bool
	// NodeID names this node in a cluster: the process IDs of its sessions, which the notifications that they send
	// carry, start with 8 bits taken from it, so that the nodes of a cluster do not give the same ID to two sessions.
	NodeID string
}

// Segment is part of the change of a write transaction: the rows of Changeset, then the statement DDL with Args
// that changed the schema. Applying each Changeset and running each DDL, in order, on a copy of the database from
// before the transaction gives the database after it. A DDL may write sqlite_schema itself: it needs writable_schema,
// and a raised schema_version after it. Temp holds the rows of temporary tables, which Changeset leaves out: they
// stay on the node that wrote them, while their definitions replicate with the rest.
type Segment = sqlitex.Segment

// CommitHook gets the segments of a write transaction and its Writer, whose Commit runs SQLite's COMMIT. It commits
// when it chooses, before or after it records the segments, and returns the error. An error with no commit rolls the
// transaction back, and the client gets the error.
type CommitHook = session.CommitHook

// Writer is the writer connection inside a write transaction, which a Commit hook gets and BeginWrite opens. Its
// statements are SQLite's, not PostgreSQL's; a Commit hook's writes through it are not in the segments.
type Writer = session.Writer

// Notification is a NOTIFY for the sessions that listen: the PID of the session that sent it, the channel and the payload.
type Notification = wire.Notification

// Route gives the Backend that runs a transaction from its first statement that needs the writer, or nil to run
// it on this server. The session hands the Backend the transaction's modes, savepoints and settings first, and keeps
// it until the transaction ends, or for the session's life once it made a temp table, ran LISTEN or called an advisory
// lock function. A query string moves at its statement that needs the writer, calls an advisory lock function or
// pg_notify, or is NOTIFY or LISTEN; the extended protocol moves at such an Execute.
type Route = session.Route

// Backend is a session on the server that writes; OpenBackend gives one.
type Backend = session.Backend

// RouteInfo is the user, the database and the non-default settings of the session that Route moves.
type RouteInfo = session.RouteInfo

// Server is an open database and the protocol server of its sessions.
type Server struct {
	lg     *log.Logger
	h      *session.Handler
	srv    *wire.Server
	db     *sqlitex.DB
	sch    *sched.Scheduler[*sqlitex.Conn]
	cat    *catalog.Cache
	plans  *rewrite.Cache
	lock   *os.File
	dbOpen bool
}

// Open checks the settings, takes the lock of the database in cfg.Dir and
// opens it. Close releases both.
func Open(cfg Config) (*Server, error) {
	lg := cfg.Log
	logf := func(format string, a ...any) { lg.Printf(format, a...) }
	spoolDir := filepath.Join(cfg.Dir, "spool")
	h, err := session.NewHandler(session.Config{Settings: cfg.Settings, Version: cfg.Version, SpoolDir: spoolDir, Log: logf, Commit: cfg.Commit, ReadOnly: cfg.ReadOnly, InRecovery: cfg.InRecovery, Promote: cfg.Promote, Route: cfg.Route, ReplicateNotify: cfg.ReplicateNotify, BeforeRead: cfg.BeforeRead})
	if err != nil {
		return nil, err
	}
	srv, err := wire.NewServer(wire.Config{
		Handler:        h,
		User:           cfg.User,
		Password:       cfg.Password,
		Auth:           wire.AuthMethod(cfg.Auth),
		MaxConns:       int(h.Int("max_connections")),
		AuthTimeout:    time.Duration(h.Int("authentication_timeout")) * time.Second,
		RecvTimeout:    time.Duration(h.Int("pqlite.recv_timeout")) * time.Millisecond,
		SendTimeout:    time.Duration(h.Int("pqlite.send_timeout")) * time.Millisecond,
		MaxMessageSize: int(h.Int("pqlite.max_message_size")) << 10,
		NodeID:         cfg.NodeID,
		Log:            logf,
	})
	if err != nil {
		return nil, err
	}

	path := filepath.Join(cfg.Dir, DBFile)
	if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("no database at %s: run pqlite initdb -D %s", path, cfg.Dir)
	} else if err != nil {
		return nil, err
	}
	lock, err := Lock(path)
	if err != nil {
		return nil, err
	}
	s := &Server{lg: lg, h: h, srv: srv, lock: lock}
	fail := func(err error) (*Server, error) {
		s.Close()
		return nil, err
	}
	// The files of the portals that a server left when it stopped suddenly; this server holds the data directory alone.
	if err := spool.Clear(spoolDir); err != nil {
		return fail(fmt.Errorf("clearing %s: %v", spoolDir, err))
	}

	_, hard, soft := MemoryShares(h.Int("pqlite.memory_limit") << 10)
	lg.Printf("starting pqlite %s: database %s, memory limit %d MB", cfg.Version, path, h.Int("pqlite.memory_limit")>>10)
	poolSize := int(h.Int("pqlite.pool_size"))
	// The sessions that wait for an advisory lock give up their read slot and keep their read connection open, beyond
	// pqlite.pool_size: every session but the ones that hold a slot can wait.
	waitingReaders := max(int(h.Int("max_connections"))-poolSize, 0)
	db, err := sqlitex.Open(sqlitex.Options{
		Path:          path,
		PoolSize:      poolSize,
		SpareSlots:    waitingReaders,
		TmpDir:        cfg.Dir,
		HardHeapLimit: hard,
		SoftHeapLimit: soft,
		Call:          session.Dispatch,
		Agg:           exec.AggDispatch,
		TableFuncs:    srf.TableFuncs,
		RelaxedSync:   cfg.RelaxedSync,
	})
	if err != nil {
		return fail(fmt.Errorf("opening %s: %v", path, err))
	}
	if err := catalog.CheckFormat(context.Background(), db.Writer()); err != nil {
		db.Close()
		return fail(fmt.Errorf("%s: %v", path, err))
	}
	catCache, plans := catalog.NewCache(2<<20), rewrite.NewCache(4<<20)
	afterReap := freeAfterActivity(debug.FreeOSMemory, func() {
		catCache.Trim()
		plans.Trim()
	})
	s.sch = sched.New(sched.Config[*sqlitex.Conn]{
		PoolSize:  poolSize,
		ParkLimit: waitingReaders,
		OpenRead:  db.OpenReader,
		OpenWrite: func() (*sqlitex.Conn, error) { return db.Writer(), nil },
		Shrink:    func(c *sqlitex.Conn) { c.Exec(context.Background(), "PRAGMA shrink_memory") },
		// Statements and their messages leave a Go heap that the runtime would
		// return to the system only slowly: collect and return it after activity.
		AfterReap:     afterReap,
		CheckpointDue: walDue(path),
		Checkpoint: func(w *sqlitex.Conn) {
			if _, err := w.Exec(context.Background(), "PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
				lg.Printf("checkpoint: %v", err)
			}
		},
	})
	s.sch.Start()
	h.SetScheduler(s.sch)
	h.SetCaches(catCache, plans)
	s.cat, s.plans = catCache, plans
	s.db, s.dbOpen = db, true
	if err := session.CreateTestTables(context.Background(), db.Writer()); err != nil {
		return fail(fmt.Errorf("creating the test tables: %v", err))
	}
	// The temp schemas of the sessions of an earlier server that did not end (D11).
	if err := h.CleanTemp(context.Background()); err != nil {
		return fail(fmt.Errorf("listing the temp schemas of earlier sessions: %v", err))
	}
	return s, nil
}

// Setting is the value of an integer setting, in its own unit.
func (s *Server) Setting(name string) int64 { return s.h.Int(name) }

// DropOtherTemp drops the temp schemas that no open session of this server has, such as those that the sessions of
// another server made while it wrote the database. A server that starts to write a database that another server
// wrote calls it; a failure to drop one schema is logged.
func (s *Server) DropOtherTemp(ctx context.Context) error { return s.h.DropOtherTemp(ctx) }

// Replace puts the database in the file at path in place of the server's, as one write, with sessions staying
// connected: a session's next transaction sees the new database. It waits for the writer as BeginWrite does, and
// forgets the cached catalogs and plans.
func (s *Server) Replace(ctx context.Context, path string) error {
	l, err := s.sch.AcquireWrite(ctx, sched.Budget{})
	if err != nil {
		return err
	}
	defer s.sch.Release(l)
	if err := l.Conn.Restore(path); err != nil {
		return err
	}
	s.sch.NoteCommit()
	s.cat.Reset()
	s.plans.Reset()
	return nil
}

// BeginWrite starts a transaction on the writer and holds the writer until the Writer's Commit or Rollback; for
// another node's segments, call its ApplySegments. It waits for the writer as a session does, so it must not run
// inside a Commit hook, whose session holds the writer. Sessions see a commit as their own: the catalog and the OID
// counter follow the rows of pqlite_meta.
func (s *Server) BeginWrite(ctx context.Context) (*Writer, error) {
	l, err := s.sch.AcquireWrite(ctx, sched.Budget{})
	if err != nil {
		return nil, err
	}
	conn := l.Conn
	if _, err := conn.Exec(ctx, "BEGIN IMMEDIATE"); err != nil {
		s.sch.Release(l)
		return nil, err
	}
	// The sessions kept for the next capture would record this transaction, the old rows of a DELETE included.
	conn.DropCapture()
	bg := context.WithoutCancel(ctx)
	rollback := func() error {
		_, err := conn.Exec(bg, "ROLLBACK")
		if conn.InTransaction() {
			conn.Reopen()
		}
		s.sch.Release(l)
		return err
	}
	commit := func() error {
		if _, err := conn.Exec(bg, "COMMIT"); err != nil {
			rollback()
			return err
		}
		s.sch.NoteCommit()
		s.sch.Release(l)
		return nil
	}
	return session.NewWriter(conn, commit, rollback), nil
}

// Deliver sends notifications to the sessions of this server that listen to their channels, in the order given. A Commit
// hook of a server with ReplicateNotify calls it, on every server, once the transaction's change applies there; it
// does not wait for any session.
func (s *Server) Deliver(n []Notification) { s.h.DeliverNotifications(n) }

// OpenBackend opens a session on this server for another server's Route.
func (s *Server) OpenBackend(ctx context.Context, info RouteInfo) (Backend, error) {
	ws, err := s.h.Open(ctx, wire.Startup{User: info.User, Database: info.Database, Params: info.Settings, Forwarded: true, PID: info.PID})
	if err != nil {
		return nil, err
	}
	return ws.(Backend), nil
}

// ServeBackend serves nc, a connection that another server's Route forwards, with no password: the link between
// the nodes has authenticated it. It returns when the connection ends.
func (s *Server) ServeBackend(nc net.Conn) error { return s.srv.ServeTrusted(nc) }

// Serve accepts the connections of ln until Shutdown or a failure of ln.
func (s *Server) Serve(ln net.Listener) error { return s.srv.Serve(ln) }

// Shutdown ends the sessions with 57P01 and waits for them until ctx ends. A
// session that did not end may still hold a connection, so Close then leaves
// the database open.
func (s *Server) Shutdown(ctx context.Context) error {
	err := s.srv.Shutdown(ctx)
	if err != nil {
		s.dbOpen = false
	}
	return err
}

// Close closes the database, unless Shutdown failed, and releases its lock.
func (s *Server) Close() {
	if s.dbOpen {
		s.dbOpen = false
		s.sch.Close()
		if err := s.db.Close(); err != nil {
			s.lg.Printf("closing the database: %v", err)
		}
	}
	if s.lock != nil {
		s.lock.Close()
		s.lock = nil
	}
}

// Lock takes the exclusive lock of the database at path, which a server or
// initdb holds until the returned file is closed or the process exits.
func Lock(path string) (*os.File, error) {
	lock := path + ".lock"
	f, err := os.OpenFile(lock, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, fmt.Errorf("database %s is in use by another process (lock file %s is held)", path, lock)
		}
		return nil, fmt.Errorf("locking %s: %w", lock, err)
	}
	return f, nil
}

// MemoryShares splits pqlite.memory_limit (bytes) as the memory budget of the
// plan does: 56/128 for the Go heap and stacks, and 48/128 and 40/128 for
// SQLite's hard and soft heap limits.
func MemoryShares(total int64) (goLimit, hard, soft int64) {
	return total * 56 / 128, total * 48 / 128, total * 40 / 128
}

// walLimit is the size of the WAL above which the reaper checkpoints it: the
// 1000 pages of wal_autocheckpoint in sqlitex's pragmas, of SQLite's default
// 4096-byte page.
const walLimit = 1000 * 4096

// walDue returns a function that reports whether the WAL of the database at
// path is above walLimit.
func walDue(path string) func() bool {
	return func() bool {
		fi, err := os.Stat(path + "-wal")
		return err == nil && fi.Size() > walLimit
	}
}

// freeAfterActivity returns the function to call after each reap: it calls
// free if the reap closed a connection or the process allocated more than
// 1 MiB since the previous reap, so an idle server does not collect garbage
// every few seconds. It calls trim first, and only if the process allocated no
// more than that: a quiet reap drops the caches, a busy one keeps them.
func freeAfterActivity(free, trim func()) func(closed int) {
	sample := []metrics.Sample{{Name: "/gc/heap/allocs:bytes"}}
	var last uint64
	return func(closed int) {
		metrics.Read(sample)
		total := sample[0].Value.Uint64()
		busy := total-last > 1<<20
		last = total
		if !busy {
			trim()
		}
		if closed > 0 || busy {
			free()
		}
	}
}
