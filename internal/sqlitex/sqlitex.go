// Package sqlitex opens SQLite connections for pqlite: pragmas, the pgi, pgv
// and pgs registrations, error mapping, cancellation. It is the only package
// that imports github.com/liustack/sqlite.
//
// It offers connections, not pooling or queueing: the scheduler decides who may
// use a connection and for how long.
package sqlitex

import (
	"container/list"
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"

	"github.com/LeanFoundry/pqlite/third_party/liustack-sqlite"
	"github.com/LeanFoundry/pqlite/third_party/liustack-sqlite/raw"
)

// MaxRowSize is SQLITE_LIMIT_LENGTH: the longest value, and the longest stored
// row, in bytes (plan, section 7). Larger ones fail with SQLITE_TOOBIG.
const MaxRowSize = 8 << 20

// Defaults from the memory budget of the plan.
const (
	defaultPoolSize = 4
	defaultHardHeap = 48 << 20
	defaultSoftHeap = 40 << 20
)

// Options configures Open.
type Options struct {
	Path     string // database file
	PoolSize int    // read connection slots; 0 means 4
	// SpareSlots are read connection slots beyond PoolSize, for statements that wait and give up their place in the
	// pool while their connection stays open (sched.Scheduler.Park).
	SpareSlots int

	// TmpDir becomes SQLITE_TMPDIR; the first Open in a process fixes it. The
	// heap limits below are process-wide too: every Open applies them again and
	// SQLite lowers a hard limit but never raises it, so the lowest hard limit of
	// all Opens wins.
	TmpDir        string
	HardHeapLimit int64 // bytes; 0 means 48 MiB
	SoftHeapLimit int64 // bytes; 0 means 40 MiB

	// RelaxedSync makes the writer commit with synchronous NORMAL: a commit reaches the disk at the next
	// checkpoint, so a power loss can lose the latest ones.
	RelaxedSync bool

	Call       Dispatch             // behind pgi and pgv
	Agg        AggDispatch          // behind pga; nil registers no pga
	TableFuncs map[string]TableFunc // temp virtual tables, by name
}

// DB is one database file: a writer connection and slots for PoolSize read
// connections.
type DB struct {
	opts   Options
	writer *Conn
	names  []string // keys of opts.TableFuncs, sorted

	mu      sync.Mutex
	readers []*slot
	closed  bool
}

// slot is the place of one connection in a DB. Its options are made once, with the callbacks bound
// to the slot, as the functions of a connector get no connection: they find theirs through the
// slot. conn is the slot's current connection, nil while free.
type slot struct {
	db   *DB
	opts []sqlite.Option
	conn *Conn
}

var (
	initOnce sync.Once
	initErr  error
)

// InitProcess is initProcess for programs that use SQLite themselves before they open a database here.
func InitProcess(tmpDir string) error { return initProcess(tmpDir) }

// initProcess runs once, before SQLite is first used. Memory statistics must be on
// before the first open (S5): the engine compiles them off, and without them the
// heap limits are ignored.
func initProcess(tmpDir string) error {
	initOnce.Do(func() {
		if tmpDir != "" {
			if err := os.Setenv("SQLITE_TMPDIR", tmpDir); err != nil {
				initErr = err
				return
			}
		}
		if err := raw.EnableMemStatus(); err != nil {
			initErr = fmt.Errorf("sqlitex: memory statistics: %w", err)
		}
	})
	return initErr
}

// Open opens the database and its writer connection, creating the file and
// switching it to WAL. Read connections open on demand in OpenReader.
func Open(opts Options) (*DB, error) {
	if opts.PoolSize == 0 {
		opts.PoolSize = defaultPoolSize
	}
	if opts.HardHeapLimit == 0 {
		opts.HardHeapLimit = defaultHardHeap
	}
	if opts.SoftHeapLimit == 0 {
		opts.SoftHeapLimit = defaultSoftHeap
	}
	if err := initProcess(opts.TmpDir); err != nil {
		return nil, err
	}
	db := &DB{opts: opts}
	for name := range opts.TableFuncs {
		db.names = append(db.names, name)
	}
	sort.Strings(db.names)
	ws := db.newSlot()
	for i := 0; i < opts.PoolSize+opts.SpareSlots; i++ {
		db.readers = append(db.readers, db.newSlot())
	}
	w, err := db.connect(ws, true)
	if err != nil {
		return nil, err
	}
	db.writer = w
	return db, nil
}

// pragmas run on every connection, in this order.
var pragmas = []string{
	"foreign_keys=ON",
	"trusted_schema=ON",
	"busy_timeout=0",
	"synchronous=FULL",
	"wal_autocheckpoint=1000",
	"journal_size_limit=67108864",
	"cache_size=-2048",
	"mmap_size=0",
	"temp_store=FILE",
}

