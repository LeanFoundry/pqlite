// Package pqlite is the engine of a database that pqlite serves to PostgreSQL
// clients: one file, pqlite.db, in the node's data directory. Its changes come
// as Segments from pqlite's Commit hook, so it has no Draft and no statement
// lists; sqlraft's own tables live in the same file, written as SQLite
// statements through the server's writer.
package pqlite

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"database/sql/driver"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync/atomic"
	"time"

	"github.com/LeanFoundry/pqlite/server"
	"github.com/LeanFoundry/pqlite/third_party/liustack-sqlite"

	"github.com/LeanFoundry/pqlite/internal/repl/nodeutil"
	"github.com/LeanFoundry/pqlite/replication/engine"
	sqliteengine "github.com/LeanFoundry/pqlite/replication/engine/sqlite"
)

// New returns the engine. cfg is the pqlite server's configuration; Open sets
// its Dir to the node's data directory.
func New(cfg server.Config) engine.Engine { return &pqEngine{cfg: cfg} }

type pqEngine struct{ cfg server.Config }

func (*pqEngine) Name() string { return "pqlite" }

func (*pqEngine) Caps() engine.Caps {
	return engine.Caps{Transactional: true, ChangeCapture: true}
}

// Open opens pqlite.db in o.Dir, making it with server.Init when there is
// none.
func (e *pqEngine) Open(ctx context.Context, o engine.OpenOptions) (engine.Store, error) {
	path, err := filepath.Abs(filepath.Join(o.Dir, server.DBFile))
	if err != nil {
		return nil, err
	}
	cfg := e.cfg
	cfg.Dir = filepath.Dir(path)
	cfg.RelaxedSync = o.RelaxedSync
	if cfg.User == "" {
		cfg.User = "postgres"
	}
	if cfg.Auth == "" {
		cfg.Auth = "trust"
	}
	if cfg.Log == nil {
		cfg.Log = log.New(io.Discard, "", 0)
	}
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		if _, _, err := server.Init(cfg.Dir, cfg.User); err != nil {
			return nil, err
		}
	}
	srv, err := server.Open(cfg)
	if err != nil {
		return nil, err
	}
	// The Go share of pqlite.memory_limit, as pqlite serve and Init set it.
	goLimit, _, _ := server.MemoryShares(srv.Setting("pqlite.memory_limit") << 10)
	debug.SetMemoryLimit(goLimit)
	u := url.URL{Path: path}
	rdb, err := sql.Open("sqlite", "file:"+u.EscapedPath()+"?mode=ro&_pragma=busy_timeout(10000)")
	if err != nil {
		srv.Close()
		return nil, err
	}
	s := &Store{srv: srv, path: path, rdb: rdb}
	if err := s.loadApplied(ctx); err != nil {
		s.Close()
		return nil, err
	}
	return s, nil
}

// Store is an open pqlite database.
type Store struct {
	srv     *server.Server
	path    string
	rdb     *sql.DB
	applied atomic.Uint64 // what AppliedIndex gave, or the last index a Commit recorded
	quiet   *server.Writer
	closed  atomic.Bool
}

// Server is the pqlite server of the store, to serve clients with.
func (s *Store) Server() *server.Server { return s.srv }

// Path is the database file.
func (s *Store) Path() string { return s.path }

func (s *Store) ReadDB() *sql.DB { return s.rdb }

func (s *Store) Applied() uint64 { return s.applied.Load() }

func (s *Store) loadApplied(ctx context.Context) error {
	v, err := AppliedIndex(ctx, s.rdb)
	if err != nil {
		return err
	}
	s.applied.Store(v)
	return nil
}

