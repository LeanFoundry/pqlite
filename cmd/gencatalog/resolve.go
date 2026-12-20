package main

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// typeLengths returns typlen by typname for the rows of pg_type, array types included.
func typeLengths(src *source) (map[string]string, error) {
	if src == nil {
		return nil, fmt.Errorf("no pg_type")
	}
	m := map[string]string{}
	for _, row := range src.rows {
		m[row.fields["typname"]] = row.fields["typlen"]
	}
	return m, nil
}

// columns returns the column list of a catalog with nullability and resolved defaults.
//
// Nullability is bootstrap.c::DefineAttr, which genbki.pl::morph_row_for_pgattr repeats: a column
// is NOT NULL if BKI_FORCE_NOT_NULL says so, or if it and all columns before it are fixed width and
// not null, unless BKI_FORCE_NULL says otherwise.
func columns(def *catalogDef, types map[string]string, catalogs map[string]bool, lk lookups) ([]col, error) {
	var cols []col
	priorFixedWidth := true
	for _, c := range def.columns {
		tl, ok := types[c.typ]
		if !ok && catalogs[strings.TrimPrefix(c.typ, "_")] {
			// Row types of catalogs, and arrays of them, are variable width. initdb creates them
			// after the bootstrap catalogs.
			tl, ok = "-1", true
		}
		if !ok {
			return nil, fmt.Errorf("%s.%s: no pg_type row for type %s", def.name, c.name, c.typ)
		}
		fixed := tl == "NAMEDATALEN"
		if !fixed {
			n, err := strconv.Atoi(tl)
			if err != nil {
				return nil, fmt.Errorf("%s.%s: typlen %q of %s", def.name, c.name, tl, c.typ)
			}
			fixed = n > 0
		}
		notNull := c.forceNotNull || (!c.forceNull && priorFixedWidth && fixed)
		priorFixedWidth = priorFixedWidth && notNull && fixed

		out := col{Name: c.name, Type: c.typ, NotNull: notNull}
		if c.deflt != nil {
			text, err := resolveColumn(c, *c.deflt, lk)
			if err != nil {
				return nil, fmt.Errorf("%s.%s default: %w", def.name, c.name, err)
			}
			v := finalValue(text)
			out.Default = &v
		}
		cols = append(cols, out)
	}
	return cols, nil
}

// finalValue ports genbki.pl::print_bki_insert's folding: a lone \0 is the empty string (it is a NUL
// character in C code), and _null_ is NULL.
func finalValue(s string) val {
	if s == `\0` {
		return val{}
	}
	if s == "_null_" {
		return val{Null: true}
	}
	return val{S: s}
}

// resolveColumn replaces the names in a column's value by oids, as genbki.pl does for a column
// with BKI_LOOKUP. An oidvector or _oid column holds a list of names.
func resolveColumn(c column, text string, lk lookups) (string, error) {
	if c.lookup == "" {
		return text, nil
	}
	list := func(names []string, sep string) (string, error) {
		oids := make([]string, len(names))
		for i, n := range names {
			var err error
			if oids[i], err = lk.oid(c.lookup, c.lookupOpt, n); err != nil {
				return "", err
			}
		}
		return strings.Join(oids, sep), nil
	}
	switch c.typ {
	case "oidvector":
		return list(strings.Fields(text), " ")
	case "_oid":
		if text == "_null_" {
			return text, nil
		}
		text = strings.NewReplacer("{", "", "}", "").Replace(text)
		var names []string
		if text != "" {
			names = strings.Split(text, ",")
		}
		s, err := list(names, ",")
		return "{" + s + "}", err
	}
	return lk.oid(c.lookup, c.lookupOpt, text)
}

