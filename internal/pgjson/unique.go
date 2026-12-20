package pgjson

import "github.com/LeanFoundry/pqlite/internal/pgerr"

// ValidateUnique is json_validate (json.c:1819) with check_unique_keys and throw_error: nil if the text is a JSON
// document in which no object has a key twice, 22P02 and the like if it is not a document, and 22030 "duplicate JSON
// object key value" for a repeated key. The whole document is read first, as PostgreSQL does, so a syntax error
// after a repeated key is the one that is reported. Every object is checked against its own keys.
func ValidateUnique(text string) error {
	var stack []map[string]struct{}
	dup := false
	sem := &Sem{
		ObjectStart: func() error { stack = append(stack, map[string]struct{}{}); return nil },
		ObjectEnd:   func() error { stack = stack[:len(stack)-1]; return nil },
		ObjectFieldStart: func(fname string, _ bool) error {
			keys := stack[len(stack)-1]
			if _, ok := keys[fname]; ok {
				dup = true
			}
			keys[fname] = struct{}{}
			return nil
		},
	}
	if err := NewLex(text, true).Parse(sem); err != nil {
		return err
	}
	if dup {
		return pgerr.New(pgerr.DuplicateJsonObjectKeyValue, "duplicate JSON object key value")
	}
	return nil
}