// AppliedIndex is the applied index that the database db holds, 0 with none: the
// highest of the row of _pqlite_applied, the newest row of a StreamNode's
// change log and the index in _pqlite_meta, where a Raft node keeps it in its
// last database. A writer records it in one of them; the others are older.
func AppliedIndex(ctx context.Context, db *sql.DB) (uint64, error) {
	var highest int64
	for _, r := range []struct{ table, query string }{
		{"_pqlite_applied", `SELECT max(applied) FROM _pqlite_applied`},
		{"_pqlite_changes", `SELECT max(idx) FROM _pqlite_changes`},
		{"_pqlite_meta", `SELECT max(CAST(value AS INTEGER)) FROM _pqlite_meta WHERE key = 'applied_index'`},
	} {
		var n int
		if err := db.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_schema WHERE name = ?`, r.table).Scan(&n); err != nil {
			return 0, err
		}
		if n == 0 {
			continue
		}
		var v sql.NullInt64
		if err := db.QueryRowContext(ctx, r.query).Scan(&v); err != nil {
			return 0, err
		}
		highest = max(highest, v.Int64)
	}
	return uint64(highest), nil
}

// Begin starts a write transaction on the server's writer. It waits for the
// writer as a session does.
func (s *Store) Begin(ctx context.Context, index uint64) (engine.Apply, error) {
	w, err := s.srv.BeginWrite(ctx)
	if err != nil {
		return nil, err
	}
	return s.BeginWith(ctx, w)
}

// BeginWith is Begin inside the write transaction of w, such as the one a
// Commit hook holds: the batch adds to that transaction, and its Commit
// commits it.
func (s *Store) BeginWith(ctx context.Context, w *server.Writer) (engine.Apply, error) {
	db := sql.OpenDB(writerConnector{w})
	db.SetMaxOpenConns(1)
	conn, err := db.Conn(ctx)
	if err != nil {
		w.Rollback()
		db.Close()
		return nil, err
	}
	return &apply{s: s, w: w, db: db, conn: conn}, nil
}

// apply is one write transaction. Its statements are SQLite's.
type apply struct {
	s    *Store
	w    *server.Writer
	db   *sql.DB
	conn *sql.Conn
	done bool
}

var errApplyDone = errors.New("pqlite: apply batch is finished")

func (a *apply) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	if a.done {
		return nil, errApplyDone
	}
	return a.conn.ExecContext(ctx, query, args...)
}

func (a *apply) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	if a.done {
		return nil, errApplyDone
	}
	return a.conn.QueryContext(ctx, query, args...)
}

func (a *apply) finish() {
	a.done = true
	a.conn.Close()
	a.db.Close()
}

// Commit records index in _pqlite_applied and commits.
func (a *apply) Commit(index uint64) error {
	if a.done {
		return errApplyDone
	}
	defer a.finish()
	if index != 0 {
		ctx := context.Background()
		if _, err := a.w.Exec(ctx, `CREATE TABLE IF NOT EXISTS _pqlite_applied (k INTEGER PRIMARY KEY CHECK (k = 0), applied INTEGER NOT NULL)`); err != nil {
			a.w.Rollback()
			return err
		}
		if _, err := a.w.Exec(ctx, `INSERT INTO _pqlite_applied (k, applied) VALUES (0, ?) ON CONFLICT (k) DO UPDATE SET applied = excluded.applied`, int64(index)); err != nil {
			a.w.Rollback()
			return err
		}
	}
	if err := a.w.Commit(); err != nil {
		return err
	}
	if index != 0 {
		a.s.applied.Store(index)
	}
	return nil
}

func (a *apply) Rollback() error {
	if a.done {
		return nil
	}
	defer a.finish()
	return a.w.Rollback()
}

// ApplyChange applies a Segments change in its own savepoint, so that a
// conflict leaves no rows behind and the batch stays usable.
func (s *Store) ApplyChange(ctx context.Context, ea engine.Apply, c engine.Change) error {
	a, ok := ea.(*apply)
	if !ok || a.done {
		return errApplyDone
	}
	switch c.Kind {
	case engine.NoChange:
		return nil
	case engine.Segments:
	default:
		return fmt.Errorf("%w: pqlite applies Segments changes only, not kind %d", engine.ErrUnsupported, c.Kind)
	}
	segs := make([]server.Segment, len(c.Segs))
	for i, g := range c.Segs {
		segs[i] = server.Segment{Changeset: g.Changeset, DDL: g.DDL}
		for _, v := range g.Args {
			segs[i].Args = append(segs[i].Args, v)
		}
	}
	if _, err := a.w.Exec(ctx, `SAVEPOINT pqlite_change`); err != nil {
		return err
	}
	err := a.w.ApplySegments(ctx, segs)
	if err != nil {
		a.w.Exec(ctx, `ROLLBACK TO pqlite_change`)
	}
	if _, rerr := a.w.Exec(ctx, `RELEASE pqlite_change`); err == nil {
		err = rerr
	}
	var se *sqlite.Error
	if errors.As(err, &se) && (se.Code() == sqlite.ABORT || se.Code() == sqlite.CONSTRAINT) {
		return fmt.Errorf("%w: %v", engine.ErrChangeConflict, err)
	}
	return err
}

// SegmentsChange is the change that replicates segs, the segments a Commit
// hook gets. The rows of temporary tables stay on this node.
func SegmentsChange(segs []server.Segment) engine.Change {
	c := engine.Change{Kind: engine.Segments, Segs: make([]engine.Segment, len(segs))}
	for i, g := range segs {
		c.Segs[i] = engine.Segment{Changeset: g.Changeset, DDL: g.DDL}
		for _, v := range g.Args {
			c.Segs[i].Args = append(c.Segs[i].Args, v)
		}
	}
	return c
}

// Draft is not supported: pqlite's Commit hook captures the changes.
func (s *Store) Draft(context.Context) (engine.Draft, error) {
	return nil, fmt.Errorf("%w: pqlite captures changes in its Commit hook", engine.ErrUnsupported)
}

// CheckStatement is not supported: pqlite replicates no statement lists.
func (s *Store) CheckStatement(context.Context, string) error {
	return fmt.Errorf("%w: pqlite replicates no statement lists", engine.ErrUnsupported)
}

// Copy writes a consistent copy while writes continue.
func (s *Store) Copy(ctx context.Context, dir string) ([]engine.File, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	dst := filepath.Join(dir, server.DBFile)
	if err := os.Remove(dst); err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	if err := nodeutil.CopySQLite(ctx, s.rdb, dst); err != nil {
		os.Remove(dst)
		return nil, fmt.Errorf("pqlite: copy: %w", err)
	}
	size, sum, err := hashFile(dst)
	if err != nil {
		return nil, err
	}
	return []engine.File{{Name: server.DBFile, Size: size, SHA256: sum}}, nil
}

// StageCopy writes a copy of pqlite.db to dir while applying waits, without
// syncing or hashing it; FinalizeCopy does that after applying resumes.
func (s *Store) StageCopy(ctx context.Context, dir string) ([]engine.File, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	dst := filepath.Join(dir, server.DBFile)
	if err := os.Remove(dst); err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	if err := nodeutil.CopySQLite(ctx, s.rdb, dst); err != nil {
		os.Remove(dst)
		return nil, fmt.Errorf("pqlite: copy: %w", err)
	}
	return []engine.File{{Name: server.DBFile}}, nil
}

// FinalizeCopy syncs the staged files and records their size and SHA-256.
func (s *Store) FinalizeCopy(ctx context.Context, dir string, files []engine.File) ([]engine.File, error) {
	out := make([]engine.File, len(files))
	for i, f := range files {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		p := filepath.Join(dir, filepath.FromSlash(f.Name))
		fh, err := os.Open(p)
		if err != nil {
			return nil, err
		}
		err = fh.Sync()
		if cerr := fh.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return nil, err
		}
		size, sum, err := hashFile(p)
		if err != nil {
			return nil, err
		}
		out[i] = engine.File{Name: f.Name, Size: size, SHA256: sum}
	}
	return out, nil
}

// VerifyCopied checks a finalized copy read-only: pqlite.db is a SQLite file,
// checked as the SQLite engine checks its copies.
func (s *Store) VerifyCopied(ctx context.Context, dir string, files []engine.File) (engine.Verification, error) {
	return sqliteengine.VerifyFile(ctx, dir, files)
}

func hashFile(path string) (int64, string, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, "", err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	return n, hex.EncodeToString(h.Sum(nil)), err
}

// Install puts the copy in place with Server.Replace: sessions and readers
// stay open and see the new data from their next transaction.
func (s *Store) Install(ctx context.Context, dir string, files []engine.File) error {
	if len(files) != 1 || files[0].Name != server.DBFile {
		return fmt.Errorf("pqlite: install needs the one file %s, got %v", server.DBFile, files)
	}
	src := filepath.Join(dir, server.DBFile)
	size, sum, err := hashFile(src)
	if err != nil {
		return err
	}
	if size != files[0].Size || (files[0].SHA256 != "" && !strings.EqualFold(sum, files[0].SHA256)) {
		return fmt.Errorf("pqlite: install file %s does not match its size and hash", src)
	}
	if s.quiet != nil {
		return errors.New("pqlite: install while quiesced")
	}
	if err := s.srv.Replace(ctx, src); err != nil {
		return err
	}
	return s.loadApplied(ctx)
}

// Quiesce holds the writer and truncates the WAL, so the database file is
// complete and stays as it is until Resume. Reads keep working.
func (s *Store) Quiesce(ctx context.Context) ([]string, error) {
	if s.quiet != nil {
		return nil, errors.New("pqlite: already quiesced")
	}
	w, err := s.srv.BeginWrite(ctx)
	if err != nil {
		return nil, err
	}
	// A checkpoint cannot run inside the transaction BeginWrite opened: end
	// it and keep the writer.
	if _, err := w.Exec(ctx, `COMMIT`); err != nil {
		w.Rollback()
		return nil, err
	}
	if _, err := w.Exec(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
		w.Exec(ctx, `BEGIN`)
		w.Rollback()
		return nil, err
	}
	f, err := os.Open(s.path)
	if err == nil {
		err = f.Sync()
		f.Close()
	}
	if err != nil {
		w.Exec(ctx, `BEGIN`)
		w.Rollback()
		return nil, err
	}
	s.quiet = w
	return []string{s.path}, nil
}

// Resume gives the writer back.
func (s *Store) Resume(ctx context.Context) error {
	w := s.quiet
	if w == nil {
		return errors.New("pqlite: not quiesced")
	}
	s.quiet = nil
	if _, err := w.Exec(ctx, `BEGIN`); err != nil {
		return err
	}
	return w.Rollback()
}

func (s *Store) Close() error {
	if !s.closed.CompareAndSwap(false, true) {
		return nil
	}
	// The sessions end first: a statement that ran on would use a closed
	// connection. If they do not end within the wait, the server keeps its
	// database open.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	s.srv.Shutdown(ctx)
	cancel()
	err := s.rdb.Close()
	s.srv.Close()
	return err
}

// writerConnector gives database/sql one connection: the Writer's.
type writerConnector struct{ w *server.Writer }

func (c writerConnector) Connect(context.Context) (driver.Conn, error) { return writerConn(c), nil }
func (c writerConnector) Driver() driver.Driver                        { return nil }

type writerConn struct{ w *server.Writer }

var errNoPrepare = errors.New("pqlite: the writer runs statements directly")

func (writerConn) Prepare(string) (driver.Stmt, error) { return nil, errNoPrepare }
func (writerConn) Close() error                        { return nil }
func (writerConn) Begin() (driver.Tx, error) {
	return nil, errors.New("pqlite: the batch is the transaction")
}

func (c writerConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	n, err := c.w.Exec(ctx, query, values(args)...)
	if err != nil {
		return nil, err
	}
	return driver.RowsAffected(n), nil
}

func (c writerConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	return c.w.Query(ctx, query, values(args)...)
}

func values(args []driver.NamedValue) []driver.Value {
	v := make([]driver.Value, len(args))
	for i, a := range args {
		v[i] = a.Value
	}
	return v
}
