package catalog

import (
	"context"
	"database/sql/driver"
	"fmt"
	"io"
	"strconv"
)

// text returns the first value of col in the rows of table that match on, in the order of the table, and whether
// there is one. The rows are read each time: nothing that calls it is hot.
func (s *Snapshot) text(ctx context.Context, table, col, on string, args ...driver.Value) (string, bool, error) {
	var val string
	found := false
	_, err := s.load(ctx, table, "p."+col, on, " ORDER BY p.rowid", args, func(row []driver.Value) error {
		if !found {
			val, found = fmt.Sprint(row[0]), true
		}
		return nil
	})
	return val, found, err
}

// Description is the text of the pg_description row of object objoid of the catalog classoid, for the column
// subid of a relation or 0, as the SQL bodies of obj_description and col_description read it
// (system_functions.sql:291, :322). A classoid of 0 is any catalog, as obj_description(oid) has it.
func (s *Snapshot) Description(ctx context.Context, objoid, classoid uint32, subid int32) (string, bool, error) {
	on, args := "p.objoid = ? AND p.objsubid = ?", []driver.Value{int64(objoid), int64(subid)}
	if classoid != 0 {
		on, args = on+" AND p.classoid = ?", append(args, int64(classoid))
	}
	return s.text(ctx, "pg_description", "description", on, args...)
}

// SharedDescription is Description for pg_shdescription, which has no sub-object (shobj_description,
// system_functions.sql:303).
func (s *Snapshot) SharedDescription(ctx context.Context, objoid, classoid uint32) (string, bool, error) {
	return s.text(ctx, "pg_shdescription", "description", "p.objoid = ? AND p.classoid = ?", int64(objoid), int64(classoid))
}

// RoleOID is get_role_oid (acl.c:5651) with missing_ok: the OID of the role named name, and whether there is one.
func (s *Snapshot) RoleOID(ctx context.Context, name string) (uint32, bool, error) {
	v, found, err := s.text(ctx, "pg_authid", "oid", "p.rolname = ?", name)
	if err != nil || !found {
		return 0, false, err
	}
	oid, err := strconv.ParseUint(v, 10, 32)
	return uint32(oid), err == nil, err
}

// RoleName is GetUserNameFromId (miscinit.c:1033) with noerr: the name of the role oid, and whether there is one.
func (s *Snapshot) RoleName(ctx context.Context, oid uint32) (string, bool, error) {
	return s.text(ctx, "pg_authid", "rolname", "p.oid = ?", int64(oid))
}

// RoleByName is SearchSysCache1(AUTHNAME): the pg_authid row called name, or nil. The row is read each time, as RoleOID reads it.
func (s *Snapshot) RoleByName(ctx context.Context, name string) (*Role, error) {
	return s.role(ctx, "p.rolname = ?", name)
}

// RoleByOID is SearchSysCache1(AUTHOID): the pg_authid row with the OID, or nil.
func (s *Snapshot) RoleByOID(ctx context.Context, oid uint32) (*Role, error) {
	return s.role(ctx, "p.oid = ?", int64(oid))
}

func (s *Snapshot) role(ctx context.Context, on string, arg driver.Value) (*Role, error) {
	var r *Role
	_, err := s.load(ctx, "pg_authid", roleCols, on, " ORDER BY p.rowid", []driver.Value{arg}, func(row []driver.Value) error {
		if r == nil {
			var err error
			r, err = scanRole(row)
			return err
		}
		return nil
	})
	return r, err
}

// AuthMembers lists the pg_auth_members rows that grant the role roleid, in the order of their OIDs: the CatCList of
// SearchSysCacheList1(AUTHMEMROLEMEM, roleid), which the revoke planning of DelRoleMems (user.c:1996) reads.
func (s *Snapshot) AuthMembers(ctx context.Context, roleid uint32) ([]*AuthMember, error) {
	var out []*AuthMember
	_, err := s.load(ctx, "pg_auth_members", authMemberCols, "p.roleid = ?", " ORDER BY p.oid", []driver.Value{int64(roleid)}, func(row []driver.Value) error {
		m, err := scanAuthMember(row)
		if err == nil {
			out = append(out, m)
		}
		return err
	})
	return out, err
}

// IsMemberOf is is_member_of_role_nosuper (acl.c:5393): whether member is role, or a member of it directly or through
// other roles, whatever the INHERIT option of the grants and whether member is a superuser.
func (s *Snapshot) IsMemberOf(ctx context.Context, member, role uint32) (bool, error) {
	if member == role {
		return true, nil
	}
	r, err := s.conn.Query(ctx, `WITH RECURSIVE r(id) AS (SELECT ? UNION SELECT m.roleid FROM pg_auth_members m JOIN r ON m.member = r.id)
		SELECT 1 FROM r WHERE id = ?`, int64(member), int64(role))
	if err != nil {
		return false, fmt.Errorf("catalog: reading pg_auth_members: %w", err)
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

// ExtensionExists is get_extension_oid (extension.c:190) with missing_ok: whether pg_extension has a row called
// name.
func (s *Snapshot) ExtensionExists(ctx context.Context, name string) (bool, error) {
	_, found, err := s.text(ctx, "pg_extension", "oid", "p.extname = ?", name)
	return found, err
}

// ExtensionName is get_extension_name (extension.c:219): the name of the extension oid, and whether there is one.
func (s *Snapshot) ExtensionName(ctx context.Context, oid uint32) (string, bool, error) {
	return s.text(ctx, "pg_extension", "extname", "p.oid = ?", int64(oid))
}

// LanguageByName is get_language_oid (pg_language.c) with missing_ok: the OID of the language named name,
// and whether there is one.
func (s *Snapshot) LanguageByName(ctx context.Context, name string) (uint32, bool, error) {
	v, found, err := s.text(ctx, "pg_language", "oid", "p.lanname = ?", name)
	if err != nil || !found {
		return 0, false, err
	}
	oid, err := strconv.ParseUint(v, 10, 32)
	return uint32(oid), err == nil, err
}

// ConstraintsByName returns the constraints called name in the schema nsp, of any table, ordered by OID, as
// AfterTriggerSetState scans pg_constraint by ConstraintNameNspIndexId (trigger.c:5859).
func (s *Snapshot) ConstraintsByName(ctx context.Context, name string, nsp uint32) ([]*Constraint, error) {
	var out []*Constraint
	_, err := s.load(ctx, "pg_constraint", constraintCols, "p.conname = ? AND p.connamespace = ?", " ORDER BY p.oid",
		[]driver.Value{name, int64(nsp)}, func(row []driver.Value) error {
			c, err := scanConstraint(row)
			if err == nil {
				out = append(out, c)
			}
			return err
		})
	return out, err
}
