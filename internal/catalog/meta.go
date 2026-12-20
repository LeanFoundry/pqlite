// Package catalog holds the PostgreSQL system catalogs in SQLite: initdb fills them from the
// bootstrap blob, and the later packages read them through a cache and write them through a Tx.
//
// # Layout (format version 1)
//
// Every catalog is one SQLite table named as in PostgreSQL ("pg_class"), with PostgreSQL's column
// names, always quoted. A column is declared with the Storage of its type in internal/pgtypes
// (INTEGER, TEXT, BLOB, or no type for float4), plus NOT NULL when the generated attnotnull says so.
// The types that pgtypes has no codec for are declared by fallbackStorage. Tables are rowid tables:
// ctid is (0, rowid). Every DECLARE_INDEX of the headers is a SQLite index named i<index oid>. A
// user table is t<oid>.
//
// pqlite_meta (key, value) holds format_version, next_oid and catalog_version. format_version covers
// this layout and the stored forms, not the contents of the catalogs: until 1.0, a database made by
// an older build is created again with initdb.
package catalog

import (
	"context"
	"database/sql/driver"
	"fmt"
	"io"

	"github.com/LeanFoundry/pqlite/internal/sqlitex"
)

// FormatVersion is the format_version in pqlite_meta that this build reads and writes.
const FormatVersion = 1

// firstUnpinnedObjectID is FirstUnpinnedObjectId: initdb allocates no OID at or above it.
const firstUnpinnedObjectID = 12000

// FirstUnpinnedObjectID is firstUnpinnedObjectID for packages that tell a catalog table from a user one.
const FirstUnpinnedObjectID = firstUnpinnedObjectID

// CheckFormat fails unless the database holds this build's format_version.
func CheckFormat(ctx context.Context, c *sqlitex.Conn) error {
	r, err := c.Query(ctx, `SELECT value FROM pqlite_meta WHERE key = 'format_version'`)
	if err != nil {
		return fmt.Errorf("catalog: reading format_version: %w", err)
	}
	defer r.Close()
	dest := make([]driver.Value, 1)
	if err := r.Next(dest); err == io.EOF {
		return fmt.Errorf("catalog: pqlite_meta has no format_version")
	} else if err != nil {
		return fmt.Errorf("catalog: reading format_version: %w", err)
	}
	if dest[0] != int64(FormatVersion) {
		return fmt.Errorf("catalog: format_version is %v, this build reads %d: create the database again with initdb", dest[0], FormatVersion)
	}
	return nil
}
