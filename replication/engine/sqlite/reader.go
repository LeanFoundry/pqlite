package sqlite

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/LeanFoundry/pqlite/third_party/liustack-sqlite"
)

// readConnector opens the connections of the read pool. Every connection
// carries the generation it was opened in and the sibling databases attached
// at that time. invalidate raises the generation, so the pool drops the old
// connections the next time it would reuse them and ReadDB stays the same
// *sql.DB across Install and LinkReadDBs.
type readConnector struct {
	base driver.Connector

	gen atomic.Uint64
	mu  sync.Mutex
	// links maps the schema name to the path of a sibling database.
	links map[string]string
	// idle holds the connections ReadConn handed out and got back; closed
	// stops ReadConn after Store.Close.
	idle   []*heldConn
	closed bool
	// out counts the connections ReadConn has out, at most readerMaxOpen:
	// each keeps a page cache of its own. waiters are the calls that wait
	// for one to come back, first come first served.
	out     int
	waiters []chan struct{}
}

// release gives back a connection's place to the first waiter, or frees it.
// Called with mu held.
func (c *readConnector) release() {
	if len(c.waiters) > 0 {
		close(c.waiters[0])
		c.waiters = c.waiters[1:]
		return
	}
	c.out--
}

func (s *Store) openReaders(ctx context.Context) error {
	base, err := sqlite.NewConnector(fileDSN(s.path,
		"mode=ro",
		fmt.Sprintf("_pragma=busy_timeout(%d)", busyTimeoutMS),
		"_pragma=query_only(1)",
		fmt.Sprintf("_pragma=cache_size(%d)", readerCacheKiB)))
	if err != nil {
		return err
	}
	s.readers.base = base
	db := sql.OpenDB(s.readers)
	db.SetMaxOpenConns(readerMaxOpen)
	db.SetMaxIdleConns(readerMaxIdle)
	if err := db.PingContext(ctx); err != nil {
		db.Close()
		return err
	}
	s.rdb = db
	return nil
}

func (c *readConnector) setLinks(links map[string]string) {
	c.mu.Lock()
	c.links = links
	c.mu.Unlock()
}

// invalidate makes every existing connection stale and closes the idle ones.
func (c *readConnector) invalidate(db *sql.DB) {
	c.gen.Add(1)
	db.SetMaxIdleConns(0)
	db.SetMaxIdleConns(readerMaxIdle)
	c.dropIdle(false)
}

// dropIdle closes the idle connections of ReadConn; with stop, ReadConn
// fails from then on.
func (c *readConnector) dropIdle(stop bool) {
	c.mu.Lock()
	idle := c.idle
	c.idle = nil
	c.closed = c.closed || stop
	c.mu.Unlock()
	for _, h := range idle {
		h.readConn.Close()
	}
}

// ReadConn returns a read-only connection of the read pool's kind, outside
// database/sql. Close gives it back.
func (s *Store) ReadConn(ctx context.Context) (driver.Conn, error) {
	c := s.readers
	c.mu.Lock()
	if !c.closed && c.out >= readerMaxOpen {
		w := make(chan struct{})
		c.waiters = append(c.waiters, w)
		c.mu.Unlock()
		select {
		case <-w:
			c.mu.Lock()
		case <-ctx.Done():
			c.mu.Lock()
			if i := slices.Index(c.waiters, w); i >= 0 {
				c.waiters = slices.Delete(c.waiters, i, i+1)
			} else {
				c.release() // a place came with the end of ctx
			}
			c.mu.Unlock()
			return nil, ctx.Err()
		}
	} else {
		c.out++
	}
	if c.closed {
		c.release()
		c.mu.Unlock()
		return nil, errClosed
	}
	if n := len(c.idle); n > 0 {
		h := c.idle[n-1]
		c.idle = c.idle[:n-1]
		c.mu.Unlock()
		return h, nil
	}
	c.mu.Unlock()
	raw, err := c.Connect(ctx)
	if err != nil {
		c.mu.Lock()
		c.release()
		c.mu.Unlock()
		return nil, err
	}
	return &heldConn{raw.(*readConn)}, nil
}

// heldConn is a connection from ReadConn; its Close keeps it for the next
// ReadConn unless it is stale or unusable.
type heldConn struct{ *readConn }

func (h *heldConn) Close() error {
	c := h.owner
	c.mu.Lock()
	c.release()
	if !c.closed && h.IsValid() {
		c.idle = append(c.idle, h)
		c.mu.Unlock()
		return nil
	}
	c.mu.Unlock()
	return h.readConn.Close()
}

func (c *readConnector) Driver() driver.Driver { return c.base.Driver() }

func (c *readConnector) Connect(ctx context.Context) (driver.Conn, error) {
	c.mu.Lock()
	links := maps.Clone(c.links)
	gen := c.gen.Load()
	c.mu.Unlock()
	raw, err := c.base.Connect(ctx)
	if err != nil {
		return nil, err
	}
	rc := &readConn{Conn: raw, owner: c, gen: gen}
	rc.exec, _ = raw.(driver.ExecerContext)
	rc.query, _ = raw.(driver.QueryerContext)
	rc.begin, _ = raw.(driver.ConnBeginTx)
	rc.prepare, _ = raw.(driver.ConnPrepareContext)
	rc.ping, _ = raw.(driver.Pinger)
	rc.reset, _ = raw.(driver.SessionResetter)
	rc.valid, _ = raw.(driver.Validator)
	if rc.exec == nil || rc.query == nil || rc.begin == nil || rc.prepare == nil {
		raw.Close()
		return nil, fmt.Errorf("sqlite: unexpected driver connection type %T", raw)
	}
	for name, p := range links {
		q := `ATTACH DATABASE ? AS "` + strings.ReplaceAll(name, `"`, `""`) + `"`
		args := []driver.NamedValue{{Ordinal: 1, Value: fileDSN(p, "mode=ro")}}
		if _, err := rc.exec.ExecContext(ctx, q, args); err != nil {
			raw.Close()
			return nil, fmt.Errorf("sqlite: attach %q: %w", name, err)
		}
	}
	return rc, nil
}

// readConn forwards to the driver connection and reports itself unusable
// once its generation is out of date.
type readConn struct {
	driver.Conn
	owner *readConnector
	gen   uint64

	exec    driver.ExecerContext
	query   driver.QueryerContext
	begin   driver.ConnBeginTx
	prepare driver.ConnPrepareContext
	ping    driver.Pinger
	reset   driver.SessionResetter
	valid   driver.Validator
}

func (c *readConn) stale() bool { return c.gen != c.owner.gen.Load() }

func (c *readConn) ExecContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Result, error) {
	return c.exec.ExecContext(ctx, q, args)
}

func (c *readConn) QueryContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	return c.query.QueryContext(ctx, q, args)
}

func (c *readConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	return c.begin.BeginTx(ctx, opts)
}

func (c *readConn) PrepareContext(ctx context.Context, q string) (driver.Stmt, error) {
	return c.prepare.PrepareContext(ctx, q)
}

func (c *readConn) Ping(ctx context.Context) error {
	if c.ping == nil {
		return nil
	}
	return c.ping.Ping(ctx)
}

func (c *readConn) ResetSession(ctx context.Context) error {
	if c.stale() {
		return driver.ErrBadConn
	}
	if c.reset == nil {
		return nil
	}
	return c.reset.ResetSession(ctx)
}

func (c *readConn) IsValid() bool {
	if c.stale() {
		return false
	}
	return c.valid == nil || c.valid.IsValid()
}
