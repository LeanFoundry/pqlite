package ddl

import (
	"context"
	"database/sql/driver"
	"path"
	"strings"

	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// tablespaceRelationID is the classid of pg_tablespace.
const tablespaceRelationID = 1213

// maxPGPath is MAXPGPATH, and tablespaceDirChars the length of the rest of a path in a tablespace,
// "/PG_18_202506291/<dboid>/<relid>_<fork>.<nnn>", with OIDCHARS 10 and FORKNAMECHARS 4 (tablespace.c:266).
const (
	maxPGPath          = 1024
	tablespaceDirChars = 1 + len("PG_18_202506291") + 1 + 10 + 1 + 10 + 1 + 4 + 1 + 10
)

// reservedTablespaceName is the check of CreateTableSpace (tablespace.c:306) and RenameTableSpace
// (tablespace.c:988) with allowSystemTableMods off: IsReservedName (catalog.c:319) is the prefix "pg_".
func reservedTablespaceName(name string) error {
	if !strings.HasPrefix(name, "pg_") {
		return nil
	}
	e := pgerr.New(pgerr.ReservedName, `unacceptable tablespace name "%s"`, name)
	e.Detail = `The prefix "pg_" is reserved for system tablespaces.`
	return e
}

// tablespaceOptions is transformRelOptions (reloptions.c:1167) and tablespace_reloptions (reloptions.c:2232)
// for the options of a tablespace, which have no namespace: the "name=value" texts of old with defs
// applied.
func tablespaceOptions(old []string, defs *nodes.List, isReset bool) ([]string, error) {
	// A namespace is invalid for SET and CREATE, and RESET looks at none (reloptions.c:1230).
	if defs != nil && !isReset {
		for _, it := range defs.Items {
			if ns := it.(*nodes.DefElem).Defnamespace; ns != "" {
				return nil, pgerr.New(pgerr.InvalidParameterValue, `unrecognized parameter namespace "%s"`, ns)
			}
		}
	}
	return transformRelOptions(old, defs, isReset, false, tablespaceRelOpts)
}

// tablespaceNamed returns the pg_tablespace row called name, with 42704 if there is none and missingOK
// is false; a nil row and no error if there is none and missingOK is true.
func tablespaceNamed(ctx context.Context, x *Ctx, name string, missingOK bool) (*catalog.Tablespace, error) {
	ts, err := x.Tx.TablespaceByName(ctx, name)
	if err != nil {
		return nil, err
	}
	if ts == nil && !missingOK {
		return nil, pgerr.New(pgerr.UndefinedObject, `tablespace "%s" does not exist`, name)
	}
	return ts, nil
}

// createTablespace is CreateTableSpace (tablespace.c:211). Only the pg_tablespace row is made: the
// location is checked and not stored, and the directories, the owner dependency of a pinned role and
// the WARNING for a location in the data directory (pqlite has none) are left out. The privilege check
// passes: the roles pqlite has are superusers.
func createTablespace(ctx context.Context, x *Ctx, n *nodes.CreateTableSpaceStmt) error {
	if err := preventInTransactionBlock(x, "CREATE TABLESPACE"); err != nil {
		return err
	}
	owner := x.Owner
	if n.Owner != nil {
		var err error
		if owner, _, err = roleSpec(ctx, x, n.Owner); err != nil {
			return err
		}
	}
	// canonicalize_path changes nothing that the checks below look at, but the collapse of "." ".." and
	// "//" in an absolute path.
	location := n.Location
	if strings.HasPrefix(location, "/") {
		location = path.Clean(location)
	}
	if strings.Contains(location, "'") {
		return pgerr.New(pgerr.InvalidName, "tablespace location cannot contain single quotes")
	}
	inPlace := x.AllowInPlaceTablespaces && location == ""
	if !inPlace && !strings.HasPrefix(location, "/") {
		return pgerr.New(pgerr.InvalidObjectDefinition, "tablespace location must be an absolute path")
	}
	if len(location)+tablespaceDirChars > maxPGPath {
		return pgerr.New(pgerr.InvalidObjectDefinition, `tablespace location "%s" is too long`, location)
	}
	if err := reservedTablespaceName(n.Tablespacename); err != nil {
		return err
	}
	ts, err := tablespaceNamed(ctx, x, n.Tablespacename, true)
	if err != nil {
		return err
	}
	if ts != nil {
		return pgerr.New(pgerr.DuplicateObject, `tablespace "%s" already exists`, n.Tablespacename)
	}
	oid, err := x.Tx.NewOID(ctx)
	if err != nil {
		return err
	}
	opts, err := tablespaceOptions(nil, n.Options, false)
	if err != nil {
		return err
	}
	return x.Tx.InsertTablespace(ctx, &catalog.Tablespace{OID: oid, Name: n.Tablespacename, Owner: owner, Options: opts})
}

// dropTablespace is DropTableSpace (tablespace.c:398). The tablespace is empty if no relation is in it,
// which is what destroy_tablespace_directories finds on disk once the checkpoint has removed the files of
// dropped relations.
func dropTablespace(ctx context.Context, x *Ctx, n *nodes.DropTableSpaceStmt) error {
	if err := preventInTransactionBlock(x, "DROP TABLESPACE"); err != nil {
		return err
	}
	ts, err := tablespaceNamed(ctx, x, n.Tablespacename, n.MissingOk)
	if err != nil {
		return err
	}
	if ts == nil {
		x.notice(pgerr.SuccessfulCompletion, `tablespace "%s" does not exist, skipping`, n.Tablespacename)
		return nil
	}
	// The owner check passes, and the standard tablespaces cannot be dropped, even by a superuser.
	if catalog.IsPinned(tablespaceRelationID, ts.OID) {
		return pgerr.New(pgerr.InsufficientPrivilege, "permission denied for tablespace %s", n.Tablespacename)
	}
	r, err := x.Conn.Query(ctx, `SELECT count(*) FROM pg_class WHERE reltablespace = ?`, int64(ts.OID))
	if err != nil {
		return err
	}
	defer r.Close()
	dest := make([]driver.Value, 1)
	if err := r.Next(dest); err != nil {
		return err
	}
	if dest[0] != int64(0) {
		return pgerr.New(pgerr.ObjectNotInPrerequisiteState, `tablespace "%s" is not empty`, n.Tablespacename)
	}
	return x.Tx.DeleteTablespace(ctx, ts.OID)
}

// renameTablespace is RenameTableSpace (tablespace.c:937).
func renameTablespace(ctx context.Context, x *Ctx, oldName, newName string) error {
	ts, err := tablespaceNamed(ctx, x, oldName, false)
	if err != nil {
		return err
	}
	if err := reservedTablespaceName(newName); err != nil {
		return err
	}
	other, err := tablespaceNamed(ctx, x, newName, true)
	if err != nil {
		return err
	}
	if other != nil {
		return pgerr.New(pgerr.DuplicateObject, `tablespace "%s" already exists`, newName)
	}
	renamed := *ts
	renamed.Name = newName
	return x.Tx.UpdateTablespace(ctx, &renamed)
}

// alterTablespaceOptions is AlterTableSpaceOptions (tablespace.c:1025).
func alterTablespaceOptions(ctx context.Context, x *Ctx, n *nodes.AlterTableSpaceOptionsStmt) error {
	ts, err := tablespaceNamed(ctx, x, n.Tablespacename, false)
	if err != nil {
		return err
	}
	opts, err := tablespaceOptions(ts.Options, n.Options, n.IsReset)
	if err != nil {
		return err
	}
	altered := *ts
	altered.Options = opts
	return x.Tx.UpdateTablespace(ctx, &altered)
}
