// Package ddl runs the utility statements that define objects: the part of PostgreSQL's
// ProcessUtilitySlow (tcop/utility.c:1092) that WP2.7 covers, over the catalog and the writer
// connection of the session.
package ddl

import (
	"context"
	"fmt"

	"github.com/LeanFoundry/pqlite/internal/analyze"
	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgfunc"
	"github.com/LeanFoundry/pqlite/internal/sqlitex"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// Ctx is what a statement runs against: the write Tx of the session's transaction and its
// connection, the search path and user of the statement, and the way back to the client.
type Ctx struct {
	Tx   *catalog.Tx
	Conn *sqlitex.Conn // the writer, inside the transaction that Tx belongs to
	Path *catalog.SearchPath
	// Names is the search_path setting as a list of names, which Path resolves: schema elements
	// resolve it again with their schema in front (schemacmds.c:166).
	Names []string
	User  string
	Owner uint32 // the role OID of User
	// Fn is the function context of the statement; Analyzer's analyzers call through it, so the
	// statement has one fctx and one clock.
	Fn       *pgfunc.Ctx
	Analyzer func() *analyze.Analyzer // an analyzer on Tx's snapshot and Path
	// TopLevel is isTopLevel of ProcessUtility: false for the elements of CREATE SCHEMA.
	TopLevel bool
	// Notice sends a NOTICE to the client. The session drops it when client_min_messages is above
	// notice, so callers send every one.
	Notice func(*pgerr.Error)
	// InBlock is true inside an explicit transaction block and for a statement of a query string
	// with several statements: PreventInTransactionBlock (xact.c:3667) treats both as a block.
	InBlock bool
	// SubDepth is the number of savepoints that are open: GetCurrentTransactionNestLevel() - 1 (xact.c:925). The enum
	// types that a statement makes are noted as uncommitted only at level 0 (EnumValuesCreate, pg_enum.c:101).
	SubDepth int
	SQL      string // the query string of the statement
	// AllowInPlaceTablespaces is the setting allow_in_place_tablespaces (tablespace.c:88).
	AllowInPlaceTablespaces bool
	// AllowSystemTableMods is allow_system_table_mods, which initdb's backend runs with (-O): it
	// lets a new relation be created in pg_catalog and pg_toast (heap_create, heap.c:288).
	AllowSystemTableMods bool
	// NoCheckFunctionBodies is !check_function_bodies (default false, i.e. check_function_bodies = on).
	NoCheckFunctionBodies bool
	// SeqAltered is called by ALTER SEQUENCE, and by TRUNCATE ... RESTART IDENTITY with rewrote true, once it has changed the sequence oid: rewrote is true if
	// the sequence got a new relfilenumber, which is how PostgreSQL makes the change transactional (R37).
	SeqAltered func(oid uint32, rewrote bool)
	// InitTemp creates the session's temp schema and returns its OID, as InitTempTableNamespace
	// (namespace.c:4406) does the first time a statement needs it. The session sets its own state
	// to the schema; the statement then resolves its search path again. It is nil where there is no
	// session, and a statement that needs the schema then fails with 0A000.
	InitTemp func(ctx context.Context) (uint32, error)
	// OnCommit registers the ON COMMIT action of the temp table relid (register_on_commit_action,
	// tablecmds.c:20011), which the session runs at each commit while the table is there. It is nil
	// where there is no session, and ON COMMIT DELETE ROWS and DROP then fail with 0A000.
	OnCommit func(relid uint32, action nodes.OnCommitAction)
	// Truncated is called by TRUNCATE with the tables it emptied, after CASCADE has added the referencing ones, once
	// its work is done. The session runs their AFTER TRUNCATE triggers; it is nil where there is no session.
	Truncated func(relids []uint32)
}

// notice sends a NOTICE of the given SQLSTATE.
func (x *Ctx) notice(code, format string, args ...any) {
	if x.Notice != nil {
		x.Notice(&pgerr.Error{Severity: "NOTICE", Code: code, Message: fmt.Sprintf(format, args...)})
	}
}

// unsupported is the error of a statement that pqlite does not run yet.
func unsupported() error { return pgerr.UnsupportedForm() }

// Handles reports whether Exec runs n.
func Handles(n nodes.Node) bool {
	switch n := n.(type) {
	case *nodes.CreateSchemaStmt, *nodes.CreateStmt, *nodes.IndexStmt, *nodes.CreateSeqStmt, *nodes.AlterSeqStmt, *nodes.ViewStmt,
		*nodes.AlterTableStmt, *nodes.CommentStmt, *nodes.VacuumStmt, *nodes.CreateTableSpaceStmt, *nodes.DropTableSpaceStmt,
		*nodes.AlterTableSpaceOptionsStmt, *nodes.CreateFunctionStmt, *nodes.CreateTrigStmt, *nodes.TruncateStmt, *nodes.DiscardStmt, *nodes.CreateExtensionStmt, *nodes.CreateEnumStmt,
		*nodes.AlterEnumStmt, *nodes.CreateDomainStmt, *nodes.AlterDomainStmt, *nodes.GrantStmt, *nodes.CompositeTypeStmt, *nodes.CreateRoleStmt, *nodes.AlterRoleStmt, *nodes.DropRoleStmt,
		*nodes.GrantRoleStmt, *nodes.AlterDefaultPrivilegesStmt:
		return true
	case *nodes.RenameStmt:
		switch n.RenameType {
		case nodes.OBJECT_SCHEMA, nodes.OBJECT_TABLE, nodes.OBJECT_INDEX, nodes.OBJECT_SEQUENCE, nodes.OBJECT_VIEW, nodes.OBJECT_COLUMN,
			nodes.OBJECT_TABCONSTRAINT, nodes.OBJECT_TABLESPACE, nodes.OBJECT_TYPE, nodes.OBJECT_FOREIGN_TABLE, nodes.OBJECT_MATVIEW,
			nodes.OBJECT_ROLE, nodes.OBJECT_DOMAIN, nodes.OBJECT_DOMCONSTRAINT:
			return true
		}
	case *nodes.AlterObjectSchemaStmt:
		switch n.ObjectType {
		case nodes.OBJECT_TABLE, nodes.OBJECT_SEQUENCE, nodes.OBJECT_VIEW, nodes.OBJECT_FOREIGN_TABLE, nodes.OBJECT_MATVIEW, nodes.OBJECT_DOMAIN:
			return true
		}
	case *nodes.DropStmt:
		switch nodes.ObjectType(n.RemoveType) {
		case nodes.OBJECT_TABLE, nodes.OBJECT_INDEX, nodes.OBJECT_SEQUENCE, nodes.OBJECT_VIEW, nodes.OBJECT_MATVIEW,
			nodes.OBJECT_FOREIGN_TABLE, nodes.OBJECT_SCHEMA, nodes.OBJECT_TYPE, nodes.OBJECT_DOMAIN, nodes.OBJECT_TRIGGER, nodes.OBJECT_FUNCTION:
			return true
		}
	}
	return false
}

// Exec runs the utility statement n and returns its command tag. It is the switch of
// ProcessUtilitySlow (utility.c:1123) for the statements that Handles accepts; any other gets
// 0A000. The caller owns the transaction: Exec commits and rolls back nothing.
func Exec(ctx context.Context, x *Ctx, n nodes.Node) (string, error) {
	// The SQLite indexes and CHECKs of a table that has rows call back into pgfunc (R31), which finds
	// its context in Conn.Data.
	if x.Fn != nil {
		saved := x.Conn.Data
		x.Conn.Data = x.Fn
		x.Fn.Cancel = x.Conn.CancelErr
		defer func() { x.Conn.Data = saved }()
	}
	switch n := n.(type) {
	case *nodes.CreateSchemaStmt:
		if err := createSchema(ctx, x, n); err != nil {
			return "", err
		}
	case *nodes.CreateStmt:
		if err := createTable(ctx, x, n); err != nil {
			return "", err
		}
	case *nodes.IndexStmt:
		if err := createIndex(ctx, x, n); err != nil {
			return "", err
		}
	case *nodes.CreateSeqStmt:
		if err := createSequence(ctx, x, n); err != nil {
			return "", err
		}
	case *nodes.AlterSeqStmt:
		if err := alterSequence(ctx, x, n); err != nil {
			return "", err
		}
	case *nodes.ViewStmt:
		if err := createView(ctx, x, n); err != nil {
			return "", err
		}
	case *nodes.AlterTableStmt:
		if err := execAlterTable(ctx, x, n); err != nil {
			return "", err
		}
	case *nodes.CommentStmt:
		if err := commentObject(ctx, x, n); err != nil {
			return "", err
		}
	case *nodes.VacuumStmt:
		if err := execVacuum(ctx, x, n); err != nil {
			return "", err
		}
	case *nodes.CreateTableSpaceStmt:
		if err := createTablespace(ctx, x, n); err != nil {
			return "", err
		}
	case *nodes.CreateFunctionStmt:
		if err := createFunction(ctx, x, n); err != nil {
			return "", err
		}
	case *nodes.CreateTrigStmt:
		if err := createTrigger(ctx, x, n); err != nil {
			return "", err
		}
	case *nodes.TruncateStmt:
		if err := execTruncate(ctx, x, n); err != nil {
			return "", err
		}
	case *nodes.DropTableSpaceStmt:
		if err := dropTablespace(ctx, x, n); err != nil {
			return "", err
		}
	case *nodes.AlterTableSpaceOptionsStmt:
		if err := alterTablespaceOptions(ctx, x, n); err != nil {
			return "", err
		}
	case *nodes.AlterObjectSchemaStmt:
		if err := setSchema(ctx, x, n); err != nil {
			return "", err
		}
	case *nodes.RenameStmt:
		if err := execRename(ctx, x, n); err != nil {
			return "", err
		}
	case *nodes.DropStmt:
		if err := execDrop(ctx, x, n); err != nil {
			return "", err
		}
	case *nodes.DiscardStmt:
		if err := discardTemp(ctx, x, n); err != nil {
			return "", err
		}
	case *nodes.CreateExtensionStmt:
		if err := createExtension(ctx, x, n); err != nil {
			return "", err
		}
	case *nodes.CreateEnumStmt:
		if err := defineEnum(ctx, x, n); err != nil {
			return "", err
		}
	case *nodes.AlterEnumStmt:
		if err := alterEnum(ctx, x, n); err != nil {
			return "", err
		}
	case *nodes.CreateDomainStmt:
		if err := defineDomain(ctx, x, n); err != nil {
			return "", err
		}
	case *nodes.AlterDomainStmt:
		if err := alterDomain(ctx, x, n); err != nil {
			return "", err
		}
	case *nodes.GrantStmt:
		if err := execGrant(ctx, x, n); err != nil {
			return "", err
		}
	case *nodes.CompositeTypeStmt:
		if err := defineCompositeType(ctx, x, n); err != nil {
			return "", err
		}
	case *nodes.CreateRoleStmt:
		if err := createRole(ctx, x, n); err != nil {
			return "", err
		}
	case *nodes.AlterRoleStmt:
		if err := alterRole(ctx, x, n); err != nil {
			return "", err
		}
	case *nodes.DropRoleStmt:
		if err := dropRole(ctx, x, n); err != nil {
			return "", err
		}
	case *nodes.GrantRoleStmt:
		if err := grantRole(ctx, x, n); err != nil {
			return "", err
		}
	case *nodes.AlterDefaultPrivilegesStmt:
		if err := alterDefaultPrivileges(ctx, x, n); err != nil {
			return "", err
		}
	default:
		return "", unsupported()
	}
	return CommandTag(n), nil
}

// execRename is ExecRenameStmt (alter.c:373).
func execRename(ctx context.Context, x *Ctx, n *nodes.RenameStmt) error {
	switch n.RenameType {
	case nodes.OBJECT_SCHEMA:
		return renameSchema(ctx, x, n.Subname, n.Newname)
	case nodes.OBJECT_TABLE, nodes.OBJECT_INDEX, nodes.OBJECT_SEQUENCE, nodes.OBJECT_VIEW, nodes.OBJECT_FOREIGN_TABLE, nodes.OBJECT_MATVIEW:
		return renameRelation(ctx, x, n)
	case nodes.OBJECT_COLUMN:
		return renameColumn(ctx, x, n)
	case nodes.OBJECT_TABCONSTRAINT:
		return renameConstraint(ctx, x, n)
	case nodes.OBJECT_TABLESPACE:
		return renameTablespace(ctx, x, n.Subname, n.Newname)
	case nodes.OBJECT_TYPE, nodes.OBJECT_DOMAIN:
		return renameTypeStmt(ctx, x, n)
	case nodes.OBJECT_DOMCONSTRAINT:
		return renameDomainConstraint(ctx, x, n)
	case nodes.OBJECT_ROLE:
		return renameRole(ctx, x, n.Subname, n.Newname)
	}
	return unsupported()
}
