package catalog

import (
	"context"
	"database/sql/driver"
	"unsafe"
)

// Collation is a pg_collation row.
type Collation struct {
	OID           uint32
	Name          string
	Namespace     uint32
	Provider      byte
	Deterministic bool
	Encoding      int32
}

const collCols = "p.oid, p.collname, p.collnamespace, p.collprovider, p.collisdeterministic, p.collencoding"

func scanCollation(r []driver.Value) (*Collation, error) {
	return &Collation{OID: u32(r[0]), Name: text(r[1]), Namespace: u32(r[2]), Provider: char(r[3]),
		Deterministic: flag(r[4]), Encoding: int32(i64(r[5]))}, nil
}

func sizeCollation(c *Collation) int {
	if c == nil {
		return 0
	}
	return int(unsafe.Sizeof(*c)) + len(c.Name)
}

var collSpec = spec[Collation]{"pg_collation", collCols, scanCollation, sizeCollation}

func (s *Snapshot) Collation(ctx context.Context, oid uint32) (*Collation, error) {
	return loadOne(ctx, s, key{kind: kColl, a: oid}, collSpec, "p.oid = ?", int64(oid))
}

// collationByName returns the collation called name in nsp that lookup_collation (namespace.c) finds
// for a UTF8 database: the row of encoding 6 (PG_UTF8) when there is one, else the row of encoding -1.
func (s *Snapshot) collationByName(ctx context.Context, name string, nsp uint32) (*Collation, error) {
	return loadByName(ctx, s, key{kind: kCollName, a: nsp, name: name}, kColl, collSpec, func(c *Collation) uint32 { return c.OID },
		func(c *Collation) bool { return c.Name == name && c.Namespace == nsp }, s.Collation,
		`p.oid = (SELECT c.oid FROM "pg_collation" c WHERE c.collname = ? AND c.collnamespace = ? AND c.collencoding IN (-1, 6) ORDER BY c.collencoding DESC LIMIT 1)`,
		name, int64(nsp))
}

// CollationID is RelationID for a collation: the OID of the collation name in schema, or in the first
// schema of the path that has one; 0 when there is none.
func (s *Snapshot) CollationID(ctx context.Context, p *SearchPath, schema, name string) (uint32, error) {
	return find(ctx, s, p, schema, func(nsp uint32) (uint32, error) {
		c, err := s.collationByName(ctx, name, nsp)
		if c == nil {
			return 0, err
		}
		return c.OID, err
	})
}
