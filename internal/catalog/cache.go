package catalog

import (
	"context"
	"database/sql/driver"
	"fmt"
	"io"
	"sync"
	"sync/atomic"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/sqlitex"
)

// privateCap is the most a private generation (the cache of a snapshot older than the shared one,
// and of a write Tx) holds, so that old snapshots cannot multiply the cap.
const privateCap = 256 << 10

// The kinds of cache key. A by-name entry holds the OID, or a list of OIDs, and resolves through
// the by-OID entry.
const (
	kType uint8 = iota + 1
	kTypeName
	kProc
	kProcName
	kOper
	kOperName
	kCast
	kNamespace
	kNamespaceName
	kClass
	kClassName
	kAttrs
	kColl
	kCollName
	kAggregate
	kOpclassAM
	kAmopFamily
	kAmopOpr
	kRange
	kAttrDef
	kAttrDefs
	kConstraint
	kConstraintName
	kConstraintsOf
	kIndex
	kIndexesOf
	kSequence
	kRewrite
	kTablespace
	kTablespaceName
	kDependents
	kReferences
	kAttrDefOID
	kRewriteOID
	kOpclass
	kEnumSet
	kEnumRows
	kCodec
	kTrigger
	kTriggerName
	kTriggersOf
	kValueCodec
	kPartitioned
	kPartitionsOf
	kDomainConstraints
)

type key struct {
	kind    uint8
	a, b, c uint32
	name    string
}

// entry is one cached row. The value is a pointer to a row (nil for a row known to be absent), a
// uint32 or a []uint32.
type entry struct {
	k          key
	val        any
	size       int
	prev, next *entry
}

// generation is the cache of one catalog version: a map and an LRU list, head the most recent.
// All fields belong to the Cache's mutex.
type generation struct {
	version    int64
	cap        int
	bytes      int
	m          map[key]*entry
	head, tail *entry
	dead       bool // replaced or closed: it takes no more entries
}

func (g *generation) unlink(e *entry) {
	if e.prev != nil {
		e.prev.next = e.next
	} else {
		g.head = e.next
	}
	if e.next != nil {
		e.next.prev = e.prev
	} else {
		g.tail = e.prev
	}
	e.prev, e.next = nil, nil
}

func (g *generation) pushFront(e *entry) {
	e.next = g.head
	if g.head != nil {
		g.head.prev = e
	}
	g.head = e
	if g.tail == nil {
		g.tail = e
	}
}

// Cache is the process-wide cache of catalog rows. It holds one shared generation, for the newest
// catalog version it has seen, and the private generations of snapshots; one byte budget covers
// them all.
type Cache struct {
	cap       int
	hw        atomic.Int64 // the highest catalog_version read or written
	writers   atomic.Int64 // the write Txs that have changed a catalog and have not ended
	oidHW     atomic.Int64 // the highest OID NewOID returned
	queries   atomic.Int64 // loader queries, for the tests
	oidFloor  atomic.Int64 // the least OID NewOID returns
	mu        sync.Mutex   // guards the rest
	gen       *generation
	bytes     int
	evictions int
	dirty     map[*sqlitex.Conn]bool // connections with an open write Tx
	temp      sync.Map               // the SQLite tables of temporary relations, see IsTemp
}

// IsTemp reports whether the SQLite table name holds a temporary relation: one that a write Tx inserted with
// relpersistence 't' and has not deleted since, in this process. The rows of such a table stay on this node (D4).
func (c *Cache) IsTemp(table string) bool {
	_, ok := c.temp.Load(table)
	return ok
}

// firstNormalObjectID is FirstNormalObjectId (transam.h:197): the OID counter of a database that
// initdb has finished starts there.
const firstNormalObjectID = 16384

// NewCache returns an empty cache that holds at most capBytes of accounted bytes. NewOID starts at
// firstNormalObjectID until SetOIDFloor says otherwise.
func NewCache(capBytes int) *Cache {
	c := &Cache{cap: capBytes, dirty: make(map[*sqlitex.Conn]bool)}
	c.oidFloor.Store(firstNormalObjectID)
	return c
}

