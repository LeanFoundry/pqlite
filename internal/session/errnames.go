package session

import (
	"reflect"
	"strings"
	"unicode"

	"github.com/LeanFoundry/pqlite/internal/ddl"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// statementNames gives the statements whose name is not their node type, CamelCase cut into words.
var statementNames = map[string]string{
	"CreatedbStmt": "CREATE DATABASE", "DropdbStmt": "DROP DATABASE", "CheckPointStmt": "CHECKPOINT",
	"RuleStmt":   "CREATE RULE",
	"RenameStmt": "this ALTER ... RENAME", "DropStmt": "this kind of DROP",
	"RefreshMatViewStmt": "REFRESH MATERIALIZED VIEW", "CreateForeignServerStmt": "CREATE SERVER", "AlterForeignServerStmt": "ALTER SERVER",
	"CreatePLangStmt": "CREATE LANGUAGE", "CreateAmStmt": "CREATE ACCESS METHOD", "CreateFdwStmt": "CREATE FOREIGN DATA WRAPPER",
	"AlterFdwStmt": "ALTER FOREIGN DATA WRAPPER", "CreateEventTrigStmt": "CREATE EVENT TRIGGER", "AlterEventTrigStmt": "ALTER EVENT TRIGGER",
	"CreateOpClassStmt": "CREATE OPERATOR CLASS", "CreateOpFamilyStmt": "CREATE OPERATOR FAMILY", "AlterOpFamilyStmt": "ALTER OPERATOR FAMILY",
	"CreateStatsStmt": "CREATE STATISTICS", "AlterStatsStmt": "ALTER STATISTICS", "SecLabelStmt": "SECURITY LABEL",
	"AlterTSConfigurationStmt": "ALTER TEXT SEARCH CONFIGURATION", "AlterTSDictionaryStmt": "ALTER TEXT SEARCH DICTIONARY",
	"ConstraintsSetStmt": "SET CONSTRAINTS", "CreateRangeStmt": "CREATE TYPE ... AS RANGE",
	"AlterObjectDependsStmt": "ALTER ... DEPENDS ON EXTENSION", "AlterTableMoveAllStmt": "ALTER TABLE ... ALL IN TABLESPACE",
}

// objectWords names the object types whose statements are not run in the words of their statement: "ALTER
// FUNCTION ... RENAME".
var objectWords = map[nodes.ObjectType]string{
	nodes.OBJECT_TYPE: "TYPE", nodes.OBJECT_DOMAIN: "DOMAIN", nodes.OBJECT_MATVIEW: "MATERIALIZED VIEW", nodes.OBJECT_FUNCTION: "FUNCTION", nodes.OBJECT_PROCEDURE: "PROCEDURE",
	nodes.OBJECT_ROUTINE: "ROUTINE", nodes.OBJECT_POLICY: "POLICY", nodes.OBJECT_AGGREGATE: "AGGREGATE", nodes.OBJECT_OPERATOR: "OPERATOR",
	nodes.OBJECT_COLLATION: "COLLATION", nodes.OBJECT_TSCONFIGURATION: "TEXT SEARCH CONFIGURATION", nodes.OBJECT_TSDICTIONARY: "TEXT SEARCH DICTIONARY",
}

// stmtName is the name of the statement n for an error that says pqlite does not run it, or one of its forms: its
// command tag, or the words of its node type ("LOAD" for LoadStmt) for a statement that has none.
func stmtName(n nodes.Node) string {
	switch n := n.(type) {
	case *nodes.CreateTableAsStmt:
		if n.Objtype == nodes.OBJECT_MATVIEW {
			return "CREATE MATERIALIZED VIEW"
		}
	case *nodes.DefineStmt:
		if w, ok := objectWords[n.Kind]; ok {
			return "CREATE " + w
		}
	case *nodes.RenameStmt:
		switch n.RenameType {
		case nodes.OBJECT_DOMAIN:
			return "ALTER DOMAIN ... RENAME"
		case nodes.OBJECT_ATTRIBUTE:
			return "ALTER TYPE ... RENAME ATTRIBUTE"
		}
		if w, ok := objectWords[n.RenameType]; ok {
			return "ALTER " + w + " ... RENAME"
		}
	case *nodes.AlterOwnerStmt:
		return alterClause(n, n.ObjectType, "OWNER TO")
	case *nodes.AlterObjectSchemaStmt:
		return alterClause(n, n.ObjectType, "SET SCHEMA")
	case *nodes.VariableSetStmt:
		return "SET"
	case *nodes.PrepareStmt:
		return "PREPARE"
	case *nodes.ExecuteStmt:
		return "EXECUTE"
	}
	if tag := ddl.CommandTag(n); tag != "???" {
		return tag
	}
	t := reflect.TypeOf(n)
	for t != nil && t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t == nil {
		return ""
	}
	if name, ok := statementNames[t.Name()]; ok {
		return name
	}
	var b strings.Builder
	for i, r := range strings.TrimSuffix(t.Name(), "Stmt") {
		if i > 0 && unicode.IsUpper(r) {
			b.WriteByte(' ')
		}
		b.WriteRune(unicode.ToUpper(r))
	}
	return b.String()
}

// alterClause names an ALTER statement by its tag and its clause: "ALTER TYPE ... OWNER TO".
func alterClause(n nodes.Node, t nodes.ObjectType, clause string) string {
	if w, ok := objectWords[t]; ok {
		return "ALTER " + w + " ... " + clause
	}
	if tag := ddl.CommandTag(n); tag != "???" {
		return tag + " ... " + clause
	}
	return "this ALTER ... " + clause
}

// unsupportedStmt is the 0A000 for a statement that pqlite does not run at all.
func unsupportedStmt(n nodes.Node) *pgerr.Error {
	if name := stmtName(n); name != "" {
		return pgerr.Unsupported("%s", name)
	}
	return pgerr.Unsupported("this statement")
}
