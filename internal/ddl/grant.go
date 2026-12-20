package ddl

import (
	"context"
	"database/sql/driver"
	"io"

	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// aclMode is the AclMode bit set of privileges (parsenodes.h:75).
type aclMode uint16

const (
	aclInsert aclMode = 1 << iota
	aclSelect
	aclUpdate
	aclDelete
	aclTruncate
	aclReferences
	aclTrigger
	aclExecute
	aclUsage
	aclCreate
	aclCreateTemp
	aclConnect
	aclSet
	aclAlterSystem
	aclMaintain
)

// The ACL_ALL_RIGHTS_* masks of acl.h:159.
const (
	aclAllColumn   = aclInsert | aclSelect | aclUpdate | aclReferences
	aclAllRelation = aclInsert | aclSelect | aclUpdate | aclDelete | aclTruncate | aclReferences | aclTrigger | aclMaintain
	aclAllSequence = aclUsage | aclSelect | aclUpdate
	aclAllDatabase = aclCreate | aclCreateTemp | aclConnect
	aclAllFunction = aclExecute
	aclAllSchema   = aclCreate | aclUsage
	aclAllType     = aclUsage
	aclAllLargeObj = aclSelect | aclUpdate
)

// stringToPrivilege is string_to_privilege (aclchk.c:2651).
func stringToPrivilege(name string) (aclMode, error) {
	switch name {
	case "insert":
		return aclInsert, nil
	case "select":
		return aclSelect, nil
	case "update":
		return aclUpdate, nil
	case "delete":
		return aclDelete, nil
	case "truncate":
		return aclTruncate, nil
	case "references":
		return aclReferences, nil
	case "trigger":
		return aclTrigger, nil
	case "execute":
		return aclExecute, nil
	case "usage":
		return aclUsage, nil
	case "create":
		return aclCreate, nil
	case "temporary", "temp":
		return aclCreateTemp, nil
	case "connect":
		return aclConnect, nil
	case "set":
		return aclSet, nil
	case "alter system":
		return aclAlterSystem, nil
	case "maintain":
		return aclMaintain, nil
	}
	return 0, pgerr.New(pgerr.SyntaxError, `unrecognized privilege type "%s"`, name)
}

// privilegeToString is privilege_to_string (aclchk.c:2699) for the privileges that string_to_privilege returns.
func privilegeToString(p aclMode) string {
	switch p {
	case aclInsert:
		return "INSERT"
	case aclSelect:
		return "SELECT"
	case aclUpdate:
		return "UPDATE"
	case aclDelete:
		return "DELETE"
	case aclTruncate:
		return "TRUNCATE"
	case aclReferences:
		return "REFERENCES"
	case aclTrigger:
		return "TRIGGER"
	case aclExecute:
		return "EXECUTE"
	case aclUsage:
		return "USAGE"
	case aclCreate:
		return "CREATE"
	case aclCreateTemp:
		return "TEMP"
	case aclConnect:
		return "CONNECT"
	case aclSet:
		return "SET"
	case aclAlterSystem:
		return "ALTER SYSTEM"
	}
	return "MAINTAIN"
}

// execGrant is ExecuteGrantStmt (aclchk.c:392) for the objects that pqlite has: a table, view, sequence, schema,
// database or function, and ALL TABLES, SEQUENCES or FUNCTIONS IN SCHEMA. It makes every check that PostgreSQL
// makes before it writes an ACL, in its order, and writes none: pqlite has no privileges to check (every role is a
// superuser), and the ACL columns of the catalogs stay as they were. Any other object kind is 0A000.
func execGrant(ctx context.Context, x *Ctx, n *nodes.GrantStmt) error {
	var noun string
	var allowed aclMode
	switch n.Objtype {
	case nodes.OBJECT_TABLE:
		noun, allowed = "relation", aclAllRelation|aclAllSequence
	case nodes.OBJECT_SEQUENCE:
		noun, allowed = "sequence", aclAllSequence
	case nodes.OBJECT_DATABASE:
		noun, allowed = "database", aclAllDatabase
	case nodes.OBJECT_FUNCTION:
		noun, allowed = "function", aclAllFunction
	case nodes.OBJECT_SCHEMA:
		noun, allowed = "schema", aclAllSchema
	default:
		return unsupported()
	}
	switch n.Targtype {
	case nodes.ACL_TARGET_OBJECT:
	case nodes.ACL_TARGET_ALL_IN_SCHEMA:
		if n.Objtype == nodes.OBJECT_DATABASE || n.Objtype == nodes.OBJECT_SCHEMA {
			return unsupported()
		}
	default:
		return unsupported()
	}

	if n.Grantor != nil {
		grantor, _, err := roleSpec(ctx, x, n.Grantor)
		if err != nil {
			return err
		}
		if grantor != x.Owner {
			return pgerr.New(pgerr.FeatureNotSupported, "grantor must be current user")
		}
	}

	var rels []*catalog.Class
	var err error
	if n.Targtype == nodes.ACL_TARGET_OBJECT {
		rels, err = grantObjects(ctx, x, n)
	} else {
		rels, err = grantObjectsInSchema(ctx, x, n)
	}
	if err != nil {
		return err
	}

	if n.Grantees != nil {
		for _, g := range n.Grantees.Items {
			rs := g.(*nodes.RoleSpec)
			if nodes.RoleSpecType(rs.Roletype) == nodes.ROLESPEC_PUBLIC {
				continue
			}
			if _, _, err := roleSpec(ctx, x, rs); err != nil {
				return err
			}
		}
	}

	allPrivs := n.Privileges == nil
	var privs aclMode
	var colPrivs []*nodes.AccessPriv
	if n.Privileges != nil {
		for _, p := range n.Privileges.Items {
			ap := p.(*nodes.AccessPriv)
			if ap.Cols != nil {
				if n.Objtype != nodes.OBJECT_TABLE {
					return pgerr.New(pgerr.InvalidGrantOperation, "column privileges are only valid for relations")
				}
				colPrivs = append(colPrivs, ap)
				continue
			}
			priv, err := stringToPrivilege(ap.PrivName)
			if err != nil {
				return err
			}
			if priv&^allowed != 0 {
				return pgerr.New(pgerr.InvalidGrantOperation, "invalid privilege type %s for %s", privilegeToString(priv), noun)
			}
			privs |= priv
		}
	}

	for _, cl := range rels {
		if err := grantRelation(ctx, x, n, cl, allPrivs, privs, colPrivs); err != nil {
			return err
		}
	}
	if n.Objtype == nodes.OBJECT_TABLE || n.Objtype == nodes.OBJECT_SEQUENCE || !grantOptionToPublic(n) {
		return nil
	}
	// The other objects reach merge_acl_with_grant one by one; ALL FUNCTIONS IN SCHEMA has none to reach in an empty schema.
	found := n.Targtype == nodes.ACL_TARGET_OBJECT
	if !found {
		for _, obj := range n.Objects.Items {
			nsp, err := x.Tx.NamespaceByName(ctx, dropNames(obj)[0])
			if err != nil {
				return err
			}
			if found, err = hasFunctions(ctx, x, nsp.OID); err != nil || found {
				break
			}
		}
	}
	if found {
		return errGrantOptionToPublic()
	}
	return nil
}

// grantOptionToPublic reports a GRANT ... WITH GRANT OPTION that names PUBLIC, which merge_acl_with_grant (aclchk.c:207)
// refuses for every object it reaches.
func grantOptionToPublic(n *nodes.GrantStmt) bool {
	if !n.IsGrant || !n.GrantOption || n.Grantees == nil {
		return false
	}
	for _, g := range n.Grantees.Items {
		if nodes.RoleSpecType(g.(*nodes.RoleSpec).Roletype) == nodes.ROLESPEC_PUBLIC {
			return true
		}
	}
	return false
}

func errGrantOptionToPublic() error {
	return pgerr.New(pgerr.InvalidGrantOperation, "grant options can only be granted to roles")
}

// hasFunctions is whether the schema has a function that ALL FUNCTIONS IN SCHEMA reaches: one that is not a procedure.
func hasFunctions(ctx context.Context, x *Ctx, nsp uint32) (bool, error) {
	r, err := x.Conn.Query(ctx, `SELECT 1 FROM pg_proc WHERE pronamespace = ? AND prokind <> 'p' LIMIT 1`, int64(nsp))
	if err != nil {
		return false, err
	}
	defer r.Close()
	if err := r.Next(make([]driver.Value, 1)); err != nil {
		if err == io.EOF {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// grantObjects is objectNamesToOids (aclchk.c:623): the objects must be there. It returns the relations of a
// GRANT on tables or sequences, for the checks that ExecGrant_Relation makes on each.
func grantObjects(ctx context.Context, x *Ctx, n *nodes.GrantStmt) ([]*catalog.Class, error) {
	var rels []*catalog.Class
	for _, obj := range n.Objects.Items {
		switch n.Objtype {
		case nodes.OBJECT_TABLE, nodes.OBJECT_SEQUENCE:
			cl, err := openRelation(ctx, x, obj.(*nodes.RangeVar))
			if err != nil {
				return nil, err
			}
			rels = append(rels, cl)
		case nodes.OBJECT_SCHEMA:
			name := dropNames(obj)[0]
			nsp, err := x.Tx.NamespaceByName(ctx, name)
			if err != nil {
				return nil, err
			}
			if nsp == nil {
				return nil, pgerr.New(pgerr.UndefinedSchema, `schema "%s" does not exist`, name)
			}
		case nodes.OBJECT_DATABASE:
			name := dropNames(obj)[0]
			ok, err := databaseExists(ctx, x, name)
			if err != nil {
				return nil, err
			}
			if !ok {
				return nil, pgerr.New(pgerr.UndefinedDatabase, `database "%s" does not exist`, name)
			}
		case nodes.OBJECT_FUNCTION:
			if _, err := dropFunction(ctx, x, obj, false); err != nil {
				return nil, err
			}
		}
	}
	return rels, nil
}

// grantObjectsInSchema is objectsInSchemaToOids (aclchk.c:723): the schemas must be there. It returns the
// relations that ALL TABLES or ALL SEQUENCES IN SCHEMA name.
func grantObjectsInSchema(ctx context.Context, x *Ctx, n *nodes.GrantStmt) ([]*catalog.Class, error) {
	var rels []*catalog.Class
	for _, obj := range n.Objects.Items {
		name := dropNames(obj)[0]
		nsp, err := x.Tx.NamespaceByName(ctx, name)
		if err != nil {
			return nil, err
		}
		if nsp == nil {
			return nil, pgerr.New(pgerr.UndefinedSchema, `schema "%s" does not exist`, name)
		}
		if n.Objtype == nodes.OBJECT_FUNCTION {
			continue
		}
		kinds := `'r', 'v', 'm', 'f', 'p'`
		if n.Objtype == nodes.OBJECT_SEQUENCE {
			kinds = `'S'`
		}
		oids, err := relationOIDsInSchema(ctx, x, nsp.OID, kinds)
		if err != nil {
			return nil, err
		}
		for _, oid := range oids {
			cl, err := x.Tx.Class(ctx, oid)
			if err != nil {
				return nil, err
			}
			if cl == nil {
				return nil, pgerr.New(pgerr.InternalError, "cache lookup failed for relation %d", oid)
			}
			rels = append(rels, cl)
		}
	}
	return rels, nil
}

// relationOIDsInSchema is the scan of pg_class that objectsInSchemaToOids makes, in OID order.
func relationOIDsInSchema(ctx context.Context, x *Ctx, nsp uint32, kinds string) ([]uint32, error) {
	r, err := x.Conn.Query(ctx, `SELECT oid FROM pg_class WHERE relnamespace = ? AND relkind IN (`+kinds+`) ORDER BY oid`, int64(nsp))
	if err != nil {
		return nil, err
	}
	defer r.Close()
	var oids []uint32
	dest := make([]driver.Value, 1)
	for {
		if err := r.Next(dest); err != nil {
			if err == io.EOF {
				return oids, nil
			}
			return nil, err
		}
		oids = append(oids, uint32(dest[0].(int64)))
	}
}

// databaseExists is get_database_oid (dbcommands.c:3207) with missing_ok.
func databaseExists(ctx context.Context, x *Ctx, name string) (bool, error) {
	r, err := x.Conn.Query(ctx, `SELECT 1 FROM pg_database WHERE datname = ?`, name)
	if err != nil {
		return false, err
	}
	defer r.Close()
	if err := r.Next(make([]driver.Value, 1)); err != nil {
		if err == io.EOF {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// grantRelation is the part of ExecGrant_Relation (aclchk.c:1785) that checks a relation against the privileges
// of the statement, and its column privileges against the columns of the relation.
func grantRelation(ctx context.Context, x *Ctx, n *nodes.GrantStmt, cl *catalog.Class, allPrivs bool, privs aclMode, colPrivs []*nodes.AccessPriv) error {
	switch cl.Kind {
	case 'i', 'I':
		return pgerr.New(pgerr.WrongObjectType, `"%s" is an index`, cl.Name)
	case 'c':
		return pgerr.New(pgerr.WrongObjectType, `"%s" is a composite type`, cl.Name)
	}
	sequence := cl.Kind == 'S'
	if n.Objtype == nodes.OBJECT_SEQUENCE && !sequence {
		return pgerr.New(pgerr.WrongObjectType, `"%s" is not a sequence`, cl.Name)
	}
	if !allPrivs && n.Objtype == nodes.OBJECT_TABLE {
		if sequence && privs&^aclAllSequence != 0 {
			// For backward compatibility the table syntax only warns for a privilege that a sequence lacks.
			x.warning(pgerr.InvalidGrantOperation, "", `sequence "%s" only supports USAGE, SELECT, and UPDATE privileges`, cl.Name)
		}
		if !sequence && privs&^aclAllRelation != 0 {
			return pgerr.New(pgerr.InvalidGrantOperation, "invalid privilege type %s for table", "USAGE")
		}
	}
	// The privileges of the relation are merged into its ACL before those of the columns are expanded
	// (ExecGrant_Relation), which is where the grant option to PUBLIC is refused.
	relPrivs := privs
	if sequence && n.Objtype == nodes.OBJECT_TABLE {
		relPrivs &= aclAllSequence
	}
	if (allPrivs || relPrivs != 0) && grantOptionToPublic(n) {
		return errGrantOptionToPublic()
	}
	for _, ap := range colPrivs {
		priv := aclAllColumn
		if ap.PrivName != "" {
			var err error
			if priv, err = stringToPrivilege(ap.PrivName); err != nil {
				return err
			}
		}
		if priv&^aclAllColumn != 0 {
			return pgerr.New(pgerr.InvalidGrantOperation, "invalid privilege type %s for column", privilegeToString(priv))
		}
		if sequence && priv&^aclSelect != 0 {
			x.warning(pgerr.InvalidGrantOperation, "", `sequence "%s" only supports SELECT column privileges`, cl.Name)
		}
		for _, c := range ap.Cols.Items {
			col := c.(*nodes.String).Str
			a, err := columnByName(ctx, x, cl.OID, col)
			if err != nil {
				return err
			}
			if a == nil {
				return pgerr.New(pgerr.UndefinedColumn, `column "%s" of relation "%s" does not exist`, col, cl.Name)
			}
		}
	}
	if grantOptionToPublic(n) {
		return errGrantOptionToPublic()
	}
	return nil
}

// alterDefaultPrivileges is ExecAlterDefaultPrivilegesStmt (aclchk.c:917) with SetDefaultACLsInSchemas and the
// checks of SetDefaultACL: it makes every check that PostgreSQL makes, in its order, and writes no pg_default_acl
// row, as pqlite has no privileges to apply to the objects created later. The permission check on FOR ROLE passes:
// every role is a superuser.
func alterDefaultPrivileges(ctx context.Context, x *Ctx, n *nodes.AlterDefaultPrivilegesStmt) error {
	var schemas, roles *nodes.DefElem
	if n.Options != nil {
		for _, o := range n.Options.Items {
			def := o.(*nodes.DefElem)
			opt := &roles
			if def.Defname == "schemas" {
				opt = &schemas
			}
			if *opt != nil {
				return x.conflictingDefElem(def)
			}
			*opt = def
		}
	}
	a := n.Action
	if a.Grantees != nil {
		for _, g := range a.Grantees.Items {
			rs := g.(*nodes.RoleSpec)
			if nodes.RoleSpecType(rs.Roletype) == nodes.ROLESPEC_PUBLIC {
				continue
			}
			if _, _, err := roleSpec(ctx, x, rs); err != nil {
				return err
			}
		}
	}

	var noun string
	var allowed aclMode
	switch a.Objtype {
	case nodes.OBJECT_TABLE:
		noun, allowed = "relation", aclAllRelation
	case nodes.OBJECT_SEQUENCE:
		noun, allowed = "sequence", aclAllSequence
	case nodes.OBJECT_FUNCTION:
		noun, allowed = "function", aclAllFunction
	case nodes.OBJECT_TYPE:
		noun, allowed = "type", aclAllType
	case nodes.OBJECT_SCHEMA:
		noun, allowed = "schema", aclAllSchema
	case nodes.OBJECT_LARGEOBJECT:
		noun, allowed = "large object", aclAllLargeObj
	default:
		return unsupported()
	}
	if a.Privileges != nil {
		for _, p := range a.Privileges.Items {
			ap := p.(*nodes.AccessPriv)
			if ap.Cols != nil {
				return pgerr.New(pgerr.InvalidGrantOperation, "default privileges cannot be set for columns")
			}
			priv, err := stringToPrivilege(ap.PrivName)
			if err != nil {
				return err
			}
			if priv&^allowed != 0 {
				return pgerr.New(pgerr.InvalidGrantOperation, "invalid privilege type %s for %s", privilegeToString(priv), noun)
			}
		}
	}

	// SetDefaultACLsInSchemas for each role: one SetDefaultACL for the database, or one per schema.
	inSchemas := func() error {
		if schemas == nil {
			return setDefaultACL(a, false)
		}
		for _, name := range schemas.Arg.(*nodes.List).Items {
			nsp, err := x.Tx.NamespaceByName(ctx, name.(*nodes.String).Str)
			if err != nil {
				return err
			}
			if nsp == nil {
				return pgerr.New(pgerr.UndefinedSchema, `schema "%s" does not exist`, name.(*nodes.String).Str)
			}
			if err := setDefaultACL(a, true); err != nil {
				return err
			}
		}
		return nil
	}
	if roles == nil {
		return inSchemas()
	}
	for _, r := range roles.Arg.(*nodes.List).Items {
		if _, _, err := roleSpec(ctx, x, r.(*nodes.RoleSpec)); err != nil {
			return err
		}
		if err := inSchemas(); err != nil {
			return err
		}
	}
	return nil
}

// setDefaultACL is the checks of SetDefaultACL (aclchk.c:1148): IN SCHEMA with SCHEMAS or LARGE OBJECTS, and
// merge_acl_with_grant's refusal of a grant option to PUBLIC.
func setDefaultACL(a *nodes.GrantStmt, inSchema bool) error {
	if inSchema && (a.Objtype == nodes.OBJECT_SCHEMA || a.Objtype == nodes.OBJECT_LARGEOBJECT) {
		what := "GRANT/REVOKE ON SCHEMAS"
		if a.Objtype == nodes.OBJECT_LARGEOBJECT {
			what = "GRANT/REVOKE ON LARGE OBJECTS"
		}
		return pgerr.New(pgerr.InvalidGrantOperation, "cannot use IN SCHEMA clause when using %s", what)
	}
	if grantOptionToPublic(a) {
		return errGrantOptionToPublic()
	}
	return nil
}
