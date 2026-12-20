package main

import (
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
)

// column is one column of a catalog, as Catalog.pm::ParseHeader describes it.
type column struct {
	name, typ    string
	forceNull    bool
	forceNotNull bool
	deflt        *string // BKI_DEFAULT
	arrayDeflt   *string // BKI_ARRAY_DEFAULT
	lookup       string  // BKI_LOOKUP or BKI_LOOKUP_OPT: the catalog
	lookupOpt    bool
}

// indexKey is one key of an index: a column and its operator class.
type indexKey struct{ column, opclass string }

// indexDef is a DECLARE_INDEX, DECLARE_UNIQUE_INDEX or DECLARE_UNIQUE_INDEX_PKEY declaration.
type indexDef struct {
	name            string
	oid             uint32
	unique, primary bool
	method          string
	keys            []indexKey
}

// catalogDef is a CATALOG() declaration with its columns and indexes.
type catalogDef struct {
	name       string
	oid        uint32
	rowTypeOID uint32
	shared     bool
	bootstrap  bool
	columns    []column
	indexes    []indexDef
}

var (
	// Catalog.pm renames C types that the SQL level spells differently.
	renameAttType = map[string]string{
		"int16": "int2", "int32": "int4", "int64": "int8", "Oid": "oid", "NameData": "name",
		"TransactionId": "xid", "XLogRecPtr": "pg_lsn",
	}

	reComment     = regexp.MustCompile(`(?s)/\*.*\*/`)
	reCatalog     = regexp.MustCompile(`^CATALOG\(\s*(\w+),\s*(\d+),\s*(\w+)\s*\)`)
	reRowType     = regexp.MustCompile(`BKI_ROWTYPE_OID\(\s*(\d+),\s*(\w+)\s*\)`)
	reArrayName   = regexp.MustCompile(`(\w+)\[\d*\]`)
	reDefault     = regexp.MustCompile(`BKI_DEFAULT\(['"]?([^'"]+)['"]?\)`)
	reArrayDeflt  = regexp.MustCompile(`BKI_ARRAY_DEFAULT\(['"]?([^'"]+)['"]?\)`)
	reLookup      = regexp.MustCompile(`BKI_LOOKUP(_OPT)?\((\w+)\)`)
	reIndex       = regexp.MustCompile(`^DECLARE_(UNIQUE_)?INDEX(_PKEY)?\(\s*(\w+),\s*(\d+),\s*\w+,\s*(\w+),\s*(\w+)\((.+)\)\s*\)`)
	reIfdefClient = regexp.MustCompile(`^#ifdef\s+EXPOSE_TO_CLIENT_CODE`)
	reTrailSemi   = regexp.MustCompile(`;\s*$`)
	reSpaces      = regexp.MustCompile(`\s+`)
)

// parseHeader ports Catalog.pm::ParseHeader for the parts gencatalog uses: the CATALOG() line, the
// column declarations and the index declarations. It returns nil for a header without a CATALOG()
// line.
func parseHeader(path string) (*catalogDef, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	lines := strings.SplitAfter(string(b), "\n")
	var cat *catalogDef
	declaring, isClient := false, false
	for i := 0; i < len(lines); i++ {
		line := lines[i]
		if strings.HasPrefix(line, "#") {
			if reIfdefClient.MatchString(line) {
				isClient = true
				continue
			}
			if !isClient {
				continue
			}
		}
		if !isClient {
			line = reComment.ReplaceAllString(line, "")
			if strings.Contains(line, "/*") {
				// A comment that continues on the next line: join and look again.
				if i+1 >= len(lines) {
					return nil, fmt.Errorf("%s: ends within C-style comment", path)
				}
				lines[i+1] = line + lines[i+1]
				continue
			}
			line = strings.TrimLeft(strings.TrimSuffix(line, "\n"), " \t\r\f\v")
			line = reTrailSemi.ReplaceAllString(line, "")
			line = reSpaces.ReplaceAllString(line, " ")
		}

		if m := reCatalog.FindStringSubmatch(line); m != nil {
			oid, _ := strconv.ParseUint(m[2], 10, 32)
			cat = &catalogDef{name: m[1], oid: uint32(oid)}
			cat.bootstrap = strings.Contains(line, "BKI_BOOTSTRAP")
			cat.shared = strings.Contains(line, "BKI_SHARED_RELATION")
			if rm := reRowType.FindStringSubmatch(line); rm != nil {
				rt, _ := strconv.ParseUint(rm[1], 10, 32)
				cat.rowTypeOID = uint32(rt)
			}
			declaring = true
		} else if m := reIndex.FindStringSubmatch(line); m != nil && !isClient {
			ix, table, err := parseIndex(m)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", path, err)
			}
			if cat == nil || table != cat.name {
				return nil, fmt.Errorf("%s: index %s is declared on %s", path, ix.name, table)
			}
			cat.indexes = append(cat.indexes, ix)
		} else if isClient {
			if strings.HasPrefix(line, "#endif") {
				isClient = false
			}
		} else if declaring {
			if line == "" || line[0] == '{' {
				continue
			}
			if line[0] == '}' {
				declaring = false
				continue
			}
			c, err := parseColumn(line)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", path, err)
			}
			cat.columns = append(cat.columns, c)
		}
	}
	return cat, nil
}

// parseIndex reads a match of reIndex: the index and the name of the table it is declared on.
func parseIndex(m []string) (indexDef, string, error) {
	oid, _ := strconv.ParseUint(m[4], 10, 32)
	ix := indexDef{name: m[3], oid: uint32(oid), unique: m[1] != "", primary: m[2] != "", method: m[6]}
	for _, k := range strings.Split(m[7], ",") {
		f := strings.Fields(k)
		if len(f) != 2 {
			return ix, "", fmt.Errorf("index %s: cannot parse key %q", m[3], k)
		}
		ix.keys = append(ix.keys, indexKey{column: f[0], opclass: f[1]})
	}
	return ix, m[5], nil
}

func parseColumn(line string) (column, error) {
	f := strings.Fields(line)
	if len(f) < 2 {
		return column{}, fmt.Errorf("parse error: %q", line)
	}
	typ, name, opts := f[0], f[1], f[2:]
	if r, ok := renameAttType[typ]; ok {
		typ = r
	}
	// A C array (name[] or name[digits]) is an SQL array: drop the brackets, prefix the type with _.
	if m := reArrayName.FindStringSubmatch(name); m != nil {
		name = m[1]
		typ = "_" + typ
	}
	c := column{name: name, typ: typ}
	for _, opt := range opts {
		switch {
		case opt == "BKI_FORCE_NULL":
			c.forceNull = true
		case opt == "BKI_FORCE_NOT_NULL":
			c.forceNotNull = true
		case reDefault.MatchString(opt):
			s := reDefault.FindStringSubmatch(opt)[1]
			c.deflt = &s
		case reArrayDeflt.MatchString(opt):
			s := reArrayDeflt.FindStringSubmatch(opt)[1]
			c.arrayDeflt = &s
		case reLookup.MatchString(opt):
			m := reLookup.FindStringSubmatch(opt)
			c.lookup, c.lookupOpt = m[2], m[1] != ""
		default:
			return column{}, fmt.Errorf("unknown or misformatted column option %s on column %s", opt, name)
		}
		if c.forceNull && c.forceNotNull {
			return column{}, fmt.Errorf("%s is forced both null and not null", name)
		}
	}
	return c, nil
}