// newSlot creates a slot with its options, so that the callbacks it registers
// capture the slot's connection (S2).
func (db *DB) newSlot() *slot {
	s := &slot{db: db}
	s.opts = s.funcOptions()
	for _, name := range db.names {
		m := pgsModule{s, name, db.opts.TableFuncs[name]}
		s.opts = append(s.opts, sqlite.WithModule("pgs_"+name, func([]string) (sqlite.VTable, error) { return &pgsTable{m}, nil }))
	}
	return s
}

// connect opens a connection in the free slot s.
func (db *DB) connect(s *slot, writer bool) (*Conn, error) {
	c := &Conn{slot: s, call: db.opts.Call, agg: db.opts.Agg, writer: writer}
	if err := c.open(); err != nil {
		return nil, err
	}
	return c, nil
}

// open opens the SQLite connection of c, which has none, and applies the
// pragmas. The pgs instances are created after the open, as modules are not
// eponymous (S8).
func (c *Conn) open() error {
	s, db := c.slot, c.slot.db
	c.stmts, c.lru, c.rows = map[string]*stmtEntry{}, list.New(), map[*Rows]struct{}{}
	c.stmtBytes = 0
	s.conn = c
	cn, err := sqlite.NewConnector(fileURI(db.opts.Path), s.opts...)
	if err != nil {
		s.conn = nil
		return MapError(err)
	}
	dc, err := cn.Connect(context.Background())
	if err != nil {
		s.conn = nil
		return MapError(err)
	}
	// The scheduler decides who writes, so the connection runs without the driver's write lock and group commit.
	h, err := raw.FromDriverConn(dc)
	if err == nil {
		err = raw.NoWriteLock(dc)
	}
	if err != nil {
		dc.Close()
		s.conn = nil
		return MapError(err)
	}
	c.raw = dc
	c.dbMu.Lock()
	c.h = h
	c.dbMu.Unlock()
	h.Limit(raw.LimitLength, MaxRowSize)
	if c.writer {
		h.SetAuthorizer(func(a raw.Action) int {
			if a.Op == 5 {
				// SQLITE_CREATE_TEMP_TRIGGER: SQLite then checks an INSERT into the schema table of the trigger's
				// table, main's for a table of main, but the trigger goes to temp.
				c.prepTemp = true
			}
			if changesMain(a) {
				c.prepDDL = true
			}
			return raw.AuthOK
		})
	}

	ctx := context.Background()
	var setup []string
	if c.writer {
		setup = append(setup, "PRAGMA journal_mode=WAL",
			// The hard limit comes first: setting it lowers a larger soft limit.
			fmt.Sprintf("PRAGMA hard_heap_limit=%d", db.opts.HardHeapLimit),
			fmt.Sprintf("PRAGMA soft_heap_limit=%d", db.opts.SoftHeapLimit))
	}
	for _, p := range pragmas {
		setup = append(setup, "PRAGMA "+p)
	}
	if c.writer && db.opts.RelaxedSync {
		setup = append(setup, "PRAGMA synchronous=NORMAL")
	}
	for _, name := range db.names {
		setup = append(setup, fmt.Sprintf("CREATE VIRTUAL TABLE temp.%q USING pgs_%s", name, name))
	}
	for _, q := range setup {
		if _, err := dc.(driver.ExecerContext).ExecContext(ctx, q, nil); err != nil {
			c.dropHandle()
			dc.Close()
			s.conn = nil
			return MapError(err)
		}
	}
	return nil
}

// fileURI turns a path into a SQLite URI, escaping the characters SQLite would
// read as URI syntax.
func fileURI(path string) string {
	return "file:" + strings.NewReplacer("%", "%25", "?", "%3f", "#", "%23").Replace(path)
}

// Writer returns the single writer connection. Whoever holds the writer lock
// owns it.
func (db *DB) Writer() *Conn { return db.writer }

// OpenReader opens a read connection in a free slot. It fails when all slots are
// in use; the scheduler never asks for more than PoolSize and the SpareSlots that
// it parks. Close the connection to
// free the slot.
func (db *DB) OpenReader() (*Conn, error) {
	db.mu.Lock()
	defer db.mu.Unlock()
	if db.closed {
		return nil, errors.New("sqlitex: database is closed")
	}
	for _, s := range db.readers {
		if s.conn == nil {
			return db.connect(s, false)
		}
	}
	return nil, errors.New("sqlitex: all read connection slots are in use")
}

// Close closes every connection. The last close checkpoints and removes the WAL.
func (db *DB) Close() error {
	db.mu.Lock()
	defer db.mu.Unlock()
	if db.closed {
		return nil
	}
	db.closed = true
	var errs []error
	for _, s := range db.readers {
		if s.conn != nil {
			errs = append(errs, s.conn.closeLocked())
		}
	}
	errs = append(errs, db.writer.closeLocked())
	return errors.Join(errs...)
}
