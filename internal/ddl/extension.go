package ddl

import (
	"context"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// createExtension is CreateExtension (extension.c:2224) for the extensions that are installed. pqlite has
// no extension control files, so any other name fails as find_extension_control_filename finds no file
// for it (extension.c:670).
func createExtension(ctx context.Context, x *Ctx, n *nodes.CreateExtensionStmt) error {
	installed, err := x.Tx.ExtensionExists(ctx, n.Extname)
	if err != nil {
		return err
	}
	switch {
	case installed && n.IfNotExists:
		x.notice(pgerr.DuplicateObject, `extension "%s" already exists, skipping`, n.Extname)
		return nil
	case installed:
		return pgerr.New(pgerr.DuplicateObject, `extension "%s" already exists`, n.Extname)
	}
	e := pgerr.New(pgerr.FeatureNotSupported, `extension "%s" is not available`, n.Extname)
	e.Hint = "The extension must first be installed on the system where PostgreSQL is running."
	return e
}
