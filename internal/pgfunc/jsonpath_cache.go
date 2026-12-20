package pgfunc

import (
	"container/list"
	"regexp"
	"sync"

	"github.com/LeanFoundry/pqlite/internal/pgfmt"
	"github.com/LeanFoundry/pqlite/internal/pgjsonpath"
)

// lru is a small cache of the n most recently used entries.
type lru[K comparable, V any] struct {
	mu    sync.Mutex
	max   int
	index map[K]*list.Element
	order *list.List // the most recent first
}

type lruEntry[K comparable, V any] struct {
	key K
	val V
}

func newLRU[K comparable, V any](max int) *lru[K, V] {
	return &lru[K, V]{max: max, index: map[K]*list.Element{}, order: list.New()}
}

func (c *lru[K, V]) get(k K) (v V, ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.index[k]
	if !ok {
		return v, false
	}
	c.order.MoveToFront(e)
	return e.Value.(*lruEntry[K, V]).val, true
}

func (c *lru[K, V]) put(k K, v V) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if e, ok := c.index[k]; ok {
		e.Value.(*lruEntry[K, V]).val = v
		c.order.MoveToFront(e)
		return
	}
	c.index[k] = c.order.PushFront(&lruEntry[K, V]{k, v})
	if c.order.Len() > c.max {
		last := c.order.Back()
		c.order.Remove(last)
		delete(c.index, last.Value.(*lruEntry[K, V]).key)
	}
}

// jsonPathCacheSize is the number of parsed paths and of compiled expressions that are kept.
const jsonPathCacheSize = 64

// parsedPaths holds the paths that functions run, by their text: a jsonpath is stored as text, so every call parses it.
var parsedPaths = newLRU[string, *pgjsonpath.Path](jsonPathCacheSize)

// parsePath is the tree of the text of a stored jsonpath.
func parsePath(text string) (*pgjsonpath.Path, error) {
	if p, ok := parsedPaths.get(text); ok {
		return p, nil
	}
	p, err := pgjsonpath.Parse(text)
	if err != nil {
		return nil, err
	}
	parsedPaths.put(text, p)
	return p, nil
}

type regexKey struct {
	pattern string
	flags   uint32
}

type regexEntry struct {
	re          *regexp.Regexp
	unsupported string
}

var compiledRegexes = newLRU[regexKey, regexEntry](jsonPathCacheSize)

// compiledRegex is the Go expression of the pattern of a like_regex with its flags, or what makes the Go library
// unable to run it. The path was accepted when it was read, so the pattern has no error.
func compiledRegex(pattern string, flags uint32) (*regexp.Regexp, string) {
	k := regexKey{pattern, flags}
	if e, ok := compiledRegexes.get(k); ok {
		return e.re, e.unsupported
	}
	var e regexEntry
	t, err := pgjsonpath.TranslateRegex(pattern, flags)
	switch {
	case err != nil:
		e.unsupported = err.Error()
	case t.Unsupported != "":
		e.unsupported = t.Unsupported
	default:
		if e.re, err = regexp.Compile(t.Go); err != nil {
			e.unsupported = "an expression that the Go regexp package refuses: " + err.Error()
		}
	}
	compiledRegexes.put(k, e)
	return e.re, e.unsupported
}

type templateEntry struct {
	nodes []pgfmt.FormatNode
	err   error
}

var parsedTemplates = newLRU[string, templateEntry](jsonPathCacheSize)

// datetimeTemplate is the nodes of the template of a .datetime(), in the standard mode, as PostgreSQL's DCH cache
// keeps them, or the error of a bad template.
func datetimeTemplate(tmpl string) ([]pgfmt.FormatNode, error) {
	if e, ok := parsedTemplates.get(tmpl); ok {
		return e.nodes, e.err
	}
	var e templateEntry
	e.nodes, e.err = pgfmt.ParseDatetimeFormat(tmpl, true)
	parsedTemplates.put(tmpl, e)
	return e.nodes, e.err
}
