package catalog

import (
	"context"
	"slices"
	"strconv"
	"strings"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// pgCatalogNamespace is the OID of pg_catalog, which every search path includes.
const pgCatalogNamespace = 11

// SearchPath is a resolved search_path, as recomputeNamespacePath computes it.
type SearchPath struct {
	Schemas     []uint32 // searched in this order, without duplicates
	Creation    uint32   // where an object without a schema is created; 0 if none
	Temp        uint32   // the session's temp schema, 0 if it has none
	TempMissing bool     // pg_temp comes first in the setting but the session has no temp schema yet
	Version     int64    // the catalog version it was resolved at
}

// Pos is the position of a schema in Schemas, or -1.
func (p *SearchPath) Pos(nsp uint32) int { return slices.Index(p.Schemas, nsp) }

// ResolveSearchPath resolves the names of a search_path setting. $user is the schema named like
// user, pg_temp is tempNS (0 if the session has none), and a schema that does not exist is left out.
// pg_catalog goes first unless the setting lists it, and tempNS before it unless listed.
func (s *Snapshot) ResolveSearchPath(ctx context.Context, setting []string, user string, tempNS uint32) (*SearchPath, error) {
	p := &SearchPath{Temp: tempNS, Version: s.version}
	var list []uint32
	add := func(nsp uint32) {
		if !slices.Contains(list, nsp) {
			list = append(list, nsp)
		}
	}
	for _, name := range setting {
		switch name {
		case "pg_temp":
			if tempNS != 0 {
				add(tempNS)
			} else if len(list) == 0 {
				p.TempMissing = true
			}
		default:
			if name == "$user" {
				name = user
			}
			n, err := s.NamespaceByName(ctx, name)
			if err != nil {
				return nil, err
			}
			if n != nil {
				add(n.OID)
			}
		}
	}
	if len(list) > 0 {
		p.Creation = list[0]
	}
	if !slices.Contains(list, pgCatalogNamespace) {
		list = slices.Insert(list, 0, pgCatalogNamespace)
	}
	if tempNS != 0 && !slices.Contains(list, tempNS) {
		list = slices.Insert(list, 0, tempNS)
	}
	p.Schemas = list
	return p, nil
}

// LookupNamespace returns the OID of a schema, or fails with 3F000.
func (s *Snapshot) LookupNamespace(ctx context.Context, name string) (uint32, error) {
	n, err := s.NamespaceByName(ctx, name)
	if err != nil {
		return 0, err
	}
	if n == nil {
		return 0, pgerr.New(pgerr.UndefinedSchema, "schema %q does not exist", name)
	}
	return n.OID, nil
}

// LookupExplicitNamespace is LookupNamespace for a schema that a statement names, as
// LookupExplicitNamespace (namespace.c:3388) does: pg_temp is the session's temp schema, p.Temp.
// A session without one gets 3F000 like any missing schema; the lookup never creates it.
func (s *Snapshot) LookupExplicitNamespace(ctx context.Context, p *SearchPath, name string) (uint32, error) {
	if name == "pg_temp" && p.Temp != 0 {
		return p.Temp, nil
	}
	return s.LookupNamespace(ctx, name)
}

// ExplicitNamespaceID is LookupExplicitNamespace with missing_ok: 0 when there is no such schema.
func (s *Snapshot) ExplicitNamespaceID(ctx context.Context, p *SearchPath, name string) (uint32, error) {
	if name == "pg_temp" && p.Temp != 0 {
		return p.Temp, nil
	}
	n, err := s.NamespaceByName(ctx, name)
	if err != nil || n == nil {
		return 0, err
	}
	return n.OID, nil
}

// TempSchemaName is the name of the temp schema of session number n, pg_temp_<n>
// (InitTempTableNamespace, namespace.c:4440).
func TempSchemaName(n int) string { return "pg_temp_" + strconv.Itoa(n) }

// IsTempSchemaName reports whether name is the name of a session's temp schema, pg_temp_ and a
// number (isAnyTempNamespace, namespace.c:3680, without the toast schemas pqlite does not create).
func IsTempSchemaName(name string) bool {
	rest, ok := strings.CutPrefix(name, "pg_temp_")
	if !ok {
		return false
	}
	n, err := strconv.Atoi(rest)
	return err == nil && n >= 0 && TempSchemaName(n) == name
}

// find calls look in each schema of the path, or in the one schema when schema is not empty, and
// returns the first OID it finds; 0 when none.
func find(ctx context.Context, s *Snapshot, p *SearchPath, schema string, look func(nsp uint32) (uint32, error)) (uint32, error) {
	if schema != "" {
		nsp, err := s.LookupExplicitNamespace(ctx, p, schema)
		if err != nil {
			return 0, err
		}
		return look(nsp)
	}
	for _, nsp := range p.Schemas {
		if oid, err := look(nsp); err != nil || oid != 0 {
			return oid, err
		}
	}
	return 0, nil
}

// RelationID returns the OID of the relation name in schema, or in the first schema of the path
// that has one; 0 when there is none.
func (s *Snapshot) RelationID(ctx context.Context, p *SearchPath, schema, name string) (uint32, error) {
	return find(ctx, s, p, schema, func(nsp uint32) (uint32, error) {
		c, err := s.ClassByName(ctx, name, nsp)
		if c == nil {
			return 0, err
		}
		return c.OID, err
	})
}

// TypeID is RelationID for a type.
func (s *Snapshot) TypeID(ctx context.Context, p *SearchPath, schema, name string) (uint32, error) {
	return find(ctx, s, p, schema, func(nsp uint32) (uint32, error) {
		t, err := s.TypeByName(ctx, name, nsp)
		if t == nil {
			return 0, err
		}
		return t.OID, err
	})
}

// onPath keeps the rows in the schema, or in the schemas of the path, ordered by path position and
// then by OID. The temp schema is skipped: it holds no functions or operators.
func onPath[T any](ctx context.Context, s *Snapshot, p *SearchPath, schema string, all []*T, nsp func(*T) uint32) ([]*T, error) {
	schemas := p.Schemas
	if schema != "" {
		n, err := s.LookupExplicitNamespace(ctx, p, schema)
		if err != nil {
			return nil, err
		}
		schemas = []uint32{n}
	}
	var out []*T
	for _, n := range schemas {
		if n == p.Temp && schema == "" {
			continue
		}
		for _, x := range all {
			if nsp(x) == n {
				out = append(out, x)
			}
		}
	}
	return out, nil
}

// FuncCandidates returns the functions called name in schema, or in the path, ordered by path
// position and then by OID. Choosing by argument types is the caller's.
func (s *Snapshot) FuncCandidates(ctx context.Context, p *SearchPath, schema, name string) ([]*Proc, error) {
	all, err := s.ProcsByName(ctx, name)
	if err != nil {
		return nil, err
	}
	return onPath(ctx, s, p, schema, all, func(f *Proc) uint32 { return f.Namespace })
}

// DistinctProcs keeps of the functions of FuncCandidates the first of each argument type list: a function that
// an earlier schema of the path hides with the same arguments is left out, as FuncnameGetCandidates
// does (namespace.c:1386).
func DistinctProcs(procs []*Proc) []*Proc {
	var out []*Proc
	for _, f := range procs {
		if !slices.ContainsFunc(out, func(v *Proc) bool { return slices.Equal(v.ArgTypes, f.ArgTypes) }) {
			out = append(out, f)
		}
	}
	return out
}

// OperCandidates is FuncCandidates for operators.
func (s *Snapshot) OperCandidates(ctx context.Context, p *SearchPath, schema, name string) ([]*Operator, error) {
	all, err := s.OperatorsByName(ctx, name)
	if err != nil {
		return nil, err
	}
	return onPath(ctx, s, p, schema, all, func(o *Operator) uint32 { return o.Namespace })
}
