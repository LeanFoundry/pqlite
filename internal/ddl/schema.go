package ddl

import (
	"context"
	"database/sql/driver"
	"io"
	"strings"

	"github.com/LeanFoundry/pqlite/internal/analyze"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/sqlitex"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// RoleOID is get_role_oid (acl.c): the OID of the role named name, or 42704.
func RoleOID(ctx context.Context, conn *sqlitex.Conn, name string) (uint32, error) {
	r, err := conn.Query(ctx, `SELECT oid FROM pg_authid WHERE rolname = ?`, name)
	if err != nil {
		return 0, err
	}
	defer r.Close()
	dest := make([]driver.Value, 1)
	if err := r.Next(dest); err != nil {
		if err == io.EOF {
			return 0, pgerr.New(pgerr.UndefinedObject, `role "%s" does not exist`, name)
		}
		return 0, err
	}
	oid, ok := dest[0].(int64)
	if !ok {
		return 0, pgerr.New(pgerr.InternalError, "pg_authid oid is %v, want an integer", dest[0])
	}
	return uint32(oid), nil
}

// roleSpec is get_rolespec_oid (acl.c:5614) with the name of the role: CURRENT_ROLE, CURRENT_USER
// and SESSION_USER are the user of the session, which pqlite has no SET ROLE to change.
func roleSpec(ctx context.Context, x *Ctx, rs *nodes.RoleSpec) (uint32, string, error) {
	switch nodes.RoleSpecType(rs.Roletype) {
	case nodes.ROLESPEC_CSTRING:
		oid, err := RoleOID(ctx, x.Conn, rs.Rolename)
		return oid, rs.Rolename, err
	case nodes.ROLESPEC_CURRENT_ROLE, nodes.ROLESPEC_CURRENT_USER, nodes.ROLESPEC_SESSION_USER:
		return x.Owner, x.User, nil
	case nodes.ROLESPEC_PUBLIC:
		return 0, "", pgerr.New(pgerr.UndefinedObject, `role "%s" does not exist`, "public")
	}
	return 0, "", pgerr.New(pgerr.InternalError, "unexpected role type %d", rs.Roletype)
}

// reservedSchemaName is the check of CreateSchemaCommand (schemacmds.c:106) and RenameSchema
// (schemacmds.c:290) with allowSystemTableMods off: IsReservedName (catalog.c:319) is the prefix "pg_".
func reservedSchemaName(name string) error {
	if !strings.HasPrefix(name, "pg_") {
		return nil
	}
	e := pgerr.New(pgerr.ReservedName, `unacceptable schema name "%s"`, name)
	e.Detail = `The prefix "pg_" is reserved for system schemas.`
	return e
}

// createSchema is CreateSchemaCommand (schemacmds.c:52). The privilege checks (CREATE on the
// database, check_can_set_role) pass: the roles pqlite has are superusers.
func createSchema(ctx context.Context, x *Ctx, n *nodes.CreateSchemaStmt) error {
	owner, ownerName := x.Owner, x.User
	if n.Authrole != nil {
		var err error
		if owner, ownerName, err = roleSpec(ctx, x, n.Authrole); err != nil {
			return err
		}
	}
	name := n.Schemaname
	if name == "" {
		name = ownerName
	}
	if err := reservedSchemaName(name); err != nil {
		return err
	}
	if n.IfNotExists {
		ns, err := x.Tx.NamespaceByName(ctx, name)
		if err != nil {
			return err
		}
		if ns != nil {
			x.notice(pgerr.DuplicateSchema, `schema "%s" already exists, skipping`, name)
			return nil
		}
	}
	if err := namespaceCreate(ctx, x, name, owner); err != nil {
		return err
	}
	elts, err := transformSchemaElements(n.SchemaElts, name)
	if err != nil {
		return err
	}
	in, err := x.inSchema(ctx, name)
	if err != nil {
		return err
	}
	for _, el := range elts {
		if _, err := Exec(ctx, in, el); err != nil {
			return err
		}
	}
	return nil
}

// namespaceCreate is NamespaceCreate (pg_namespace.c:43) for a schema that is not temporary. The
// owner dependency (recordDependencyOnOwner, pg_shdepend.c:169) is not recorded: the only roles
// pqlite has are the ones initdb creates, which are pinned, and recordSharedDependencyOn records
// nothing for a pinned referenced object (pg_shdepend.c:148). There is no default ACL, so the schema
// has none.
func namespaceCreate(ctx context.Context, x *Ctx, name string, owner uint32) error {
	ns, err := x.Tx.NamespaceByName(ctx, name)
	if err != nil {
		return err
	}
	if ns != nil {
		return pgerr.New(pgerr.DuplicateSchema, `schema "%s" already exists`, name)
	}
	_, err = x.Tx.InsertNamespace(ctx, name, owner)
	return err
}

// inSchema returns a copy of x for the elements of CREATE SCHEMA, which run with search_path set to
// the new schema followed by the old setting, so that the schema creates the objects (schemacmds.c:166-178).
// It is not top level.
func (x *Ctx) inSchema(ctx context.Context, name string) (*Ctx, error) {
	p, err := x.Tx.ResolveSearchPath(ctx, append([]string{name}, x.Names...), x.User, x.Path.Temp)
	if err != nil {
		return nil, err
	}
	c := new(Ctx)
	*c = *x
	c.Path, c.TopLevel = p, false
	if x.Analyzer != nil {
		c.Analyzer = func() *analyze.Analyzer {
			a := x.Analyzer()
			a.Path = c.Path
			return a
		}
	}
	return c, nil
}

// transformSchemaElements is transformCreateSchemaStmtElements (parse_utilcmd.c:4121): it puts the
// elements in the order sequences, tables, views, indexes, triggers, grants, and names the schema in
// each that has no schema of its own.
func transformSchemaElements(elts *nodes.List, schema string) ([]nodes.Node, error) {
	var seqs, tables, views, indexes, triggers, grants []nodes.Node
	if elts == nil {
		return nil, nil
	}
	for _, el := range elts.Items {
		var rv *nodes.RangeVar
		var into *[]nodes.Node
		switch el := el.(type) {
		case *nodes.CreateSeqStmt:
			rv, into = el.Sequence, &seqs
		case *nodes.CreateStmt:
			rv, into = el.Relation, &tables
		case *nodes.ViewStmt:
			rv, into = el.View, &views
		case *nodes.IndexStmt:
			rv, into = el.Relation, &indexes
		case *nodes.CreateTrigStmt:
			rv, into = el.Relation, &triggers
		case *nodes.GrantStmt:
			into = &grants
		default:
			return nil, pgerr.New(pgerr.InternalError, "unrecognized node type: %T", el)
		}
		if rv != nil {
			if err := setSchemaName(schema, &rv.Schemaname); err != nil {
				return nil, err
			}
		}
		*into = append(*into, el)
	}
	var out []nodes.Node
	for _, l := range [][]nodes.Node{seqs, tables, views, indexes, triggers, grants} {
		out = append(out, l...)
	}
	return out, nil
}

// setSchemaName is setSchemaName (parse_utilcmd.c:4224): it sets the schema of an element, or checks
// the one it has.
func setSchemaName(contextSchema string, stmtSchema *string) error {
	switch {
	case *stmtSchema == "":
		*stmtSchema = contextSchema
	case *stmtSchema != contextSchema:
		return pgerr.New(pgerr.InvalidSchemaDefinition,
			"CREATE specifies a schema (%s) different from the one being created (%s)", *stmtSchema, contextSchema)
	}
	return nil
}

// renameSchema is RenameSchema (schemacmds.c:249). The owner and CREATE privilege checks pass, as in
// createSchema.
func renameSchema(ctx context.Context, x *Ctx, oldname, newname string) error {
	ns, err := x.Tx.NamespaceByName(ctx, oldname)
	if err != nil {
		return err
	}
	if ns == nil {
		return pgerr.New(pgerr.UndefinedSchema, `schema "%s" does not exist`, oldname)
	}
	exists, err := x.Tx.NamespaceByName(ctx, newname)
	if err != nil {
		return err
	}
	if exists != nil {
		return pgerr.New(pgerr.DuplicateSchema, `schema "%s" already exists`, newname)
	}
	if err := reservedSchemaName(newname); err != nil {
		return err
	}
	renamed := *ns
	renamed.Name = newname
	return x.Tx.UpdateNamespace(ctx, &renamed)
}