// SetOIDFloor sets the least OID that NewOID returns. The default is 16384: GetNewObjectId raises the
// counter to FirstNormalObjectId (varsup.c:555). initdb sets 12000, as PostgreSQL's initdb starts
// its counter at FirstGenbkiObjectId, 10000 (xlog.c:5118), and the first unpinned OID is 12000
// (StopGeneratingPinnedObjectIds, varsup.c:652). It belongs to the Cache and not to a Tx, because
// the session makes a Tx for each transaction.
func (c *Cache) SetOIDFloor(floor uint32) { c.oidFloor.Store(int64(floor)) }

// Version is the catalog version of the shared generation; 0 before the first snapshot.
func (c *Cache) Version() int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.gen == nil {
		return 0
	}
	return c.gen.version
}

// HighWater is the highest catalog version that any session has read or written, which includes a write
// that has not committed yet. A value that has not moved since a check means the catalog is as it was then;
// one that has moved may or may not have changed it.
func (c *Cache) HighWater() int64 { return c.hw.Load() }

// Writing reports whether a write Tx has changed a catalog and not ended: a catalog version that it has raised the
// high-water mark to may be committed or rolled back, and a snapshot of another Tx does not show it.
func (c *Cache) Writing() bool { return c.writers.Load() > 0 }

// Bytes is the accounted size of every generation.
func (c *Cache) Bytes() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.bytes
}

// Trim drops the shared generation and its bytes, for the reaper to call on a quiet tick: one with
// no more than 1 MiB allocated since the previous tick.
// A snapshot that holds it reads without caching from then on; the next Begin starts a new
// generation at the version it reads.
func (c *Cache) Trim() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.gen != nil {
		c.release(c.gen)
		c.gen = nil
	}
}

// raise makes *a at least v.
func raise(a *atomic.Int64, v int64) {
	for {
		h := a.Load()
		if v <= h || a.CompareAndSwap(h, v) {
			return
		}
	}
}

func (c *Cache) newGen(version int64, capBytes int) *generation {
	return &generation{version: version, cap: capBytes, m: make(map[key]*entry)}
}

// release drops a generation and its bytes. A snapshot that still holds it loads without caching.
func (c *Cache) release(g *generation) {
	if g.dead {
		return
	}
	c.bytes -= g.bytes
	g.bytes, g.dead, g.m, g.head, g.tail = 0, true, nil, nil, nil
}

// makeRoom evicts from the tail of g until size more bytes fit in g and in the cache; it reports
// whether they do.
func (c *Cache) makeRoom(g *generation, size int) bool {
	for g.bytes+size > g.cap || c.bytes+size > c.cap {
		e := g.tail
		if e == nil {
			return false
		}
		g.unlink(e)
		delete(g.m, e.k)
		g.bytes -= e.size
		c.bytes -= e.size
		c.evictions++
	}
	return true
}

// Snapshot reads the catalogs as of the catalog version it began at.
type Snapshot struct {
	c       *Cache
	conn    *sqlitex.Conn
	version int64
	gen     *generation
	private bool
	// enums is the write Tx's record of the enum values it made, which Enum marks unsafe to use; nil for a
	// snapshot that is not a Tx's.
	enums *uncommittedEnums
	// memo is what Enum and Codec answered since the cache generation of the snapshot last changed, so that a
	// value read does not take the cache's lock. A snapshot belongs to one session, which uses it from one goroutine.
	memo *enumMemo
}

