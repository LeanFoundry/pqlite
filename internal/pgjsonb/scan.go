package pgjsonb

import (
	"strings"

	"github.com/LeanFoundry/pqlite/internal/pgjson"
)

// The scanners below read the top level of the text of a stored jsonb and skip what they do not need, so that a
// lookup of one key costs a pass over the bytes and builds no tree (D4 of the plan). They give what Decode and the
// methods of Value give, on the same trust: the text is canonical, so the pairs of an object are in key order, and the
// text of a sub-value is its canonical text. They also read plain JSON text, with white space and any escapes.
//
// Each returns ok false for a text that it finds is not well formed; the caller then falls back to Decode, which
// reports it. A scanner stops at the value it looks for, so it does not see a fault after it.

// ScanField is Value.Field on the text of doc: the text of the value of key, found false for a missing key and for a
// value that is not an object.
func ScanField(doc, key string) (raw string, found, ok bool) {
	i := skipSpace(doc, 0)
	if i >= len(doc) {
		return "", false, false
	}
	if doc[i] != '{' {
		return "", false, startsValue(doc[i])
	}
	start, found, ok := objectField(doc, i, key)
	if !ok || !found {
		return "", false, ok
	}
	return valueAt(doc, start)
}

// ScanElement is Value.Element on the text of doc: the text of element i (a negative one counts from the end), found
// false for an index out of range and for an object. A scalar is an array of one element, itself.
func ScanElement(doc string, i int32) (raw string, found, ok bool) {
	p := skipSpace(doc, 0)
	if p >= len(doc) {
		return "", false, false
	}
	switch doc[p] {
	case '{':
		return "", false, true
	case '[':
		start, found, ok := arrayElement(doc, p, i)
		if !ok || !found {
			return "", false, ok
		}
		return valueAt(doc, start)
	}
	if i != 0 && i != -1 {
		return "", false, true
	}
	return valueAt(doc, p)
}

// ScanPath is Value.Path on the text of doc: the text of the value that path names. An element of the path is a key
// for an object and an integer for an array.
func ScanPath(doc string, path []string) (raw string, found, ok bool) {
	p := skipSpace(doc, 0)
	if p >= len(doc) {
		return "", false, false
	}
	// cur runs from the start of the value that the path has reached to the end of doc; only the last one is delimited.
	cur := doc[p:]
	for _, el := range path {
		var start int
		switch cur[0] {
		case '{':
			start, found, ok = objectField(cur, 0, el)
		case '[':
			n, isInt := pgjson.PathIndex(el)
			if !isInt {
				return "", false, true
			}
			start, found, ok = arrayElement(cur, 0, int32(n))
		default:
			return "", false, startsValue(cur[0])
		}
		if !ok || !found {
			return "", false, ok
		}
		cur = cur[start:]
	}
	return valueAt(cur, 0)
}

// ScanExists is Exists on the text of doc for the keys: with all, whether every key exists, and else whether any
// does. No key is false with any and true with all.
func ScanExists(doc string, keys []string, all bool) (res, ok bool) {
	p := skipSpace(doc, 0)
	if p >= len(doc) {
		return false, false
	}
	switch doc[p] {
	case '{':
		for _, k := range keys {
			_, found, ok := objectField(doc, p, k)
			if !ok {
				return false, false
			}
			if found != all {
				return found, true
			}
		}
		return all, true
	case '[':
		return arrayExists(doc, p, keys, all)
	case '"':
		end := skipString(doc, p)
		if end < 0 {
			return false, false
		}
		for _, k := range keys {
			if (tokenKey(doc[p:end]) == k) != all {
				return !all, true
			}
		}
		return all, true
	}
	if skipValue(doc, p) < 0 {
		return false, false
	}
	return all && len(keys) == 0, true
}

// RawText is the text of ->> and #>> for the text of a value: the characters of a string, the text itself for any
// other kind, and ok false for a jsonb null.
func RawText(raw string) (s string, ok bool) {
	switch raw[0] {
	case 'n':
		return "", false
	case '"':
		return tokenKey(raw), true
	}
	return raw, true
}

// startsValue says whether c begins a value that is not an object: the ok of ScanField for one.
func startsValue(c byte) bool {
	return c == '[' || c == '"' || c == '-' || c >= '0' && c <= '9' || c == 't' || c == 'f' || c == 'n'
}

// valueAt is the text of the value that begins at s[i]; ok false if it does not end.
func valueAt(s string, i int) (raw string, found, ok bool) {
	end := skipValue(s, i)
	if end < 0 {
		return "", false, false
	}
	return s[i:end], true, true
}

