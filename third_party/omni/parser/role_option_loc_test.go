package parser

import (
	"strings"
	"testing"

	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// TestRoleOptionLocations: the DefElem of a role option, of an option of GRANT role and of REVOKE option FOR starts at
// the option, as gram.y gives it, so that the server can point to it in an error.
func TestRoleOptionLocations(t *testing.T) {
	for _, c := range []struct {
		sql  string
		list func(nodes.Node) *nodes.List
		at   []string
	}{
		{`CREATE ROLE r LOGIN CONNECTION LIMIT 3 IN ROLE a ADMIN b`, func(n nodes.Node) *nodes.List { return n.(*nodes.CreateRoleStmt).Options }, []string{"LOGIN", "CONNECTION", "IN ROLE", "ADMIN"}},
		{`CREATE USER r SYSID 5 PASSWORD 'x' ENCRYPTED PASSWORD 'y' NOSUPERUSER`, func(n nodes.Node) *nodes.List { return n.(*nodes.CreateRoleStmt).Options }, []string{"SYSID", "PASSWORD", "ENCRYPTED", "NOSUPERUSER"}},
		{`ALTER ROLE r WITH PASSWORD NULL VALID UNTIL 'y' INHERIT`, func(n nodes.Node) *nodes.List { return n.(*nodes.AlterRoleStmt).Options }, []string{"PASSWORD", "VALID", "INHERIT"}},
		{`GRANT a TO b WITH inherit true, set false`, func(n nodes.Node) *nodes.List { return n.(*nodes.GrantRoleStmt).Opt }, []string{"inherit", "set"}},
		{`REVOKE admin OPTION FOR a FROM b`, func(n nodes.Node) *nodes.List { return n.(*nodes.GrantRoleStmt).Opt }, []string{"admin"}},
	} {
		list, err := Parse(c.sql)
		if err != nil {
			t.Fatalf("Parse(%q): %v", c.sql, err)
		}
		opts := c.list(list.Items[0].(*nodes.RawStmt).Stmt)
		if opts == nil || len(opts.Items) != len(c.at) {
			t.Fatalf("Parse(%q): %v options, want %d", c.sql, opts, len(c.at))
		}
		for i, it := range opts.Items {
			if got, want := it.(*nodes.DefElem).Loc.Start, strings.Index(c.sql, c.at[i]); got != want {
				t.Errorf("Parse(%q): option %d starts at %d, want %d", c.sql, i, got, want)
			}
		}
	}
}
