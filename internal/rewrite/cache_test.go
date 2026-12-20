package rewrite_test

import (
	"fmt"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgtypes"
	"github.com/LeanFoundry/pqlite/internal/rewrite"
)

// plan returns a cacheable plan of one ExecSQL of n bytes and one column.
func plan(n int) *rewrite.Plan {
	return &rewrite.Plan{
		Steps:  []rewrite.Step{rewrite.ExecSQL{SQL: strings.Repeat("x", n), Returns: true}},
		Result: []rewrite.Column{{Name: "c"}},
		Tag:    "SELECT",
	}
}

func key(src string) rewrite.Key {
	return rewrite.Key{Src: src, Index: 0, Database: "postgres", Path: "11,2200", CatalogVersion: 7, Env: "ISO, MDY|postgres|UTC|1|hex"}
}

// cost is the price of plan(n) under key(src), by the rule of Cache.
func cost(src string, n int) int {
	k := key(src)
	return len(k.Src) + len(k.Database) + len(k.Path) + len(k.Env) + n + 64 + 600
}

func TestCacheHitAndMiss(t *testing.T) {
	c := rewrite.NewCache(1 << 20)
	k := key("SELECT 1")
	if _, ok := c.Get(k); ok {
		t.Fatal("hit on an empty cache")
	}
	p := plan(10)
	c.Put(k, p)
	got, ok := c.Get(k)
	if !ok || got != p {
		t.Fatalf("Get = %p, %v; want %p, true", got, ok, p)
	}
	if c.Hits() != 1 {
		t.Errorf("Hits = %d, want 1", c.Hits())
	}
}

// Each field of the key makes a different entry (D10, R16).
func TestCacheMissOnEachKeyField(t *testing.T) {
	c := rewrite.NewCache(1 << 20)
	base := key("SELECT 1")
	c.Put(base, plan(10))
	for name, mod := range map[string]func(k *rewrite.Key){
		"Src":            func(k *rewrite.Key) { k.Src = "SELECT 2" },
		"Index":          func(k *rewrite.Key) { k.Index = 1 },
		"Database":       func(k *rewrite.Key) { k.Database = "other" },
		"Path":           func(k *rewrite.Key) { k.Path = "11" },
		"CatalogVersion": func(k *rewrite.Key) { k.CatalogVersion++ },
		"Params":         func(k *rewrite.Key) { k.Params = "23," },
		"Env":            func(k *rewrite.Key) { k.Env = "ISO, MDY|postgres|UTC|0|hex" },
	} {
		k := base
		mod(&k)
		if _, ok := c.Get(k); ok {
			t.Errorf("hit with a different %s", name)
		}
	}
	if _, ok := c.Get(base); !ok {
		t.Error("the entry is gone")
	}
}

// The same text under different parameter types is two entries (R2).
func TestKeyParams(t *testing.T) {
	c := rewrite.NewCache(1 << 20)
	a, b := key("SELECT $1"), key("SELECT $1")
	a.Params, b.Params = "23,", "25,"
	pa, pb := plan(10), plan(10)
	c.Put(a, pa)
	c.Put(b, pb)
	if c.Len() != 2 {
		t.Fatalf("Len = %d, want 2", c.Len())
	}
	if got, _ := c.Get(a); got != pa {
		t.Errorf("Get(int4) = %p, want %p", got, pa)
	}
	if got, _ := c.Get(b); got != pb {
		t.Errorf("Get(text) = %p, want %p", got, pb)
	}
}

// A plan costs 4 bytes per parameter type and 8 per argument of its steps, and its key the text of Params.
func TestCostCountsParams(t *testing.T) {
	c := rewrite.NewCache(1 << 20)
	k := key("a")
	k.Params = "23,25,"
	p := plan(10)
	p.ParamTypes = []uint32{23, 25}
	p.Steps = []rewrite.Step{rewrite.ExecSQL{SQL: strings.Repeat("x", 10), Args: []rewrite.ArgRef{{Param: 1}, {Param: 2}, {Param: 1}}, Returns: true}}
	c.Put(k, p)
	if want := cost("a", 10) + len(k.Params) + 4*2 + 8*3; c.Bytes() != want {
		t.Errorf("Bytes = %d, want %d", c.Bytes(), want)
	}
}

// The least recently used entry goes first, and a Get makes an entry recent.
func TestCacheEvictionOrder(t *testing.T) {
	// Room for four entries of cost(.., 100), not five; one entry is under a quarter of the cap.
	per := cost("a", 100)
	c := rewrite.NewCache(4*per + per/2)
	for _, s := range []string{"a", "b", "c", "d"} {
		c.Put(key(s), plan(100))
	}
	if _, ok := c.Get(key("a")); !ok { // a is now the most recent; b the oldest
		t.Fatal("a missing")
	}
	c.Put(key("e"), plan(100))
	for s, want := range map[string]bool{"a": true, "b": false, "c": true, "d": true, "e": true} {
		if _, ok := c.Get(key(s)); ok != want {
			t.Errorf("entry %s present = %v, want %v", s, ok, want)
		}
	}
}

