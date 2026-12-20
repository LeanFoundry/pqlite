package sqlite

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"database/sql/driver"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/LeanFoundry/pqlite/replication/engine"

	"github.com/LeanFoundry/pqlite/third_party/liustack-sqlite"
)

const (
	busyTimeoutMS = 10000
	readerMaxOpen = 32
	readerMaxIdle = 8
	// readerCacheKiB is the page cache of each read connection, as
	// cache_size takes it (negative: KiB). The kernel keeps the file's pages
	// once for all of them; SQLite's 2 MiB default made each warm reader
	// hold about 1.9 MB, where 512 KiB holds about 0.6 MB and reads about
	// 1% slower.
	readerCacheKiB = -512
	savepointName  = "pqlite_change"
)

var errClosed = errors.New("sqlite: store is closed")

// File returns the SQLite engine. name is the database file inside the data
// directory of the node.
func File(name string, opts ...Option) engine.Engine {
	e := &sqliteEngine{file: name}
	for _, o := range opts {
		o(e)
	}
	return e
}

// Option changes how the engine opens its database.
type Option func(*sqliteEngine)

// WithForeignKeys turns on SQLite's foreign key enforcement (PRAGMA
// foreign_keys) on the writer connection, so the leader enforces
// references and runs ON DELETE / ON UPDATE actions, and the changeset it
// proposes holds their effects. Without it SQLite ignores foreign keys.
func WithForeignKeys() Option { return func(e *sqliteEngine) { e.foreignKeys = true } }

type sqliteEngine struct {
	file        string
	foreignKeys bool
}

func (*sqliteEngine) Name() string { return "sqlite" }

func (*sqliteEngine) Caps() engine.Caps {
	return engine.Caps{Transactional: true, ChangeCapture: true}
}

func (e *sqliteEngine) Open(ctx context.Context, o engine.OpenOptions) (engine.Store, error) {
	if e.file == "" || e.file != filepath.Base(e.file) || e.file == "." || e.file == ".." {
		return nil, fmt.Errorf("sqlite: invalid database file name %q", e.file)
	}
	if err := os.MkdirAll(o.Dir, 0o755); err != nil {
		return nil, err
	}
	abs, err := filepath.Abs(filepath.Join(o.Dir, e.file))
	if err != nil {
		return nil, err
	}
	log := o.Logger
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	s := &Store{name: o.Name, file: e.file, path: abs, log: log, wlock: make(chan struct{}, 1), foreignKeys: e.foreignKeys, relaxedSync: o.RelaxedSync}
	if s.wdb, err = openWriter(ctx, abs, s.foreignKeys, s.relaxedSync); err != nil {
		return nil, err
	}
	if err := s.loadApplied(ctx); err != nil {
		s.wdb.Close()
		return nil, err
	}
	s.readers = &readConnector{}
	if err := s.openReaders(ctx); err != nil {
		s.wdb.Close()
		return nil, err
	}
	return s, nil
}

// fileDSN builds a SQLite URI data source name for path.
func fileDSN(path string, params ...string) string {
	u := url.URL{Path: path}
	return "file:" + u.EscapedPath() + "?" + strings.Join(params, "&")
}

// openWriter opens the pool that holds the store's single writer connection
// and makes sure the file is in WAL mode. With relaxedSync a commit is synced
// at the next checkpoint instead of before it returns (synchronous NORMAL).
func openWriter(ctx context.Context, path string, foreignKeys, relaxedSync bool) (*sql.DB, error) {
	sync := "FULL"
	if relaxedSync {
		sync = "NORMAL"
	}
	params := []string{
		fmt.Sprintf("_pragma=busy_timeout(%d)", busyTimeoutMS),
		"_pragma=journal_mode(WAL)",
		"_pragma=synchronous(" + sync + ")",
	}
	if foreignKeys {
		params = append(params, "_pragma=foreign_keys(1)")
	}
	c, err := sqlite.NewConnector(fileDSN(path, params...))
	if err != nil {
		return nil, err
	}
	db := sql.OpenDB(c)
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	var mode string
	if err := db.QueryRowContext(ctx, `PRAGMA journal_mode`).Scan(&mode); err != nil {
		db.Close()
		return nil, err
	}
	if !strings.EqualFold(mode, "wal") {
		db.Close()
		return nil, fmt.Errorf("sqlite: %s did not enter WAL mode (journal_mode is %q)", path, mode)
	}
	return db, nil
}

