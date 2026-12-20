package plpgsql

// Reserved PL/pgSQL keywords from PostgreSQL 18.7 pl_reserved_kwlist.h.
// Unquoted occurrences of these words are always keywords and cannot be used
// as variable names, labels, or INTO targets.
var reservedKeywords = map[string]struct{}{
	"all":     {},
	"begin":   {},
	"by":      {},
	"case":    {},
	"declare": {},
	"else":    {},
	"end":     {},
	"execute": {},
	"for":     {},
	"foreach": {},
	"from":    {},
	"if":      {},
	"in":      {},
	"into":    {},
	"loop":    {},
	"not":     {},
	"null":    {},
	"or":      {},
	"strict":  {},
	"then":    {},
	"to":      {},
	"using":   {},
	"when":    {},
	"while":   {},
}

func isReservedKeyword(s string) bool {
	_, ok := reservedKeywords[s]
	return ok
}