func TestCacheNeverAboveCap(t *testing.T) {
	const capBytes = 8 << 10
	c := rewrite.NewCache(capBytes)
	for i := range 500 {
		c.Put(key(fmt.Sprint("q", i)), plan(i*7%600))
		if c.Bytes() > capBytes {
			t.Fatalf("after %d puts the cache holds %d bytes, cap %d", i+1, c.Bytes(), capBytes)
		}
	}
	if c.Len() == 0 {
		t.Error("nothing is cached")
	}
}

func TestCacheEntryAboveQuarterIsNotStored(t *testing.T) {
	c := rewrite.NewCache(4 * cost("a", 100))
	c.Put(key("a"), plan(100)) // exactly a quarter: stored
	if _, ok := c.Get(key("a")); !ok {
		t.Error("an entry of a quarter of the cap is not stored")
	}
	c.Put(key("b"), plan(101))
	if _, ok := c.Get(key("b")); ok {
		t.Error("an entry above a quarter of the cap is stored")
	}
}

// A plan with a Go step is not stored: its closures belong to one execution.
func TestCacheGoStepsAreNotStored(t *testing.T) {
	c := rewrite.NewCache(1 << 20)
	loop := &rewrite.Plan{Steps: []rewrite.Step{rewrite.RowLoop{Each: func(*rewrite.ExecCtx, []pgtypes.Datum) error { return nil }}}}
	gostep := &rewrite.Plan{Steps: []rewrite.Step{rewrite.GoStep{Run: func(*rewrite.ExecCtx) error { return nil }}}}
	c.Put(key("loop"), loop)
	c.Put(key("go"), gostep)
	if c.Len() != 0 {
		t.Errorf("Len = %d, want 0", c.Len())
	}
}

// A second Put under a key replaces the plan and the cost.
func TestCachePutReplaces(t *testing.T) {
	c := rewrite.NewCache(1 << 20)
	c.Put(key("a"), plan(10))
	p := plan(500)
	c.Put(key("a"), p)
	if got, _ := c.Get(key("a")); got != p {
		t.Error("the old plan is still cached")
	}
	if c.Len() != 1 || c.Bytes() != cost("a", 500) {
		t.Errorf("Len = %d, Bytes = %d; want 1, %d", c.Len(), c.Bytes(), cost("a", 500))
	}
}

func TestCacheTrim(t *testing.T) {
	c := rewrite.NewCache(1 << 20)
	c.Put(key("a"), plan(10))
	c.Trim()
	if c.Len() != 0 || c.Bytes() != 0 {
		t.Errorf("after Trim Len = %d, Bytes = %d", c.Len(), c.Bytes())
	}
	if _, ok := c.Get(key("a")); ok {
		t.Error("hit after Trim")
	}
	c.Put(key("b"), plan(10)) // still usable
	if _, ok := c.Get(key("b")); !ok {
		t.Error("miss after Put following Trim")
	}
}

// A plan with a Replay costs the struct, the text of Source, Cols, Row, Apply and Updated, and 8 bytes for each of the arguments of
// Source, Row, Apply and Updated as well; its Conflict the struct, the text of Probe and Update, and 8 bytes for each of the arguments.
func TestCacheCountsReplay(t *testing.T) {
	c := rewrite.NewCache(1 << 20)
	p := plan(10)
	p.Replay = &rewrite.Replay{Source: strings.Repeat("s", 100), Cols: strings.Repeat("c", 20), Row: strings.Repeat("r", 300), Apply: strings.Repeat("a", 40), Updated: strings.Repeat("u", 50),
		SourceArgs: make([]rewrite.ArgRef, 3), RowArgs: make([]rewrite.ArgRef, 2), ApplyArgs: make([]rewrite.ArgRef, 1), UpdatedArgs: make([]rewrite.ArgRef, 4),
		Conflict: &rewrite.Conflict{Probe: strings.Repeat("p", 60), Update: strings.Repeat("v", 80), UpdateArgs: make([]rewrite.ArgRef, 5)}}
	c.Put(key("a"), p)
	if want := cost("a", 10) + 328 + 100 + 20 + 300 + 40 + 50 + 8*(3+2+1+4) + 56 + 60 + 80 + 8*5; c.Bytes() != want {
		t.Errorf("Bytes = %d, want %d", c.Bytes(), want)
	}
}

// A plan with a Driven costs the struct, the text of Returning and 8 bytes for each of its arguments, and the Set of a
// Replay 2 bytes for each column.
func TestCacheCountsDriven(t *testing.T) {
	c := rewrite.NewCache(1 << 20)
	p := plan(10)
	p.Replay = &rewrite.Replay{Set: make([]int16, 5)}
	p.Driven = &rewrite.Driven{Returning: strings.Repeat("r", 70), ReturnArgs: make([]rewrite.ArgRef, 3)}
	c.Put(key("a"), p)
	if want := cost("a", 10) + 328 + 2*5 + 48 + 70 + 8*3; c.Bytes() != want {
		t.Errorf("Bytes = %d, want %d", c.Bytes(), want)
	}
}