// Begin starts a snapshot on conn. It reads catalog_version through conn: with an equal version the
// snapshot shares the cache's generation, with a higher one the cache starts a new generation, and
// with a lower one (conn's transaction began before a commit) the snapshot gets a private one. It
// fails on a connection with an open write Tx: that session reads through the Tx. Close every
// snapshot, although Close does nothing on a shared one: a private one holds up to privateCap bytes
// until then.
func (c *Cache) Begin(ctx context.Context, conn *sqlitex.Conn) (*Snapshot, error) {
	c.mu.Lock()
	dirty := c.dirty[conn]
	c.mu.Unlock()
	if dirty {
		return nil, pgerr.New(pgerr.InternalError, "catalog: the connection has an open write Tx; read through the Tx")
	}
	return c.begin(ctx, conn)
}

func (c *Cache) begin(ctx context.Context, conn *sqlitex.Conn) (*Snapshot, error) {
	r, err := conn.Query(ctx, `SELECT value FROM pqlite_meta WHERE key = 'catalog_version'`)
	if err != nil {
		return nil, fmt.Errorf("catalog: reading catalog_version: %w", err)
	}
	defer r.Close()
	dest := make([]driver.Value, 1)
	if err := r.Next(dest); err == io.EOF {
		return nil, fmt.Errorf("catalog: pqlite_meta has no catalog_version")
	} else if err != nil {
		return nil, fmt.Errorf("catalog: reading catalog_version: %w", err)
	}
	v, ok := dest[0].(int64)
	if !ok {
		return nil, fmt.Errorf("catalog: catalog_version is %v, want an integer", dest[0])
	}
	raise(&c.hw, v)
	s := &Snapshot{c: c, conn: conn, version: v}
	c.mu.Lock()
	defer c.mu.Unlock()
	switch {
	case c.gen == nil || v > c.gen.version:
		if c.gen != nil {
			c.release(c.gen)
		}
		c.gen = c.newGen(v, c.cap)
		s.gen = c.gen
	case v == c.gen.version:
		s.gen = c.gen
	default:
		s.gen, s.private = c.newGen(v, min(privateCap, c.cap)), true
	}
	return s, nil
}

// Reset forgets every cached catalog after the database was put in place of
// another (Server.Replace), whose catalog_version may equal one the cache holds.
// It raises the high-water mark, so that prepared statements are checked again, and it forgets the temporary
// relations (IsTemp): the new database holds none that this node's sessions made.
// A read transaction that began before the swap can still load its old catalog
// into the new generation: in a cluster, one catalog_version is one catalog.
func (c *Cache) Reset() {
	c.hw.Add(1)
	c.temp.Clear() // the database that Replace put in place holds no temporary table of this node
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.gen != nil {
		c.release(c.gen)
		c.gen = nil
	}
}

// Version is the catalog version of the snapshot.
func (s *Snapshot) Version() int64 { return s.version }

// Close gives the bytes of a private generation back to the cache. It is safe to call twice.
func (s *Snapshot) Close() {
	if s.private {
		s.c.mu.Lock()
		s.c.release(s.gen)
		s.c.mu.Unlock()
	}
}

// get returns the cached value of k.
func (s *Snapshot) get(k key) (any, bool) {
	c := s.c
	c.mu.Lock()
	defer c.mu.Unlock()
	g := s.gen
	e := g.m[k]
	if e == nil {
		return nil, false
	}
	if g.head != e {
		g.unlink(e)
		g.pushFront(e)
	}
	return e.val, true
}

// put caches val under k, which costs size bytes plus the entry overhead and the key's name, and
// returns the value to use: one cached meanwhile wins. A dead generation, an entry over a quarter of
// the cap and an entry that does not fit after eviction are returned uncached.
func (s *Snapshot) put(k key, val any, size int) any {
	size += entryOverhead + len(k.name)
	c := s.c
	c.mu.Lock()
	defer c.mu.Unlock()
	g := s.gen
	if g.dead {
		return val
	}
	if e := g.m[k]; e != nil {
		return e.val
	}
	if size > g.cap/4 || !c.makeRoom(g, size) {
		return val
	}
	e := &entry{k: k, val: val, size: size}
	g.m[k] = e
	g.pushFront(e)
	g.bytes += size
	c.bytes += size
	return val
}