// Store is one open SQLite database.
type Store struct {
	name string
	file string
	path string
	log  *slog.Logger

	foreignKeys bool // PRAGMA foreign_keys on the writer connection
	relaxedSync bool // PRAGMA synchronous NORMAL on the writer connection

	// wlock is the write lock of the store: a one-slot semaphore held by an
	// open Apply, an open Draft, Install, and the time between Quiesce and
	// Resume. A channel instead of a mutex lets waiting writers give up
	// with their context. wdb is only touched while wlock is held, except
	// in Close.
	wlock    chan struct{}
	wdb      *sql.DB
	quiesced atomic.Bool

	// ilock keeps Copy and Close out of Install.
	ilock   sync.RWMutex
	readers *readConnector
	rdb     *sql.DB
	closed  atomic.Bool

	applied atomic.Uint64 // the index in _pqlite_applied
}

var (
	_ engine.Store      = (*Store)(nil)
	_ engine.ReadLinker = (*Store)(nil)
	_ engine.Pather     = (*Store)(nil)
	_ engine.ReadConner = (*Store)(nil)
)

// Path returns the absolute path of the live database file.
func (s *Store) Path() string { return s.path }

func (s *Store) lockWriter(ctx context.Context) error {
	if s.closed.Load() {
		return errClosed
	}
	select {
	case s.wlock <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	if s.closed.Load() {
		<-s.wlock
		return errClosed
	}
	return nil
}

func (s *Store) unlockWriter() { <-s.wlock }

// writerConn takes the writer connection and its raw handle. The caller
// holds wlock.
func (s *Store) writerConn(ctx context.Context) (*sql.Conn, handle, error) {
	conn, err := s.wdb.Conn(ctx)
	if err != nil {
		return nil, nil, err
	}
	var h handle
	if err := withHandle(conn, func(x handle) error { h = x; return nil }); err != nil {
		conn.Close()
		return nil, nil, err
	}
	return conn, h, nil
}

// Begin starts an apply batch. It waits for the write lock, so a batch
// cannot start while a draft, an install or a quiesce is in progress.
func (s *Store) Begin(ctx context.Context, index uint64) (engine.Apply, error) {
	if err := s.lockWriter(ctx); err != nil {
		return nil, err
	}
	conn, h, err := s.writerConn(ctx)
	if err != nil {
		s.unlockWriter()
		return nil, err
	}
	if _, err := conn.ExecContext(ctx, `BEGIN IMMEDIATE`); err != nil {
		conn.Close()
		s.unlockWriter()
		return nil, err
	}
	return &apply{s: s, conn: conn, h: h}, nil
}

// appliedDDL is the table of the store's applied index: one row, created by the
// first Commit that records one.
const appliedDDL = `CREATE TABLE IF NOT EXISTS _pqlite_applied (k INTEGER PRIMARY KEY CHECK (k = 0), applied INTEGER NOT NULL)`

func (s *Store) Applied() uint64 { return s.applied.Load() }

// loadApplied reads the applied index of the files. The writer lock is held,
// or the store is not yet shared.
func (s *Store) loadApplied(ctx context.Context) error {
	var n int
	if err := s.wdb.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_schema WHERE name = '_pqlite_applied'`).Scan(&n); err != nil {
		return err
	}
	var v int64
	if n > 0 {
		if err := s.wdb.QueryRowContext(ctx, `SELECT coalesce(max(applied), 0) FROM _pqlite_applied`).Scan(&v); err != nil {
			return err
		}
	}
	s.applied.Store(uint64(v))
	return nil
}

// apply is one open batch on the writer connection.
type apply struct {
	s    *Store
	conn *sql.Conn
	h    handle
	done bool
}

var errApplyDone = errors.New("sqlite: apply batch is finished")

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
	a.s.unlockWriter()
}

func (a *apply) Commit(index uint64) error {
	if a.done {
		return errApplyDone
	}
	ctx := context.Background()
	err := a.record(ctx, index)
	if err == nil {
		_, err = a.conn.ExecContext(ctx, `COMMIT`)
	}
	if err != nil {
		a.conn.ExecContext(ctx, `ROLLBACK`)
	} else if index != 0 {
		a.s.applied.Store(index)
	}
	a.finish()
	return err
}

func (a *apply) record(ctx context.Context, index uint64) error {
	if index == 0 {
		return nil
	}
	if _, err := a.conn.ExecContext(ctx, appliedDDL); err != nil {
		return err
	}
	_, err := a.conn.ExecContext(ctx, `INSERT INTO _pqlite_applied (k, applied) VALUES (0, ?) ON CONFLICT (k) DO UPDATE SET applied = excluded.applied`, int64(index))
	return err
}

func (a *apply) Rollback() error {
	if a.done {
		return nil
	}
	// A failed statement can already have ended the transaction, so an
	// error from ROLLBACK itself carries no information.
	a.conn.ExecContext(context.Background(), `ROLLBACK`)
	a.finish()
	return nil
}

// ApplyChange applies c inside the open batch a. The change runs in its own
// savepoint, so a conflict or a failing statement leaves no rows behind and
// the batch stays usable for the next entry.
func (s *Store) ApplyChange(ctx context.Context, a engine.Apply, c engine.Change) error {
	ap, ok := a.(*apply)
	if !ok || ap.s != s {
		return fmt.Errorf("sqlite: Apply %T does not belong to this store", a)
	}
	if ap.done {
		return errApplyDone
	}
	switch c.Kind {
	case engine.NoChange:
		return nil
	case engine.Changeset, engine.Statements:
	default:
		return fmt.Errorf("sqlite: unknown change kind %d", c.Kind)
	}
	if _, err := ap.conn.ExecContext(ctx, `SAVEPOINT `+savepointName); err != nil {
		return err
	}
	var err error
	if c.Kind == engine.Changeset {
		err = applyChangeset(ap.h, c.Data, ap.s.foreignKeys)
	} else {
		err = ap.runStatements(ctx, c.Stmts)
	}
	bg := context.WithoutCancel(ctx)
	if err != nil {
		if _, rerr := ap.conn.ExecContext(bg, `ROLLBACK TO `+savepointName); rerr != nil {
			return errors.Join(err, rerr)
		}
		if _, rerr := ap.conn.ExecContext(bg, `RELEASE `+savepointName); rerr != nil {
			return errors.Join(err, rerr)
		}
		return err
	}
	if _, err := ap.conn.ExecContext(bg, `RELEASE `+savepointName); err != nil {
		return err
	}
	return nil
}

// runStatements replays a statement list under the authorizer that denies
// everything that can differ between nodes. A statement that fails to apply
// is a conflict; a statement the authorizer denies is not, because it can
// only come from a proposer that skipped the checks.
func (a *apply) runStatements(ctx context.Context, stmts []engine.Statement) error {
	setAuthorizer(a.h, modeDeny)
	defer clearAuthorizer(a.h)
	for i, st := range stmts {
		if _, err := a.conn.ExecContext(ctx, st.SQL, st.Args...); err != nil {
			if ctx.Err() != nil || isAuthError(err) {
				return fmt.Errorf("sqlite: statement %d: %w", i, err)
			}
			return fmt.Errorf("%w: statement %d: %v", engine.ErrChangeConflict, i, err)
		}
	}
	return nil
}

func isAuthError(err error) bool {
	// SQLite reports a denied function as a generic error with this text and
	// a denied action as SQLITE_AUTH.
	var se *sqlite.Error
	return errors.As(err, &se) && (se.Code() == sqlite.AUTH || strings.Contains(se.Error(), "not authorized"))
}

// CheckStatement accepts every statement. Statements that cannot replicate
// are caught when the draft commits.
func (s *Store) CheckStatement(ctx context.Context, sql string) error { return nil }

// ReadDB returns the read pool. The pool stays valid across Install and
// LinkReadDBs: connections opened before the call are replaced the next
// time they are used.
func (s *Store) ReadDB() *sql.DB { return s.rdb }

// Copy writes a consistent, durable copy of the database into dir.
func (s *Store) Copy(ctx context.Context, dir string) ([]engine.File, error) {
	files, err := s.StageCopy(ctx, dir)
	if err != nil {
		return nil, err
	}
	return s.FinalizeCopy(ctx, dir, files)
}

// StageCopy writes a consistent copy with VACUUM INTO. It deliberately does
// not fsync or hash the result: callers holding the FSM application boundary
// must release it before those potentially slow operations.
func (s *Store) StageCopy(ctx context.Context, dir string) ([]engine.File, error) {
	s.ilock.RLock()
	defer s.ilock.RUnlock()
	if s.closed.Load() {
		return nil, errClosed
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	dst := filepath.Join(dir, s.file)
	if err := os.Remove(dst); err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	conn, err := s.rdb.Conn(ctx)
	if err != nil {
		return nil, err
	}
	err = vacuumInto(ctx, conn, dst)
	conn.Close()
	if err != nil {
		os.Remove(dst)
		return nil, fmt.Errorf("sqlite: copy: %w", err)
	}
	st, err := os.Stat(dst)
	if err != nil {
		return nil, err
	}
	return []engine.File{{Name: s.file, Size: st.Size()}}, nil
}

// FinalizeCopy makes staged bytes durable and computes their immutable hash.
func (s *Store) FinalizeCopy(ctx context.Context, dir string, files []engine.File) ([]engine.File, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	out := make([]engine.File, len(files))
	copy(out, files)
	for i := range out {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if err := syncFile(filepath.Join(dir, filepath.FromSlash(out[i].Name))); err != nil {
			return nil, err
		}
		size, sum, err := hashFile(filepath.Join(dir, filepath.FromSlash(out[i].Name)))
		if err != nil {
			return nil, err
		}
		out[i].Size, out[i].SHA256 = size, sum
	}
	return out, nil
}

// vacuumInto writes a copy of the main schema to dst. The read pool is
// query_only, which also forbids VACUUM INTO, so the connection leaves that
// mode for the copy and the pool never sees it again: the connection goes
// back with query_only on, or it is discarded.
func vacuumInto(ctx context.Context, conn *sql.Conn, dst string) error {
	if _, err := conn.ExecContext(ctx, `PRAGMA query_only = 0`); err != nil {
		return err
	}
	_, err := conn.ExecContext(ctx, `VACUUM main INTO ?`, dst)
	if _, rerr := conn.ExecContext(context.WithoutCancel(ctx), `PRAGMA query_only = 1`); rerr != nil {
		conn.Raw(func(any) error { return driver.ErrBadConn })
	}
	return err
}

// Install replaces the database with the single file that Copy produced.
// The write lock is held for the whole replacement, and the read pool drops
// its old connections, so readers keep working and see the new data.
func (s *Store) Install(ctx context.Context, dir string, files []engine.File) error {
	if len(files) != 1 {
		return fmt.Errorf("sqlite: install needs exactly one file, got %d", len(files))
	}
	f := files[0]
	if f.Name == "" || f.Name != filepath.Base(f.Name) {
		return fmt.Errorf("sqlite: invalid file name %q", f.Name)
	}
	src := filepath.Join(dir, f.Name)
	size, sum, err := hashFile(src)
	if err != nil {
		return err
	}
	if size != f.Size || (f.SHA256 != "" && !strings.EqualFold(sum, f.SHA256)) {
		return fmt.Errorf("sqlite: install file %s does not match its size and hash", f.Name)
	}
	s.ilock.Lock()
	defer s.ilock.Unlock()
	if err := s.lockWriter(ctx); err != nil {
		return err
	}
	defer s.unlockWriter()
	if s.quiesced.Load() {
		return errors.New("sqlite: install while quiesced")
	}
	s.readers.invalidate(s.rdb)
	if err := s.wdb.Close(); err != nil {
		return err
	}
	if err := replaceFile(src, s.path); err != nil {
		// Put the old database back in service before reporting.
		if wdb, oerr := openWriter(ctx, s.path, s.foreignKeys, s.relaxedSync); oerr == nil {
			s.wdb = wdb
		}
		return err
	}
	wdb, err := openWriter(ctx, s.path, s.foreignKeys, s.relaxedSync)
	if err != nil {
		return err
	}
	s.wdb = wdb
	s.readers.invalidate(s.rdb)
	if err := s.loadApplied(ctx); err != nil {
		return err
	}
	s.log.Info("installed database copy", "database", s.name, "bytes", size)
	return nil
}

// replaceFile copies src over dst atomically and removes the WAL and shared
// memory files that belonged to the previous content.
func replaceFile(src, dst string) error {
	tmp := dst + ".install"
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		os.Remove(tmp)
		return err
	}
	if err := out.Sync(); err != nil {
		out.Close()
		os.Remove(tmp)
		return err
	}
	if err := out.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	for _, suffix := range []string{"-wal", "-shm"} {
		if err := os.Remove(dst + suffix); err != nil && !os.IsNotExist(err) {
			os.Remove(tmp)
			return err
		}
	}
	if err := os.Rename(tmp, dst); err != nil {
		os.Remove(tmp)
		return err
	}
	return syncDir(filepath.Dir(dst))
}

// Quiesce checkpoints the WAL into the main file and keeps the write lock
// until Resume. Readers are not affected.
func (s *Store) Quiesce(ctx context.Context) ([]string, error) {
	if err := s.lockWriter(ctx); err != nil {
		return nil, err
	}
	if s.quiesced.Load() {
		s.unlockWriter()
		return nil, errors.New("sqlite: already quiesced")
	}
	if err := s.checkpoint(ctx); err != nil {
		s.unlockWriter()
		return nil, err
	}
	if err := syncFile(s.path); err != nil {
		s.unlockWriter()
		return nil, err
	}
	s.quiesced.Store(true)
	return []string{s.path}, nil
}

// checkpoint truncates the WAL, retrying while readers keep it busy.
func (s *Store) checkpoint(ctx context.Context) error {
	conn, err := s.wdb.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	for {
		var busy, logFrames, done int
		if err := conn.QueryRowContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`).Scan(&busy, &logFrames, &done); err != nil {
			return err
		}
		if busy == 0 {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
}

// Resume lets writers run again.
func (s *Store) Resume(ctx context.Context) error {
	if !s.quiesced.CompareAndSwap(true, false) {
		return errors.New("sqlite: not quiesced")
	}
	s.unlockWriter()
	return nil
}

// LinkReadDBs attaches the sibling databases, read-only, to every
// connection of the read pool.
func (s *Store) LinkReadDBs(ctx context.Context, siblings map[string]string) error {
	if s.closed.Load() {
		return errClosed
	}
	links := make(map[string]string, len(siblings))
	for name, p := range siblings {
		if name == s.name || p == s.path {
			continue
		}
		if name == "" || strings.EqualFold(name, "main") || strings.EqualFold(name, "temp") {
			return fmt.Errorf("sqlite: cannot attach a database as %q", name)
		}
		links[name] = p
	}
	s.readers.setLinks(links)
	s.readers.invalidate(s.rdb)
	// Open a connection now so a bad path fails here and not in a query.
	conn, err := s.rdb.Conn(ctx)
	if err != nil {
		return fmt.Errorf("sqlite: link databases: %w", err)
	}
	return conn.Close()
}

// Close closes the writer and the read pool.
func (s *Store) Close() error {
	s.ilock.Lock()
	defer s.ilock.Unlock()
	if !s.closed.CompareAndSwap(false, true) {
		return nil
	}
	s.readers.dropIdle(true)
	return errors.Join(s.rdb.Close(), s.wdb.Close())
}

func syncFile(path string) error {
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

func hashFile(path string) (int64, string, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, "", err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return 0, "", err
	}
	return n, hex.EncodeToString(h.Sum(nil)), nil
}