// objectField is the index of the value of key in the object that begins at s[i], with the early exit that the key order
// allows. The value is not delimited.
func objectField(s string, i int, key string) (start int, found, ok bool) {
	i = skipSpace(s, i+1)
	if i >= len(s) {
		return 0, false, false
	}
	if s[i] == '}' {
		return 0, false, true
	}
	for {
		if s[i] != '"' {
			return 0, false, false
		}
		e := skipString(s, i)
		if e < 0 {
			return 0, false, false
		}
		c := comparePairKeys(tokenKey(s[i:e]), key)
		i = skipSpace(s, e)
		if i >= len(s) || s[i] != ':' {
			return 0, false, false
		}
		i = skipSpace(s, i+1)
		switch {
		case c == 0:
			return i, true, i < len(s)
		case c > 0:
			return 0, false, true // the keys that follow are greater
		}
		end := skipValue(s, i)
		if end < 0 {
			return 0, false, false
		}
		i = skipSpace(s, end)
		if i >= len(s) {
			return 0, false, false
		}
		switch s[i] {
		case '}':
			return 0, false, true
		case ',':
			i = skipSpace(s, i+1)
			if i >= len(s) {
				return 0, false, false
			}
		default:
			return 0, false, false
		}
	}
}

// eachElement calls f with the index of each element of the array that begins at s[i], until f says stop; it reports
// false for a text that is not well formed.
func eachElement(s string, i int, f func(start int) (stop bool)) (ok bool) {
	i = skipSpace(s, i+1)
	if i >= len(s) {
		return false
	}
	if s[i] == ']' {
		return true
	}
	for {
		if f(i) {
			return true
		}
		end := skipValue(s, i)
		if end < 0 {
			return false
		}
		i = skipSpace(s, end)
		if i >= len(s) {
			return false
		}
		switch s[i] {
		case ']':
			return true
		case ',':
			i = skipSpace(s, i+1)
		default:
			return false
		}
	}
}

// arrayElement is the index of element idx of the array that begins at s[i]. The element is not delimited.
func arrayElement(s string, i int, idx int32) (start int, found, ok bool) {
	n := int64(idx)
	if n < 0 {
		var count int64
		if !eachElement(s, i, func(int) bool { count++; return false }) {
			return 0, false, false
		}
		if n += count; n < 0 {
			return 0, false, true
		}
	}
	var at int64
	ok = eachElement(s, i, func(p int) bool {
		if at == n {
			start, found = p, true
			return true
		}
		at++
		return false
	})
	return start, found, ok
}

// arrayExists is Exists for the array that begins at s[i], in one pass: a string element that is a key.
func arrayExists(s string, i int, keys []string, all bool) (res, ok bool) {
	seen := make([]bool, len(keys))
	left := len(keys)
	bad := false
	ok = eachElement(s, i, func(start int) bool {
		if s[start] != '"' {
			return false
		}
		end := skipString(s, start)
		if end < 0 {
			bad = true
			return true
		}
		el := tokenKey(s[start:end])
		for j, k := range keys {
			if k == el && !seen[j] {
				seen[j] = true
				left--
			}
		}
		return !all && left < len(keys) || all && left == 0
	})
	if !ok || bad {
		return false, false
	}
	if all {
		return left == 0, true
	}
	return left < len(keys), true
}

// tokenKey is the text of a string token with its quotes: the characters, with the escapes read.
func tokenKey(tok string) string {
	if strings.IndexByte(tok, '\\') < 0 {
		return tok[1 : len(tok)-1]
	}
	if v := Decode(tok); v != nil && v.Kind == KindString {
		return v.Str
	}
	return ""
}

func skipSpace(s string, i int) int {
	for i < len(s) && (s[i] == ' ' || s[i] == '\n' || s[i] == '\t' || s[i] == '\r') {
		i++
	}
	return i
}

// skipString is the index after the string token that begins at s[i], or -1 if it does not end.
func skipString(s string, i int) int {
	for j := i + 1; j < len(s); {
		k := strings.IndexByte(s[j:], '"')
		if k < 0 {
			return -1
		}
		k += j
		// The quote ends the string unless an odd number of backslashes come before it.
		b := 0
		for k-1-b > i && s[k-1-b] == '\\' {
			b++
		}
		if b%2 == 0 {
			return k + 1
		}
		j = k + 1
	}
	return -1
}

// skipValue is the index after the value that begins at s[i], or -1 for a text that is not well formed.
func skipValue(s string, i int) int {
	if i >= len(s) {
		return -1
	}
	switch s[i] {
	case '"':
		return skipString(s, i)
	case '{', '[':
		depth := 0
		for ; i < len(s); i++ {
			switch s[i] {
			case '"':
				if i = skipString(s, i); i < 0 {
					return -1
				}
				i--
			case '{', '[':
				depth++
			case '}', ']':
				if depth--; depth == 0 {
					return i + 1
				}
			}
		}
		return -1
	case ',', '}', ']', ':':
		return -1
	}
	j := i
	for j < len(s) && s[j] != ',' && s[j] != '}' && s[j] != ']' && s[j] != ' ' && s[j] != '\n' && s[j] != '\t' && s[j] != '\r' {
		j++
	}
	return j
}
