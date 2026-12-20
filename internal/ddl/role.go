package ddl

import (
	"context"
	"database/sql/driver"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// Roles are rows of pg_authid and pg_auth_members and grant nothing: pqlite has no privileges to check, and the one
// role that connects is the configured user, who is a superuser. So the checks of user.c that look at the privileges
// of the current user pass, the grantor that a statement records is the bootstrap superuser, and the roles' attributes
// (LOGIN, SUPERUSER, ...) are stored and have no effect.

// authIDRelationID is the classid of pg_authid; tablespaceRelationID is in tablespace.go.
const authIDRelationID = 1260

// databaseRelationID is the classid of pg_database.
const databaseRelationID = 1262

// reservedRoleName is IsReservedName (catalog.c:319), the prefix "pg_", as CreateRole, RenameRole and check_rolespec_name
// (acl.c:5721) use it. detail is the DETAIL of the error, empty for none.
func reservedRoleName(name, detail string) error {
	if !strings.HasPrefix(name, "pg_") {
		return nil
	}
	e := pgerr.New(pgerr.ReservedName, `role name "%s" is reserved`, name)
	e.Detail = detail
	return e
}

const reservedRoleDetail = `Role names starting with "pg_" are reserved.`

// roleRef is a role of a statement: its OID and the name that the messages use, which is get_rolespec_name (acl.c:5695).
type roleRef struct {
	oid  uint32
	name string
}

// roleRefs is roleSpecsToIds (user.c:1646): the roles of a list of RoleSpecs, in order.
func roleRefs(ctx context.Context, x *Ctx, list *nodes.List) ([]roleRef, error) {
	if list == nil {
		return nil, nil
	}
	var out []roleRef
	for _, it := range list.Items {
		oid, name, err := roleSpec(ctx, x, it.(*nodes.RoleSpec))
		if err != nil {
			return nil, err
		}
		out = append(out, roleRef{oid, name})
	}
	return out, nil
}

// roleSpecRow is get_rolespec_tuple (acl.c:5568): the pg_authid row of a RoleSpec, 42704 if there is none.
func roleSpecRow(ctx context.Context, x *Ctx, rs *nodes.RoleSpec) (*catalog.Role, error) {
	oid, name, err := roleSpec(ctx, x, rs)
	if err != nil {
		return nil, err
	}
	r, err := x.Tx.RoleByOID(ctx, oid)
	if err != nil {
		return nil, err
	}
	if r == nil {
		return nil, pgerr.New(pgerr.UndefinedObject, `role "%s" does not exist`, name)
	}
	return r, nil
}

// roleNamed is get_role_oid (acl.c:5651) with the row: the role called name, 42704 if there is none.
func roleNamed(ctx context.Context, x *Ctx, name string) (*catalog.Role, error) {
	r, err := x.Tx.RoleByName(ctx, name)
	if err != nil {
		return nil, err
	}
	if r == nil {
		return nil, pgerr.New(pgerr.UndefinedObject, `role "%s" does not exist`, name)
	}
	return r, nil
}

// roleOptions are the options of CREATE ROLE and ALTER ROLE by name, each the DefElem that gave it.
type roleOptions struct {
	password, super, inherit, createRole, createDB, canLogin, replication, connLimit *nodes.DefElem
	addRoleTo, roleMembers, adminMembers, validUntil, bypassRLS                      *nodes.DefElem
}

// extractRoleOptions is the loop over the options of CreateRole (user.c:200) and AlterRole (user.c:658): a repeated
// option is 42601, and a name that the statement does not have is XX000. Only CREATE has SYSID, IN ROLE and ADMIN; ALTER
// has ROLE and USER for the members only if action is not 0.
func extractRoleOptions(x *Ctx, options *nodes.List, create bool, action int) (*roleOptions, error) {
	o := &roleOptions{}
	if options == nil {
		return o, nil
	}
	for _, it := range options.Items {
		def := it.(*nodes.DefElem)
		var slot **nodes.DefElem
		switch def.Defname {
		case "password":
			slot = &o.password
		case "sysid":
			if create {
				x.notice(pgerr.SuccessfulCompletion, "SYSID can no longer be specified")
				continue
			}
		case "superuser":
			slot = &o.super
		case "inherit":
			slot = &o.inherit
		case "createrole":
			slot = &o.createRole
		case "createdb":
			slot = &o.createDB
		case "canlogin":
			slot = &o.canLogin
		case "isreplication":
			slot = &o.replication
		case "connectionlimit":
			slot = &o.connLimit
		case "addroleto":
			if create {
				slot = &o.addRoleTo
			}
		case "rolemembers":
			if create || action != 0 {
				slot = &o.roleMembers
			}
		case "adminmembers":
			if create {
				slot = &o.adminMembers
			}
		case "validUntil":
			slot = &o.validUntil
		case "bypassrls":
			slot = &o.bypassRLS
		}
		if slot == nil {
			return nil, pgerr.New(pgerr.InternalError, `option "%s" not recognized`, def.Defname)
		}
		if *slot != nil {
			return nil, x.conflictingDefElem(def)
		}
		*slot = def
	}
	return o, nil
}

// boolOpt is boolVal of the option def, or dflt if def is nil.
func boolOpt(def *nodes.DefElem, dflt bool) bool {
	if def == nil {
		return dflt
	}
	return def.Arg.(*nodes.Boolean).Boolval
}

// connLimitOpt is the connection limit of an option: 22023 below -1 (user.c:292).
func connLimitOpt(def *nodes.DefElem) (int32, error) {
	if def == nil {
		return -1, nil
	}
	n := def.Arg.(*nodes.Integer).Ival
	if n < -1 {
		return 0, pgerr.New(pgerr.InvalidParameterValue, "invalid connection limit: %d", n)
	}
	return int32(n), nil
}

// validUntilOpt is timestamptz_in of the VALID UNTIL string, in the stored form of the type.
func validUntilOpt(x *Ctx, def *nodes.DefElem) (driver.Value, error) {
	t, _ := pgtypes.Lookup(1184)
	env := pgtypes.DefaultEnv()
	if x.Fn != nil && x.Fn.Env != nil {
		env = x.Fn.Env
	}
	return t.In(def.Arg.(*nodes.String).Str, -1, env)
}

// emptyPassword is the NOTICE of CreateRole (user.c:455) and AlterRole (user.c:903) for the password ”: the password is
// cleared, as a client that sends an empty password sends none. A password that is not empty is checked for nothing and
// is not stored: pqlite's one role that connects takes its password from its configuration.
func emptyPassword(x *Ctx, def *nodes.DefElem) bool {
	if def == nil || def.Arg == nil || def.Arg.(*nodes.String).Str != "" {
		return false
	}
	x.notice(pgerr.SuccessfulCompletion, "empty string is not a valid password, clearing password")
	return true
}

// createRole is CreateRole (user.c:132).
func createRole(ctx context.Context, x *Ctx, n *nodes.CreateRoleStmt) error {
	o, err := extractRoleOptions(x, n.Options, true, 0)
	if err != nil {
		return err
	}
	connLimit, err := connLimitOpt(o.connLimit)
	if err != nil {
		return err
	}
	if err := reservedRoleName(n.Role, reservedRoleDetail); err != nil {
		return err
	}
	if existing, err := x.Tx.RoleByName(ctx, n.Role); err != nil {
		return err
	} else if existing != nil {
		return pgerr.New(pgerr.DuplicateObject, `role "%s" already exists`, n.Role)
	}
	r := &catalog.Role{Name: n.Role, Super: boolOpt(o.super, false), Inherit: boolOpt(o.inherit, true), CreateRole: boolOpt(o.createRole, false),
		CreateDB: boolOpt(o.createDB, false), CanLogin: boolOpt(o.canLogin, n.StmtType == nodes.ROLESTMT_USER), Replication: boolOpt(o.replication, false),
		BypassRLS: boolOpt(o.bypassRLS, false), ConnLimit: connLimit}
	if o.validUntil != nil {
		if r.ValidUntil, err = validUntilOpt(x, o.validUntil); err != nil {
			return err
		}
	}
	emptyPassword(x, o.password)
	if r.OID, err = x.Tx.NewOID(ctx); err != nil {
		return err
	}
	if err := x.Tx.InsertRole(ctx, r); err != nil {
		return err
	}
	popt := grantRoleOptions{set: true}
	// The new role is a member of each role of IN ROLE; the grants are made as the bootstrap superuser, as the user is one.
	if o.addRoleTo != nil {
		this := []roleRef{{r.OID, n.Role}}
		for _, it := range o.addRoleTo.Arg.(*nodes.List).Items {
			old, err := roleSpecRow(ctx, x, it.(*nodes.RoleSpec))
			if err != nil {
				return err
			}
			if err := checkRoleMembershipAuthorization(old, true); err != nil {
				return err
			}
			if err := addRoleMems(ctx, x, old.Name, old.OID, this, 0, popt); err != nil {
				return err
			}
		}
	}
	for _, m := range []struct {
		def   *nodes.DefElem
		admin bool
	}{{o.roleMembers, false}, {o.adminMembers, true}} {
		var list *nodes.List
		if m.def != nil {
			list = m.def.Arg.(*nodes.List)
		}
		members, err := roleRefs(ctx, x, list)
		if err != nil {
			return err
		}
		if m.admin {
			popt.specified |= grantRoleSpecifiedAdmin
			popt.admin = true
		}
		if err := addRoleMems(ctx, x, n.Role, r.OID, members, 0, popt); err != nil {
			return err
		}
	}
	return nil
}

// alterRole is AlterRole (user.c:619).
func alterRole(ctx context.Context, x *Ctx, n *nodes.AlterRoleStmt) error {
	if n.Role.Roletype == int(nodes.ROLESPEC_CSTRING) {
		if err := reservedRoleName(n.Role.Rolename, "Cannot alter reserved roles."); err != nil {
			return err
		}
	}
	o, err := extractRoleOptions(x, n.Options, false, n.Action)
	if err != nil {
		return err
	}
	connLimit, err := connLimitOpt(o.connLimit)
	if err != nil {
		return err
	}
	old, err := roleSpecRow(ctx, x, n.Role)
	if err != nil {
		return err
	}
	r := *old
	var validUntil driver.Value
	if o.validUntil != nil {
		if validUntil, err = validUntilOpt(x, o.validUntil); err != nil {
			return err
		}
		r.ValidUntil = validUntil
	}
	if o.super != nil {
		super := boolOpt(o.super, false)
		if !super && old.OID == pgoid.BOOTSTRAP_SUPERUSERID {
			e := pgerr.New(pgerr.FeatureNotSupported, "permission denied to alter role")
			e.Detail = "The bootstrap superuser must have the SUPERUSER attribute."
			return e
		}
		r.Super = super
	}
	if o.inherit != nil {
		r.Inherit = boolOpt(o.inherit, false)
	}
	if o.createRole != nil {
		r.CreateRole = boolOpt(o.createRole, false)
	}
	if o.createDB != nil {
		r.CreateDB = boolOpt(o.createDB, false)
	}
	if o.canLogin != nil {
		r.CanLogin = boolOpt(o.canLogin, false)
	}
	if o.replication != nil {
		r.Replication = boolOpt(o.replication, false)
	}
	if o.connLimit != nil {
		r.ConnLimit = connLimit
	}
	if o.bypassRLS != nil {
		r.BypassRLS = boolOpt(o.bypassRLS, false)
	}
	// PASSWORD NULL and PASSWORD '' clear the password; any other is not stored (see emptyPassword).
	if o.password != nil && (o.password.Arg == nil || emptyPassword(x, o.password)) {
		r.Password = nil
	}
	if err := x.Tx.UpdateRole(ctx, &r); err != nil {
		return err
	}
	if o.roleMembers == nil {
		return nil
	}
	members, err := roleRefs(ctx, x, o.roleMembers.Arg.(*nodes.List))
	if err != nil {
		return err
	}
	popt := grantRoleOptions{set: true}
	if n.Action == 1 {
		return addRoleMems(ctx, x, old.Name, old.OID, members, 0, popt)
	}
	return delRoleMems(ctx, x, old.Name, old.OID, members, 0, popt, false)
}

// renameRole is RenameRole (user.c:1334).
func renameRole(ctx context.Context, x *Ctx, oldName, newName string) error {
	old, err := roleNamed(ctx, x, oldName)
	if err != nil {
		return err
	}
	if old.OID == x.Owner {
		return pgerr.New(pgerr.FeatureNotSupported, "session user cannot be renamed")
	}
	if err := reservedRoleName(old.Name, reservedRoleDetail); err != nil {
		return err
	}
	if err := reservedRoleName(newName, reservedRoleDetail); err != nil {
		return err
	}
	if other, err := x.Tx.RoleByName(ctx, newName); err != nil {
		return err
	} else if other != nil {
		return pgerr.New(pgerr.DuplicateObject, `role "%s" already exists`, newName)
	}
	renamed := *old
	renamed.Name = newName
	return x.Tx.UpdateRole(ctx, &renamed)
}

// dropRole is DropRole (user.c:1090).
func dropRole(ctx context.Context, x *Ctx, n *nodes.DropRoleStmt) error {
	var oids []uint32
	for _, it := range n.Roles.Items {
		rs := it.(*nodes.RoleSpec)
		// The parser of PostgreSQL makes PUBLIC of the name public, quoted or not; omni keeps it a name.
		if rs.Roletype != int(nodes.ROLESPEC_CSTRING) || rs.Rolename == "public" {
			return pgerr.New(pgerr.InvalidParameterValue, "cannot use special role specifier in DROP ROLE")
		}
		r, err := x.Tx.RoleByName(ctx, rs.Rolename)
		if err != nil {
			return err
		}
		if r == nil {
			if !n.MissingOk {
				return pgerr.New(pgerr.UndefinedObject, `role "%s" does not exist`, rs.Rolename)
			}
			x.notice(pgerr.SuccessfulCompletion, `role "%s" does not exist, skipping`, rs.Rolename)
			continue
		}
		if r.OID == x.Owner {
			return pgerr.New(pgerr.ObjectInUse, "current user cannot be dropped")
		}
		// The memberships that have the role as role or member go silently; a grant that it made stays, and fails
		// the dependency check below.
		if err := x.Tx.DeleteAuthMembersOf(ctx, r.OID); err != nil {
			return err
		}
		if !slices.Contains(oids, r.OID) {
			oids = append(oids, r.OID)
		}
	}
	for _, oid := range oids {
		r, err := x.Tx.RoleByOID(ctx, oid)
		if err != nil {
			return err
		}
		if r == nil {
			return pgerr.New(pgerr.InternalError, "could not find tuple for role %d", oid)
		}
		if err := checkRoleDependencies(ctx, x, r); err != nil {
			return err
		}
		if err := x.Tx.DeleteRole(ctx, oid); err != nil {
			return err
		}
	}
	return nil
}

// roleDependency is a row that pg_shdepend would have for the role: an object that it owns.
type roleDependency struct {
	class, oid uint32
	desc       string
}

// checkRoleDependencies is checkSharedDependencies (pg_shdepend.c:677) for a role: a role that the system requires
// cannot be dropped, nor one that owns an object. pqlite has no pg_shdepend, so the objects come from the owner
// columns, which are all the dependencies that a role can have: it has no privileges to depend on.
func checkRoleDependencies(ctx context.Context, x *Ctx, r *catalog.Role) error {
	if catalog.IsPinned(authIDRelationID, r.OID) {
		return pgerr.New(pgerr.DependentObjectsStillExist, "cannot drop role %s because it is required by the database system", r.Name)
	}
	var deps []roleDependency
	owned := func(class uint32, query string, describe func(oid uint32, name string) (string, error)) error {
		rows, err := x.Conn.Query(ctx, query, int64(r.OID))
		if err != nil {
			return err
		}
		defer rows.Close()
		type row struct {
			oid  uint32
			name string
		}
		var found []row
		for {
			dest := make([]driver.Value, 2)
			if err := rows.Next(dest); err != nil {
				if err == io.EOF {
					break
				}
				return err
			}
			name, _ := dest[1].(string)
			found = append(found, row{uint32(dest[0].(int64)), name})
		}
		for _, f := range found {
			desc, err := describe(f.oid, f.name)
			if err != nil {
				return err
			}
			deps = append(deps, roleDependency{class, f.oid, desc})
		}
		return nil
	}
	describeObject := func(class uint32) func(uint32, string) (string, error) {
		return func(oid uint32, _ string) (string, error) {
			return Describe(ctx, x.Tx.Snapshot, x.Path, catalog.ObjectAddress{ClassID: class, ObjectID: oid})
		}
	}
	named := func(what string) func(uint32, string) (string, error) {
		return func(_ uint32, name string) (string, error) { return what + " " + name, nil }
	}
	// An index has no owner dependency (index_create records none), a composite type has it on its pg_type row
	// and a TOAST table has none (heap_create_with_catalog, heap.c:1784), so the owner scan skips relkinds i, I, c and t.
	// A type has none if it is an array type
	// that PostgreSQL made, a multirange, or the row type of a relation that is not a composite type: it is dependent
	// on the type or the relation (GenerateTypeDependencies, pg_type.c:626).
	for _, q := range []struct {
		class uint32
		sql   string
		desc  func(uint32, string) (string, error)
	}{
		{relationRelationID, `SELECT oid, '' FROM pg_class WHERE relowner = ? AND relkind NOT IN ('i', 'I', 'c', 't')`, describeObject(relationRelationID)},
		{namespaceRelationID, `SELECT oid, '' FROM pg_namespace WHERE nspowner = ?`, describeObject(namespaceRelationID)},
		{procedureRelationID, `SELECT oid, '' FROM pg_proc WHERE proowner = ?`, describeObject(procedureRelationID)},
		{typeRelationID, `SELECT t.oid, '' FROM pg_type t WHERE t.typowner = ? AND t.typtype <> 'm'
			AND NOT (t.typcategory = 'A' AND t.typelem <> 0 AND EXISTS (SELECT 1 FROM pg_type e WHERE e.oid = t.typelem AND e.typarray = t.oid))
			AND NOT (t.typrelid <> 0 AND EXISTS (SELECT 1 FROM pg_class c WHERE c.oid = t.typrelid AND c.relkind <> 'c'))`, describeObject(typeRelationID)},
		{tablespaceRelationID, `SELECT oid, spcname FROM pg_tablespace WHERE spcowner = ?`, named("tablespace")},
		{databaseRelationID, `SELECT oid, datname FROM pg_database WHERE datdba = ?`, named("database")},
	} {
		if err := owned(q.class, q.sql, q.desc); err != nil {
			return err
		}
	}
	if len(deps) == 0 {
		return nil
	}
	// The list is by OID, then by class (shared_dependency_comparator, pg_shdepend.c:611), and the client gets the first
	// maxReportedDeps of it.
	slices.SortFunc(deps, func(a, b roleDependency) int {
		if a.oid != b.oid {
			return int(int64(a.oid) - int64(b.oid))
		}
		return int(int64(a.class) - int64(b.class))
	})
	lines := make([]string, 0, min(len(deps), maxReportedDeps))
	for _, d := range deps[:min(len(deps), maxReportedDeps)] {
		lines = append(lines, "owner of "+d.desc)
	}
	detail := strings.Join(lines, "\n")
	if more := len(deps) - maxReportedDeps; more == 1 {
		detail += "\nand 1 other object (see server log for list)"
	} else if more > 1 {
		detail += fmt.Sprintf("\nand %d other objects (see server log for list)", more)
	}
	e := pgerr.New(pgerr.DependentObjectsStillExist, `role "%s" cannot be dropped because some objects depend on it`, r.Name)
	e.Detail = detail
	return e
}

// The options of GRANT role (user.c:75): which were given, and their values.
const (
	grantRoleSpecifiedAdmin = 1 << iota
	grantRoleSpecifiedInherit
	grantRoleSpecifiedSet
)

type grantRoleOptions struct {
	specified           uint
	admin, inherit, set bool
}

// grantRole is GrantRole (user.c:1480).
func grantRole(ctx context.Context, x *Ctx, n *nodes.GrantRoleStmt) error {
	popt := grantRoleOptions{set: true}
	if n.Opt != nil {
		for _, it := range n.Opt.Items {
			opt := it.(*nodes.DefElem)
			val := opt.Arg.(*nodes.Boolean).Boolval
			switch opt.Defname {
			case "admin":
				popt.specified |= grantRoleSpecifiedAdmin
				popt.admin = val
			case "inherit":
				popt.specified |= grantRoleSpecifiedInherit
				popt.inherit = val
			case "set":
				popt.specified |= grantRoleSpecifiedSet
				popt.set = val
			default:
				e := pgerr.New(pgerr.SyntaxError, `unrecognized role option "%s"`, opt.Defname)
				e.Position = x.position(opt.Loc.Start)
				return e
			}
		}
	}
	// GRANTED BY the current user is the bootstrap superuser here, which is how PostgreSQL records a grant of a
	// superuser; another role as grantor needs the grants that it holds to be checked.
	var grantor uint32
	if n.Grantor != nil {
		oid, _, err := roleSpec(ctx, x, n.Grantor)
		if err != nil {
			return err
		}
		if oid != x.Owner {
			return pgerr.Unsupported("GRANTED BY a role other than the current user")
		}
		grantor = oid
	}
	grantees, err := roleRefs(ctx, x, n.GranteeRoles)
	if err != nil {
		return err
	}
	for _, it := range n.GrantedRoles.Items {
		priv := it.(*nodes.AccessPriv)
		if priv.PrivName == "" || (priv.Cols != nil && len(priv.Cols.Items) > 0) {
			return pgerr.New(pgerr.InvalidGrantOperation, "column names cannot be included in GRANT/REVOKE ROLE")
		}
		role, err := roleNamed(ctx, x, priv.PrivName)
		if err != nil {
			return err
		}
		if err := checkRoleMembershipAuthorization(role, n.IsGrant); err != nil {
			return err
		}
		if n.IsGrant {
			err = addRoleMems(ctx, x, role.Name, role.OID, grantees, grantor, popt)
		} else {
			err = delRoleMems(ctx, x, role.Name, role.OID, grantees, grantor, popt, n.Behavior == nodes.DROP_CASCADE)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// checkRoleMembershipAuthorization is check_role_membership_authorization (user.c:2105) for a superuser, who may change the
// members of any role but pg_database_owner, which has one implicit member and no explicit ones.
func checkRoleMembershipAuthorization(role *catalog.Role, isGrant bool) error {
	if isGrant && role.OID == pgoid.ROLE_PG_DATABASE_OWNER {
		return pgerr.New(pgerr.FeatureNotSupported, `role "%s" cannot have explicit members`, role.Name)
	}
	return nil
}

// roleName is GetUserNameFromId (miscinit.c:1033).
func roleName(ctx context.Context, x *Ctx, oid uint32) (string, error) {
	r, err := x.Tx.RoleByOID(ctx, oid)
	if err != nil {
		return "", err
	}
	if r == nil {
		return "", pgerr.New(pgerr.InternalError, "invalid role OID: %d", oid)
	}
	return r.Name, nil
}

// addRoleMems is AddRoleMems (user.c:1675): it makes each of members a member of the role, as grantor, which is
// the bootstrap superuser when 0 (check_role_grantor, user.c:2199, for a superuser). That grantor holds the grants of its
// own, so the check that ADMIN OPTION is not granted back to the grantor, which is for any other, never runs.
func addRoleMems(ctx context.Context, x *Ctx, rolename string, roleid uint32, members []roleRef, grantor uint32, popt grantRoleOptions) error {
	if grantor == 0 {
		grantor = pgoid.BOOTSTRAP_SUPERUSERID
	}
	for _, m := range members {
		if m.oid == pgoid.ROLE_PG_DATABASE_OWNER {
			return pgerr.New(pgerr.FeatureNotSupported, `role "%s" cannot be a member of any role`, m.name)
		}
		// A role that is a member of the new member, or the same role, would make a loop.
		loop, err := x.Tx.IsMemberOf(ctx, roleid, m.oid)
		if err != nil {
			return err
		}
		if loop {
			return pgerr.New(pgerr.InvalidGrantOperation, `role "%s" is a member of role "%s"`, rolename, m.name)
		}
	}
	for _, m := range members {
		list, err := x.Tx.AuthMembers(ctx, roleid)
		if err != nil {
			return err
		}
		i := slices.IndexFunc(list, func(a *catalog.AuthMember) bool { return a.Member == m.oid && a.Grantor == grantor })
		if i >= 0 {
			row := *list[i]
			changed := false
			if popt.specified&grantRoleSpecifiedAdmin != 0 && row.Admin != popt.admin {
				row.Admin, changed = popt.admin, true
			}
			if popt.specified&grantRoleSpecifiedInherit != 0 && row.Inherit != popt.inherit {
				row.Inherit, changed = popt.inherit, true
			}
			if popt.specified&grantRoleSpecifiedSet != 0 && row.SetOption != popt.set {
				row.SetOption, changed = popt.set, true
			}
			if !changed {
				gname, err := roleName(ctx, x, grantor)
				if err != nil {
					return err
				}
				x.notice(pgerr.SuccessfulCompletion, `role "%s" has already been granted membership in role "%s" by role "%s"`, m.name, rolename, gname)
				continue
			}
			if err := x.Tx.UpdateAuthMember(ctx, &row); err != nil {
				return err
			}
			continue
		}
		row := &catalog.AuthMember{RoleID: roleid, Member: m.oid, Grantor: grantor, Admin: popt.admin, SetOption: popt.set, Inherit: popt.inherit}
		// The INHERIT option that the statement does not give is the INHERIT attribute of the member.
		if popt.specified&grantRoleSpecifiedInherit == 0 {
			mr, err := x.Tx.RoleByOID(ctx, m.oid)
			if err != nil {
				return err
			}
			if mr == nil {
				return pgerr.New(pgerr.InternalError, "cache lookup failed for role %d", m.oid)
			}
			row.Inherit = mr.Inherit
		}
		if row.OID, err = x.Tx.NewOID(ctx); err != nil {
			return err
		}
		if err := x.Tx.InsertAuthMember(ctx, row); err != nil {
			return err
		}
	}
	return nil
}

// revokeAction is RevokeRoleGrantAction (user.c:60).
type revokeAction int

const (
	revokeNoop revokeAction = iota
	revokeAdminOption
	revokeInheritOption
	revokeSetOption
	revokeDeleteGrant
)

// delRoleMems is DelRoleMems (user.c:1973): it takes each of members out of the role, or one option of the grant if popt
// names one. A grant that others rest on (as grantor, with the ADMIN OPTION that this one gave) is an error, 2BP01, unless
// cascade says to revoke those too.
func delRoleMems(ctx context.Context, x *Ctx, rolename string, roleid uint32, members []roleRef, grantor uint32, popt grantRoleOptions, cascade bool) error {
	if grantor == 0 {
		grantor = pgoid.BOOTSTRAP_SUPERUSERID
	}
	memlist, err := x.Tx.AuthMembers(ctx, roleid)
	if err != nil {
		return err
	}
	actions := make([]revokeAction, len(memlist))
	for _, m := range members {
		found, err := planSingleRevoke(memlist, actions, m.oid, grantor, popt, cascade)
		if err != nil {
			return err
		}
		if !found {
			gname, err := roleName(ctx, x, grantor)
			if err != nil {
				return err
			}
			x.warning(pgerr.Warning, "", `role "%s" has not been granted membership in role "%s" by role "%s"`, m.name, rolename, gname)
		}
	}
	for i, a := range actions {
		row := *memlist[i]
		switch a {
		case revokeNoop:
			continue
		case revokeDeleteGrant:
			err = x.Tx.DeleteAuthMember(ctx, row.OID)
		default:
			switch a {
			case revokeAdminOption:
				row.Admin = false
			case revokeInheritOption:
				row.Inherit = false
			case revokeSetOption:
				row.SetOption = false
			}
			err = x.Tx.UpdateAuthMember(ctx, &row)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// planSingleRevoke is plan_single_revoke (user.c:2315): it plans the revoke of the grant of member by grantor, or of one
// of its options. It reports whether the grant is there.
func planSingleRevoke(memlist []*catalog.AuthMember, actions []revokeAction, member, grantor uint32, popt grantRoleOptions, cascade bool) (bool, error) {
	for i, m := range memlist {
		if m.Member != member || m.Grantor != grantor {
			continue
		}
		switch {
		case popt.specified&grantRoleSpecifiedInherit != 0:
			actions[i] = revokeInheritOption
		case popt.specified&grantRoleSpecifiedSet != 0:
			actions[i] = revokeSetOption
		default:
			// Revoking the grant, or its ADMIN OPTION, may leave grants that rest on it.
			if err := planRecursiveRevoke(memlist, actions, i, popt.specified&grantRoleSpecifiedAdmin != 0, cascade); err != nil {
				return true, err
			}
		}
		return true, nil
	}
	return false, nil
}

// planRecursiveRevoke is plan_recursive_revoke (user.c:2409).
func planRecursiveRevoke(memlist []*catalog.AuthMember, actions []revokeAction, index int, adminOnly, cascade bool) error {
	if actions[index] == revokeDeleteGrant || (actions[index] == revokeAdminOption && adminOnly) {
		return nil
	}
	m := memlist[index]
	if !adminOnly {
		actions[index] = revokeDeleteGrant
		if !m.Admin {
			return nil
		}
	} else {
		if !m.Admin {
			return nil
		}
		actions[index] = revokeAdminOption
	}
	// A member that would still have ADMIN OPTION, from another grant, leaves the grants that it made alone.
	for i, o := range memlist {
		if o.Member == m.Member && o.Admin && actions[i] == revokeNoop {
			return nil
		}
	}
	for i, o := range memlist {
		if o.Grantor == m.Member && actions[i] != revokeDeleteGrant {
			if !cascade {
				e := pgerr.New(pgerr.DependentObjectsStillExist, "dependent privileges exist")
				e.Hint = "Use CASCADE to revoke them too."
				return e
			}
			if err := planRecursiveRevoke(memlist, actions, i, false, cascade); err != nil {
				return err
			}
		}
	}
	return nil
}
