package catalog

import (
	"context"
	"database/sql/driver"
	"fmt"
	"slices"
)

// named says which columns of a catalog table hold the name, the schema and, for an operator class or
// family, the access method of its objects: the columns that the syscaches of namespace.c's IsVisible
// functions search by (CLAAMNAMENSP, OPFAMILYAMNAMENSP, CONNAMENSP, STATEXTNAMENSP, TSPARSERNAMENSP,
// TSDICTNAMENSP, TSTEMPLATENAMENSP, TSCONFIGNAMENSP).
type named struct{ name, nsp, method string }

var namedTables = map[string]named{
	"pg_opclass":       {"opcname", "opcnamespace", "opcmethod"},
	"pg_opfamily":      {"opfname", "opfnamespace", "opfmethod"},
	"pg_conversion":    {"conname", "connamespace", ""},
	"pg_statistic_ext": {"stxname", "stxnamespace", ""},
	"pg_ts_parser":     {"prsname", "prsnamespace", ""},
	"pg_ts_dict":       {"dictname", "dictnamespace", ""},
	"pg_ts_template":   {"tmplname", "tmplnamespace", ""},
	"pg_ts_config":     {"cfgname", "cfgnamespace", ""},
}

// IsVisible is the XxxIsVisibleExt function of namespace.c for the object oid of the catalog table:
// pg_class (RelationIsVisibleExt, :925), pg_type (:1052), pg_proc (:1708), pg_operator (:2061), pg_opclass
// (:2166), pg_opfamily (:2268), pg_collation (:2419), pg_conversion (:2521), pg_statistic_ext (:2644),
// pg_ts_parser (:2789), pg_ts_dict (:2934), pg_ts_template (:3080) and pg_ts_config. found is false, and
// visible with it, where there is no such object: the SQL wrappers (:4918 on) return NULL then. An object is
// visible if no object of the same kind and name in an earlier schema of the path hides it.
func (s *Snapshot) IsVisible(ctx context.Context, p *SearchPath, table string, oid uint32) (visible, found bool, err error) {
	switch table {
	case "pg_class":
		c, err := s.Class(ctx, oid)
		if err != nil || c == nil {
			return false, false, err
		}
		visible, err = firstOnPath(p, c.Namespace, false, func(nsp uint32) (bool, error) {
			o, err := s.ClassByName(ctx, c.Name, nsp)
			return o != nil, err
		})
		return visible, true, err
	case "pg_type":
		t, err := s.Type(ctx, oid)
		if err != nil || t == nil {
			return false, false, err
		}
		visible, err = firstOnPath(p, t.Namespace, false, func(nsp uint32) (bool, error) {
			o, err := s.TypeByName(ctx, t.Name, nsp)
			return o != nil, err
		})
		return visible, true, err
	case "pg_proc":
		f, err := s.Proc(ctx, oid)
		if err != nil || f == nil {
			return false, false, err
		}
		if !inPath(p, f.Namespace) {
			return false, true, nil
		}
		// The function that FuncnameGetCandidates finds first for the name and the argument types.
		cands, err := s.FuncCandidates(ctx, p, "", f.Name)
		if err != nil {
			return false, false, err
		}
		for _, c := range cands {
			if slices.Equal(c.ArgTypes, f.ArgTypes) {
				return c.OID == oid, true, nil
			}
		}
		return false, true, nil
	case "pg_operator":
		o, err := s.Operator(ctx, oid)
		if err != nil || o == nil {
			return false, false, err
		}
		if !inPath(p, o.Namespace) {
			return false, true, nil
		}
		// The operator that OpernameGetOprid finds first for the name and the argument types.
		cands, err := s.OperCandidates(ctx, p, "", o.Name)
		if err != nil {
			return false, false, err
		}
		for _, c := range cands {
			if c.Left == o.Left && c.Right == o.Right {
				return c.OID == oid, true, nil
			}
		}
		return false, true, nil
	case "pg_collation":
		c, err := s.Collation(ctx, oid)
		if err != nil || c == nil {
			return false, false, err
		}
		if !inPath(p, c.Namespace) {
			return false, true, nil
		}
		// CollationGetCollid: the collation of the name that works with the encoding of the database.
		first, err := s.CollationID(ctx, p, "", c.Name)
		return first == oid, true, err
	}
	n, ok := namedTables[table]
	if !ok {
		return false, false, fmt.Errorf("catalog: %s has no IsVisible function", table)
	}
	cols := "p." + n.name + ", p." + n.nsp + ", 0"
	if n.method != "" {
		cols = "p." + n.name + ", p." + n.nsp + ", p." + n.method
	}
	var name string
	var nsp, method uint32
	_, err = s.load(ctx, table, cols, "p.oid = ?", "", []driver.Value{int64(oid)}, func(row []driver.Value) error {
		name, nsp, method, found = text(row[0]), u32(row[1]), u32(row[2]), true
		return nil
	})
	if err != nil || !found {
		return false, false, err
	}
	on, args := "p."+n.name+" = ? AND p."+n.nsp+" = ?", []driver.Value{name}
	if n.method != "" {
		on += " AND p." + n.method + " = ?"
	}
	visible, err = firstOnPath(p, nsp, true, func(ns uint32) (bool, error) {
		a := append(slices.Clone(args), int64(ns))
		if n.method != "" {
			a = append(a, int64(method))
		}
		_, there, err := s.text(ctx, table, "oid", on, a...)
		return there, err
	})
	return visible, true, err
}

// inPath is the quick check of the IsVisible functions: an object whose schema is not in the path, other
// than pg_catalog's, is not visible. ResolveSearchPath puts pg_catalog in every path.
func inPath(p *SearchPath, nsp uint32) bool {
	return nsp == pgCatalogNamespace || slices.Contains(p.Schemas, nsp)
}

// firstOnPath is the slow check of the IsVisible functions: whether the schema nsp comes before every
// schema of the path in which has finds an object of the same name. skipTemp leaves the temp schema out,
// as the kinds of object that cannot be in it do.
func firstOnPath(p *SearchPath, nsp uint32, skipTemp bool, has func(nsp uint32) (bool, error)) (bool, error) {
	if !inPath(p, nsp) {
		return false, nil
	}
	for _, ns := range p.Schemas {
		if skipTemp && ns == p.Temp {
			continue
		}
		if ns == nsp {
			return true, nil
		}
		if there, err := has(ns); there || err != nil {
			return false, err
		}
	}
	return false, nil
}
