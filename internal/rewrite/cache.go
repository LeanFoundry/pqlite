package rewrite

import (
	"container/list"
	"sync"
)

// Key names one cached plan. Analysis folds constants through the session's settings and resolves
// names through the search path, so the plan of a query string depends on all of them (D10):
// Src is the whole query string and Index the statement in it; Database is the current database
// (R16); Path is the OIDs of the schemas of the resolved search path; CatalogVersion is the
// version of the snapshot; Env is the settings that folding bakes into constants (DateStyle,
// IntervalStyle, TimeZone, extra_float_digits, bytea_output); Params is the resolved types of the
// parameters that the plan binds, as text, empty for a simple query and for a statement without
// parameters, so that one text with different parameter types, or with and without parameters, makes
// different entries (R2). PostgreSQL does the same in RevalidateCachedQuery (plancache.c:675): a plan is reused only if the search path still matches
// (SearchPathMatchesCurrentEnvironment, namespace.c:3914) and no catalog change invalidated it.
type Key struct {
	Src            string
	Index          int
	Database       string
	Path           string
	CatalogVersion int64
	Params         string
	Env            string
}

// Cache holds plans by Key, least recently used out first, under a byte budget. A Plan in it is
// read-only: every session that finds it runs the same value. It is safe for concurrent use.
type Cache struct {
	mu    sync.Mutex
	cap   int
	bytes int
	hits  int64
	m     map[Key]*list.Element
	lru   *list.List // front is the most recently used; elements hold *cacheEntry
}

type cacheEntry struct {
	key  Key
	plan *Plan
	size int
}

// NewCache returns an empty cache that holds at most capBytes of accounted bytes.
func NewCache(capBytes int) *Cache {
	return &Cache{cap: capBytes, m: make(map[Key]*list.Element), lru: list.New()}
}

// Reset drops every plan: the database was put in place of another
// (Server.Replace), whose catalog_version may equal one a key holds.
func (c *Cache) Reset() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.m, c.bytes = make(map[Key]*list.Element), 0
	c.lru.Init()
}

// Get returns the plan stored under k and makes it the most recently used.
func (c *Cache) Get(k Key) (*Plan, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e := c.m[k]
	if e == nil {
		return nil, false
	}
	c.lru.MoveToFront(e)
	c.hits++
	return e.Value.(*cacheEntry).plan, true
}

// Put stores p under k, replacing a plan already there, and evicts the least recently used entries
// until the total is within the cap. An entry that costs more than a quarter of the cap is not
// stored, and neither is a plan with a RowLoop or a GoStep: their closures belong to one execution.
func (c *Cache) Put(k Key, p *Plan) {
	size := cost(k, p)
	c.mu.Lock()
	defer c.mu.Unlock()
	if e := c.m[k]; e != nil {
		c.remove(e)
	}
	if size < 0 || size > c.cap/4 {
		return
	}
	for c.bytes+size > c.cap {
		c.remove(c.lru.Back())
	}
	c.m[k] = c.lru.PushFront(&cacheEntry{key: k, plan: p, size: size})
	c.bytes += size
}

func (c *Cache) remove(e *list.Element) {
	ent := c.lru.Remove(e).(*cacheEntry)
	delete(c.m, ent.key)
	c.bytes -= ent.size
}

// replayBytes is the Replay struct of a plan, which the 600 of cost leaves out since the arbiters and the DO UPDATE fields
// and the argument lists, the Set of columns, the list of temporary tables and the Conflict pointer made it 328 bytes (TestCacheBytesTrackHeap).
const replayBytes = 328

// conflictBytes is the Conflict struct of a Replay: two strings and a list.
const conflictBytes = 56

// drivenBytes is the Driven struct of a plan: the relation and the flag, the text of the RETURNING row and the list of its
// arguments.
const drivenBytes = 48

// mergeBytes is the Merge struct of a plan and mergeActBytes each of its actions, without their texts.
const (
	mergeBytes    = 200
	mergeActBytes = 144
)

// cost is the accounted size of the entry: the key's strings, the SQL of the steps, 64 bytes per
// result column and described column, 4 per parameter type, 8 per argument of a step or of a replay text and 600 for the structures (the Plan, the map entry,
// the list element, the entry and the key's headers; measured by TestCacheBytesTrackHeap). It is -1 for a plan that
// must not be stored.
func cost(k Key, p *Plan) int {
	n := len(k.Src) + len(k.Database) + len(k.Path) + len(k.Params) + len(k.Env) + 64*(len(p.Result)+len(p.Described)) + 4*len(p.ParamTypes) + 600
	for _, s := range p.Steps {
		switch s := s.(type) {
		case ExecSQL:
			n += len(s.SQL) + 8*len(s.Args)
		case Materialize:
			n += len(s.SQL) + 8*len(s.Args)
		case FuncScan:
			n += len(s.Select) + len(s.Into) + 8*len(s.Args)
		default:
			return -1
		}
	}
	if r := p.Replay; r != nil {
		n += replayBytes + len(r.Source) + len(r.Cols) + len(r.Row) + len(r.Apply) + len(r.Updated) +
			8*(len(r.SourceArgs)+len(r.RowArgs)+len(r.ApplyArgs)+len(r.UpdatedArgs)) + 2*len(r.Set)
		for _, t := range r.Temps {
			n += 24 + len(t.Name)
		}
		if c := r.Conflict; c != nil {
			n += conflictBytes + len(c.Probe) + len(c.Update) + 8*len(c.UpdateArgs)
		}
	}
	if d := p.Driven; d != nil {
		n += drivenBytes + len(d.Returning) + 8*len(d.ReturnArgs)
	}
	if m := p.Merge; m != nil {
		n += mergeBytes + len(m.Create) + len(m.Fill) + len(m.Unmatched) + 8*(len(m.FillArgs)+len(m.UnmatchedArgs)+len(m.Tables)) + 2*(len(m.Set)+len(m.KeyCols))
		for _, a := range m.Acts {
			n += mergeActBytes + len(a.Row) + len(a.Apply) + len(a.Save) + len(a.Return) + 8*(len(a.RowArgs)+len(a.ApplyArgs)+len(a.ReturnArgs))
		}
	}
	return n
}

// Trim drops every entry and the map's memory, for the reaper to call on a quiet tick: one with no
// more than 1 MiB allocated since the previous tick.
func (c *Cache) Trim() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.m = make(map[Key]*list.Element)
	c.lru.Init()
	c.bytes = 0
}

// Hits is the number of Gets that found a plan, for the tests.
func (c *Cache) Hits() int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.hits
}

// Bytes is the accounted size of the entries.
func (c *Cache) Bytes() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.bytes
}

// Len is the number of entries.
func (c *Cache) Len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.m)
}
