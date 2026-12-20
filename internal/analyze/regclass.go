package analyze

import (
	"context"
	"strings"
	"unicode/utf8"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// regclassIn is regclassin (regproc.c:882) for a text that is a name: stringToQualifiedNameList,
// makeRangeVarFromNameList (namespace.c:3557) and RangeVarGetRelid with missing_ok, which finds the
// relation on the search path or in the schema the name gives. The errors carry no position: the caller
// puts the constant's, as the position callback of stringTypeDatum does.
func (p *pstate) regclassIn(text string) (uint32, error) {
	names, ok := SplitIdentifierString(text, '.')
	if !ok || len(names) == 0 { // stringToQualifiedNameList, regproc.c:1797
		return 0, pgerr.New(pgerr.InvalidName, "invalid name syntax")
	}
	schema, rel, err := p.relationName(names)
	if err != nil {
		return 0, err
	}
	var id uint32
	if len(names) == 1 || schema != "" { // a schema named "" is none that exists
		if id, err = p.lookupRelation(schema, rel); err != nil {
			return 0, err
		}
	}
	if id == 0 {
		return 0, pgerr.New(pgerr.UndefinedTable, `relation "%s" does not exist`, strings.Join(names, "."))
	}
	return id, nil
}

// relationName is makeRangeVarFromNameList (namespace.c:3557) and the catalog name check of
// RangeVarGetRelidExtended (namespace.c:462): the schema and the relation that names give, the schema
// empty when there is none.
func (p *pstate) relationName(names []string) (schema, rel string, err error) {
	switch len(names) {
	case 1:
		return "", names[0], nil
	case 2:
		return names[0], names[1], nil
	case 3:
		if names[0] != p.Database {
			return "", "", pgerr.New(pgerr.FeatureNotSupported, `cross-database references are not implemented: "%s.%s.%s"`, names[0], names[1], names[2])
		}
		return names[1], names[2], nil
	}
	return "", "", pgerr.New(pgerr.SyntaxError, "improper relation name (too many dotted names): %s", strings.Join(names, "."))
}

// TextRegclass is text_regclass (regproc.c:1774), the function that casts text to regclass at run time
// (pg_proc 1079): textToQualifiedNameList (varlena.c:3530) and RangeVarGetRelid without missing_ok, so a
// schema or a relation that does not exist is an error here and not an invalid name.
func (a *Analyzer) TextRegclass(ctx context.Context, text string) (uint32, error) {
	p := a.state(ctx, "", nil, ExprKindSelectTarget)
	names, ok := SplitIdentifierString(text, '.')
	if !ok || len(names) == 0 { // textToQualifiedNameList, varlena.c:3541
		return 0, pgerr.New(pgerr.InvalidName, "invalid name syntax")
	}
	schema, rel, err := p.relationName(names)
	if err != nil {
		return 0, err
	}
	var id uint32
	if len(names) > 1 {
		// RangeVarGetRelidExtended (namespace.c:526): LookupExplicitNamespace fails for a missing schema.
		nsp, err := p.Cat.LookupExplicitNamespace(ctx, p.Path, schema)
		if err != nil {
			return 0, err
		}
		c, err := p.Cat.ClassByName(ctx, rel, nsp)
		if err != nil {
			return 0, err
		}
		if c != nil {
			id = c.OID
		}
	} else if id, err = p.Cat.RelationID(ctx, p.Path, "", rel); err != nil {
		return 0, err
	}
	if id == 0 { // namespace.c:626
		if len(names) > 1 {
			return 0, pgerr.New(pgerr.UndefinedTable, `relation "%s.%s" does not exist`, schema, rel)
		}
		return 0, pgerr.New(pgerr.UndefinedTable, `relation "%s" does not exist`, rel)
	}
	return id, nil
}

// SplitIdentifierString is SplitIdentifierString (varlena.c:3588): the names in s, which sep
// separates. A name is double-quoted with "" for a quote, or unquoted and then folded to lower case; both
// are cut to 63 bytes. Spaces may surround a name. An empty s has no names.
func SplitIdentifierString(s string, sep byte) ([]string, bool) {
	skip := func(i int) int {
		for i < len(s) && scannerIsSpace(s[i]) {
			i++
		}
		return i
	}
	i := skip(0)
	if i == len(s) {
		return nil, true
	}
	var names []string
	for {
		var name string
		if s[i] == '"' {
			var b strings.Builder
			i++
			for {
				j := strings.IndexByte(s[i:], '"')
				if j < 0 {
					return nil, false // mismatched quotes
				}
				b.WriteString(s[i : i+j])
				i += j + 1
				if i < len(s) && s[i] == '"' {
					b.WriteByte('"')
					i++
					continue
				}
				break
			}
			name = b.String()
		} else {
			j := i
			for j < len(s) && s[j] != sep && !scannerIsSpace(s[j]) {
				j++
			}
			if j == i {
				return nil, false // an empty unquoted name
			}
			name = downcase(s[i:j])
			i = j
		}
		names = append(names, clipName(name))
		i = skip(i)
		switch {
		case i == len(s):
			return names, true
		case s[i] == sep:
			i = skip(i + 1) // another name must follow
			if i == len(s) {
				return nil, false
			}
		default:
			return nil, false
		}
	}
}

// scannerIsSpace is scanner_isspace (scansup.c:117): the spaces of the SQL scanner.
func scannerIsSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f'
}

// downcase is downcase_truncate_identifier (scansup.c:37) without the truncation: ASCII letters fold, as
// in a UTF-8 database.
func downcase(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'A' && r <= 'Z' {
			return r + 'a' - 'A'
		}
		return r
	}, s)
}

// clipName is truncate_identifier (scansup.c:93): s cut to the 63 bytes of a name, not inside a character.
func clipName(s string) string {
	const maxName = 63
	if len(s) <= maxName {
		return s
	}
	n := maxName
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}