// The accounted bytes follow the heap the cache holds: filled with small plans, the heap grows by
// at most 1.3 times Bytes. The cap would otherwise promise 4 MB and hold far more.
func TestCacheBytesTrackHeap(t *testing.T) {
	trackHeap(t, func(c *rewrite.Cache, i int) {
		src := fmt.Sprintf("SELECT %d", i)
		k := rewrite.Key{Src: src, Database: strings.Clone("postgres"), Path: strings.Clone("11,2200"), CatalogVersion: 7, Env: strings.Clone("ISO, MDY|postgres|UTC|1|hex")}
		c.Put(k, &rewrite.Plan{
			Steps:  []rewrite.Step{rewrite.ExecSQL{SQL: strings.Clone(src), Returns: true}},
			Result: []rewrite.Column{{Name: strings.Clone("?column?"), Type: 23, TypLen: 4}},
			Tag:    "SELECT",
			Replay: &rewrite.Replay{Source: strings.Clone(src), Cols: strings.Clone("v1, tid"), Row: strings.Clone(src), Apply: strings.Clone(src)},
		})
	})
}

// The same for plans of statements with parameters: a Params in the key, parameter types and arguments.
func TestCacheBytesTrackHeapParams(t *testing.T) {
	trackHeap(t, func(c *rewrite.Cache, i int) {
		src := fmt.Sprintf("SELECT $1 + %d, $2", i)
		k := rewrite.Key{Src: src, Database: strings.Clone("postgres"), Path: strings.Clone("11,2200"), CatalogVersion: 7, Params: strings.Clone("23,25,"), Env: strings.Clone("ISO, MDY|postgres|UTC|1|hex")}
		c.Put(k, &rewrite.Plan{
			Steps:      []rewrite.Step{rewrite.ExecSQL{SQL: strings.Clone(src), Args: []rewrite.ArgRef{{Param: 1}, {Param: 2}}, Returns: true}},
			Result:     []rewrite.Column{{Name: strings.Clone("?column?"), Type: 23, TypLen: 4}, {Name: strings.Clone("?column?"), Type: 25, TypLen: -1}},
			ParamTypes: []uint32{23, 25},
			Tag:        "SELECT",
			Replay:     &rewrite.Replay{Source: strings.Clone(src), Cols: strings.Clone("v1, tid"), Row: strings.Clone(src), Apply: strings.Clone(src)},
		})
	})
}

// The same for the plan of a MERGE, which has a Merge and no steps.
func TestCacheBytesTrackHeapMerge(t *testing.T) {
	trackHeap(t, func(c *rewrite.Cache, i int) {
		src := fmt.Sprintf("MERGE INTO t USING s ON true WHEN MATCHED THEN DELETE -- %d", i)
		k := rewrite.Key{Src: src, Database: strings.Clone("postgres"), Path: strings.Clone("11,2200"), CatalogVersion: 7, Env: strings.Clone("ISO, MDY|postgres|UTC|1|hex")}
		c.Put(k, &rewrite.Plan{
			Tag: "MERGE",
			Merge: &rewrite.Merge{
				Create: strings.Clone("tid, act, v1"), Fill: strings.Clone(src), FillArgs: []rewrite.ArgRef{{Param: 1}},
				Acts: []rewrite.MergeAct{
					{Cmd: 3, Row: strings.Clone(src), Apply: strings.Clone(src), RowArgs: []rewrite.ArgRef{{Param: 1}}},
					{Cmd: 4, Apply: strings.Clone(src)},
				},
			},
		})
	})
}

// trackHeap puts 40000 plans through put, far more than the cap holds, and checks the heap against Bytes.
func trackHeap(t *testing.T, put func(c *rewrite.Cache, i int)) {
	c := rewrite.NewCache(4 << 20)
	heap := func() uint64 {
		runtime.GC()
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		return m.HeapAlloc
	}
	before := heap()
	for i := range 40000 {
		put(c, i)
	}
	grown := heap() - before
	ratio := float64(grown) / float64(c.Bytes())
	t.Logf("%d entries, Bytes %d, heap grew %d, ratio %.2f", c.Len(), c.Bytes(), grown, ratio)
	if ratio > 1.3 {
		t.Errorf("the heap grew %.2f times the accounted bytes, want at most 1.3", ratio)
	}
	runtime.KeepAlive(c)
}

// Many goroutines Get and Put the same small set of keys. Run it with -race where cgo is available.
func TestCacheConcurrent(t *testing.T) {
	const capBytes = 4 << 10
	c := rewrite.NewCache(capBytes)
	var wg sync.WaitGroup
	for g := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range 2000 {
				k := key(fmt.Sprint("q", (g+i)%40))
				if _, ok := c.Get(k); !ok {
					c.Put(k, plan(i%200))
				}
				if i%500 == 0 {
					c.Trim()
				}
			}
		}()
	}
	wg.Wait()
	if c.Bytes() > capBytes {
		t.Errorf("Bytes = %d, cap %d", c.Bytes(), capBytes)
	}
}
