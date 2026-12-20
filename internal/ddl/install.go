package ddl

import (
	"context"
	"database/sql/driver"
	"io"
	"strconv"

	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// createPhys creates the SQLite table of the new relation relid from its catalog rows.
func createPhys(ctx context.Context, x *Ctx, relid uint32) error {
	ddl, err := PhysDDL(ctx, x.Tx.Snapshot, relid)
	if err != nil {
		return err
	}
	_, err = x.Conn.Exec(ctx, ddl)
	return err
}

// installDDL makes the SQLite table of the relation relid, that of the root of its tree if it is a partition, agree with its catalog rows after a
// change of a NOT NULL, a CHECK or a FOREIGN KEY: it replaces the SQL of the table in sqlite_schema with PhysDDL
// under writable_schema, and bumps schema_version so that every connection, the writer first, reparses
// it (spike S12). SQLite does not check the rows that are already in the table against a constraint it
// has gained; a caller that adds one validates them first.
func installDDL(ctx context.Context, x *Ctx, relid uint32) (err error) {
	cl, err := x.Tx.Class(ctx, relid)
	if err != nil {
		return err
	}
	if cl == nil {
		return pgerr.New(pgerr.InternalError, "cache lookup failed for relation %d", relid)
	}
	ddl, err := PhysDDL(ctx, x.Tx.Snapshot, relid)
	if err != nil {
		return err
	}
	r, err := x.Conn.Query(ctx, `PRAGMA schema_version`)
	if err != nil {
		return err
	}
	dest := make([]driver.Value, 1)
	err = r.Next(dest)
	r.Close()
	if err != nil {
		if err == io.EOF {
			err = pgerr.New(pgerr.InternalError, "PRAGMA schema_version returned no row")
		}
		return err
	}
	version, ok := dest[0].(int64)
	if !ok {
		return pgerr.New(pgerr.InternalError, "schema_version is %v, want an integer", dest[0])
	}
	if _, err := x.Conn.Exec(ctx, `PRAGMA writable_schema = ON`); err != nil {
		return err
	}
	defer func() {
		// The pragma is connection state of the shared writer: a cancelled ctx must not leave it on.
		if _, off := x.Conn.Exec(context.WithoutCancel(ctx), `PRAGMA writable_schema = OFF`); err == nil {
			err = off
		}
	}()
	n, err := x.Conn.Exec(ctx, `UPDATE sqlite_schema SET sql = ? WHERE type = 'table' AND name = ?`, ddl, catalog.PhysTable(cl))
	if err != nil {
		return err
	}
	if n != 1 {
		return pgerr.New(pgerr.InternalError, "sqlite_schema has %d tables for relation %d", n, relid)
	}
	if _, err := x.Conn.Exec(ctx, `PRAGMA schema_version = `+strconv.FormatInt(version+1, 10)); err != nil {
		return err
	}
	// Reading the table makes SQLite parse the new SQL now, so that a mistake in it is this
	// statement's error.
	r, err = x.Conn.Query(ctx, `SELECT 1 FROM `+catalog.PhysTable(cl)+` LIMIT 0`)
	if err == nil {
		err = r.Close()
	}
	if err != nil {
		return pgerr.New(pgerr.InternalError, "could not install the SQLite table of relation %d: %v", relid, err)
	}
	return nil
}
