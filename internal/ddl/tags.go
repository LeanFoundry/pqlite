package ddl

import nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"

// unknownTag is CMDTAG_UNKNOWN (cmdtaglist.h).
const unknownTag = "???"

// CommandTag is CreateCommandTag (utility.c:2378) for the statements that WP2.7 runs.
func CommandTag(n nodes.Node) string {
	switch n := n.(type) {
	case *nodes.CreateSchemaStmt:
		return "CREATE SCHEMA"
	case *nodes.CreateStmt:
		return "CREATE TABLE"
	case *nodes.ViewStmt:
		return "CREATE VIEW"
	case *nodes.CreateTableAsStmt:
		if n.IsSelectInto {
			return "SELECT INTO"
		}
		return "CREATE TABLE AS"
	case *nodes.IndexStmt:
		return "CREATE INDEX"
	case *nodes.CreateSeqStmt:
		return "CREATE SEQUENCE"
	case *nodes.CreateTableSpaceStmt:
		return "CREATE TABLESPACE"
	case *nodes.CreateRoleStmt:
		return "CREATE ROLE"
	case *nodes.AlterRoleStmt:
		return "ALTER ROLE"
	case *nodes.DropRoleStmt:
		return "DROP ROLE"
	case *nodes.GrantRoleStmt:
		// The GrantRoleStmt case of CreateCommandTag (utility.c:2749).
		if n.IsGrant {
			return "GRANT ROLE"
		}
		return "REVOKE ROLE"
	case *nodes.CreateFunctionStmt:
		return "CREATE FUNCTION"
	case *nodes.CreateTrigStmt:
		return "CREATE TRIGGER"
	case *nodes.CreateExtensionStmt:
		return "CREATE EXTENSION"
	case *nodes.CreateEnumStmt, *nodes.CompositeTypeStmt:
		return "CREATE TYPE"
	case *nodes.AlterEnumStmt:
		return "ALTER TYPE"
	case *nodes.CreateDomainStmt:
		return "CREATE DOMAIN"
	case *nodes.AlterDomainStmt:
		return "ALTER DOMAIN"
	case *nodes.AlterDefaultPrivilegesStmt:
		return "ALTER DEFAULT PRIVILEGES"
	case *nodes.CommentStmt:
		return "COMMENT"
	case *nodes.LockStmt:
		return "LOCK TABLE"
	case *nodes.GrantStmt:
		// The GrantStmt case of CreateCommandTag (utility.c:2850).
		if n.IsGrant {
			return "GRANT"
		}
		return "REVOKE"
	case *nodes.DropStmt:
		return dropTag(nodes.ObjectType(n.RemoveType))
	case *nodes.DropTableSpaceStmt:
		return "DROP TABLESPACE"
	case *nodes.AlterTableStmt:
		return alterTag(nodes.ObjectType(n.ObjType))
	case *nodes.AlterSeqStmt:
		return "ALTER SEQUENCE"
	case *nodes.AlterTableSpaceOptionsStmt:
		return "ALTER TABLESPACE"
	case *nodes.RenameStmt:
		// A renamed column takes the tag of its relation.
		if n.RenameType == nodes.OBJECT_COLUMN {
			return alterTag(n.RelationType)
		}
		return alterTag(n.RenameType)
	case *nodes.AlterObjectSchemaStmt:
		return alterTag(n.ObjectType)
	case *nodes.AlterOwnerStmt:
		return alterTag(n.ObjectType)
	case *nodes.TruncateStmt:
		return "TRUNCATE TABLE"
	case *nodes.VacuumStmt:
		if n.IsVacuumCmd {
			return "VACUUM"
		}
		return "ANALYZE"
	case *nodes.DiscardStmt:
		switch n.Target {
		case nodes.DISCARD_ALL:
			return "DISCARD ALL"
		case nodes.DISCARD_PLANS:
			return "DISCARD PLANS"
		case nodes.DISCARD_SEQUENCES:
			return "DISCARD SEQUENCES"
		case nodes.DISCARD_TEMP:
			return "DISCARD TEMP"
		}
	}
	return unknownTag
}

// dropTag is the T_DropStmt case of CreateCommandTag (utility.c:2560).
func dropTag(t nodes.ObjectType) string {
	switch t {
	case nodes.OBJECT_TABLE:
		return "DROP TABLE"
	case nodes.OBJECT_SEQUENCE:
		return "DROP SEQUENCE"
	case nodes.OBJECT_VIEW:
		return "DROP VIEW"
	case nodes.OBJECT_MATVIEW:
		return "DROP MATERIALIZED VIEW"
	case nodes.OBJECT_INDEX:
		return "DROP INDEX"
	case nodes.OBJECT_FOREIGN_TABLE:
		return "DROP FOREIGN TABLE"
	case nodes.OBJECT_SCHEMA:
		return "DROP SCHEMA"
	case nodes.OBJECT_TYPE:
		return "DROP TYPE"
	case nodes.OBJECT_DOMAIN:
		return "DROP DOMAIN"
	case nodes.OBJECT_TRIGGER:
		return "DROP TRIGGER"
	case nodes.OBJECT_FUNCTION:
		return "DROP FUNCTION"
	}
	return unknownTag
}

// alterTag is AlterObjectTypeCommandTag (utility.c:2232).
func alterTag(t nodes.ObjectType) string {
	switch t {
	case nodes.OBJECT_TABLE, nodes.OBJECT_TABCONSTRAINT, nodes.OBJECT_COLUMN:
		return "ALTER TABLE"
	case nodes.OBJECT_INDEX:
		return "ALTER INDEX"
	case nodes.OBJECT_SEQUENCE:
		return "ALTER SEQUENCE"
	case nodes.OBJECT_VIEW:
		return "ALTER VIEW"
	case nodes.OBJECT_SCHEMA:
		return "ALTER SCHEMA"
	case nodes.OBJECT_TABLESPACE:
		return "ALTER TABLESPACE"
	case nodes.OBJECT_ROLE:
		return "ALTER ROLE"
	case nodes.OBJECT_TYPE:
		return "ALTER TYPE"
	case nodes.OBJECT_DOMAIN, nodes.OBJECT_DOMCONSTRAINT:
		return "ALTER DOMAIN"
	case nodes.OBJECT_MATVIEW:
		return "ALTER MATERIALIZED VIEW"
	case nodes.OBJECT_FOREIGN_TABLE:
		return "ALTER FOREIGN TABLE"
	}
	return unknownTag
}