// resolveRow ports the per-row work of genbki.pl: it rejects unknown fields, assigns a missing oid,
// resolves lookups and collects the OID symbol of the row.
func resolveRow(def *catalogDef, row *datRow, lk lookups, next *int) ([]val, []symbol, error) {
	known := map[string]bool{}
	for _, c := range def.columns {
		known[c.name] = true
	}
	var keys []string
	for k := range row.fields {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		switch k {
		case "oid_symbol", "array_type_oid", "descr":
		default:
			if !known[k] {
				return nil, nil, fmt.Errorf("unrecognized field name %q in %s.dat line %d", k, def.name, row.line)
			}
		}
	}

	out := make([]val, len(def.columns))
	oid := row.fields["oid"]
	for i, c := range def.columns {
		text, ok := row.fields[c.name]
		if c.name == "oid" && !ok {
			// assign_next_oid
			if *next >= firstUnpinnedObjectId {
				return nil, nil, fmt.Errorf("genbki OID counter for %s reached %d, overrunning FirstUnpinnedObjectId", def.name, *next)
			}
			text = strconv.Itoa(*next)
			*next++
			oid = text
		}
		text, err := resolveColumn(c, text, lk)
		if err != nil {
			return nil, nil, fmt.Errorf("%w in %s.dat field %s line %d", err, def.name, c.name, row.line)
		}
		out[i] = finalValue(text)
	}

	sym, hasSymbol := row.fields["oid_symbol"]
	if def.name == "pg_type" {
		if hasSymbol {
			return nil, nil, fmt.Errorf("custom OID symbols are not allowed for pg_type entries: %q", sym)
		}
		sym, hasSymbol = formPgTypeSymbol(row.fields["typname"])
	}
	if !hasSymbol {
		return out, nil, nil
	}
	if def.name == "pg_proc" {
		return nil, nil, fmt.Errorf("custom OID symbols are not allowed for pg_proc entries: %q", sym)
	}
	n, err := strconv.ParseUint(oid, 10, 32)
	if err != nil {
		return nil, nil, fmt.Errorf("%s.dat line %d: symbol %s has oid %q", def.name, row.line, sym, oid)
	}
	return out, []symbol{{Name: sym, OID: uint32(n), Catalog: def.name}}, nil
}

// formPgTypeSymbol ports genbki.pl::form_pg_type_symbol: foo_bar becomes FOO_BAROID and _foo_bar
// becomes FOO_BARARRAYOID. The row types of the bootstrap catalogs have names of their own.
func formPgTypeSymbol(typname string) (string, bool) {
	switch typname {
	case "pg_type", "pg_proc", "pg_attribute", "pg_class":
		return "", false
	}
	if rest, ok := strings.CutPrefix(typname, "_"); ok {
		return strings.ToUpper(rest) + "ARRAYOID", true
	}
	return strings.ToUpper(typname) + "OID", true
}

// newBuiltin keeps what docs/builtins.tsv and the F_ names need from a pg_proc row. They use the
// names the .dat file gives, not the resolved oids.
func newBuiltin(row *datRow, oid string) builtin {
	n, _ := strconv.ParseUint(oid, 10, 32)
	f := row.fields
	return builtin{
		oid: uint32(n), name: f["proname"], args: f["proargtypes"], result: f["prorettype"],
		lang: f["prolang"], kind: f["prokind"], strict: f["proisstrict"], retset: f["proretset"],
		volatility: f["provolatile"],
	}
}

// makeFuncSyms ports Gen_fmgrtab.pl: F_ plus the upper-case proname, with the argument types
// appended (spaces to underscores) when more than one row has that proname.
func (r *result) makeFuncSyms() {
	count := map[string]int{}
	for _, b := range r.builtins {
		count[b.name]++
	}
	for i := range r.builtins {
		r.builtins[i].overloaded = count[r.builtins[i].name] > 1
	}
	sort.Slice(r.builtins, func(i, j int) bool { return r.builtins[i].oid < r.builtins[j].oid })
	for _, b := range r.builtins {
		name := b.name
		if b.overloaded {
			name += "_" + b.args
		}
		name = reSpaces.ReplaceAllString(name, "_")
		r.funcSyms = append(r.funcSyms, symbol{Name: "F_" + strings.ToUpper(name), OID: b.oid, Catalog: "pg_proc"})
	}
}

var reIdent = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// checkSymbols fails on a name that is not a Go identifier or that two objects share.
func (r *result) checkSymbols() error {
	seen := map[string]uint32{}
	for _, list := range [][]symbol{r.oidSyms, r.funcSyms} {
		for _, s := range list {
			if !reIdent.MatchString(s.Name) {
				return fmt.Errorf("symbol %q (%s oid %d) is not a Go identifier", s.Name, s.Catalog, s.OID)
			}
			if oid, dup := seen[s.Name]; dup {
				return fmt.Errorf("symbol %s defined twice (oids %d and %d)", s.Name, oid, s.OID)
			}
			seen[s.Name] = s.OID
		}
	}
	return nil
}
