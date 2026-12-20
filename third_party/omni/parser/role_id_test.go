package parser

import (
	"errors"
	"strings"
	"testing"
)

// TestRoleIdReserved: a name that RoleId or RoleSpec reads as public, none, CURRENT_USER, CURRENT_ROLE or
// SESSION_USER is the parser's error, 42939 at the name, as gram.y gives it.
func TestRoleIdReserved(t *testing.T) {
	for _, c := range []struct{ sql, name, msg string }{
		{`CREATE ROLE public`, "public", `role name "public" is reserved`},
		{`CREATE USER none`, "none", `role name "none" is reserved`},
		{`CREATE GROUP "public"`, `"public"`, `role name "public" is reserved`},
		{`CREATE ROLE current_user`, "current_user", `CURRENT_USER cannot be used as a role name here`},
		{`CREATE ROLE CURRENT_ROLE`, "CURRENT_ROLE", `CURRENT_ROLE cannot be used as a role name here`},
		{`CREATE USER session_user WITH LOGIN`, "session_user", `SESSION_USER cannot be used as a role name here`},
		{`ALTER ROLE x RENAME TO public`, "public", `role name "public" is reserved`},
		{`ALTER USER x RENAME TO none`, "none", `role name "none" is reserved`},
		{`ALTER GROUP x RENAME TO current_user`, "current_user", `CURRENT_USER cannot be used as a role name here`},
		{`ALTER ROLE current_user RENAME TO x`, "current_user", `CURRENT_USER cannot be used as a role name here`},
		{`ALTER ROLE public RENAME TO x`, "public", `role name "public" is reserved`},
		{`GRANT x TO none`, "none", `role name "none" is reserved`},
		{`REVOKE x FROM none`, "none", `role name "none" is reserved`},
		{`ALTER TABLE t OWNER TO none`, "none", `role name "none" is reserved`},
	} {
		_, err := Parse(c.sql)
		var pe *ParseError
		pos := strings.LastIndex(c.sql, c.name)
		if c.sql == `ALTER ROLE current_user RENAME TO x` || c.sql == `ALTER ROLE public RENAME TO x` {
			pos = strings.Index(c.sql, c.name)
		}
		if !errors.As(err, &pe) || pe.Code != "42939" || pe.Message != c.msg || pe.Position != pos {
			t.Errorf("Parse(%q) = %v, want 42939 %q at %d", c.sql, err, c.msg, pos)
		}
	}
	for _, sql := range []string{
		`CREATE ROLE nonexistent`, `CREATE ROLE "None"`, `ALTER ROLE x RENAME TO y`, `GRANT x TO public`,
		`ALTER ROLE current_user WITH LOGIN`, `SET ROLE none`,
	} {
		if _, err := Parse(sql); err != nil {
			t.Errorf("Parse(%q): %v", sql, err)
		}
	}
}

// TestConnectionLimitIconst: CONNECTION LIMIT takes a SignedIconst, and the scanner reads a number that does not fit
// an int32 as FCONST, so the number is a syntax error at it, with or without a sign (-2147483648 too: its number is 2147483648).
func TestConnectionLimitIconst(t *testing.T) {
	for _, c := range []struct{ sql, num string }{
		{`CREATE ROLE r CONNECTION LIMIT 2147483648`, "2147483648"},
		{`CREATE ROLE r CONNECTION LIMIT 4294967296`, "4294967296"},
		{`ALTER ROLE r CONNECTION LIMIT -2147483649`, "2147483649"},
		{`ALTER ROLE r CONNECTION LIMIT +2147483648`, "2147483648"},
		{`CREATE ROLE r CONNECTION LIMIT -2147483648`, "2147483648"},
		{`CREATE ROLE r CONNECTION LIMIT 1.5`, "1.5"},
	} {
		_, err := Parse(c.sql)
		var pe *ParseError
		if !errors.As(err, &pe) || pe.Message != `syntax error at or near "`+c.num+`"` || pe.Position != strings.LastIndex(c.sql, c.num) {
			t.Errorf("Parse(%q) = %v, want a syntax error at %q, position %d", c.sql, err, c.num, strings.LastIndex(c.sql, c.num))
		}
	}
	for _, sql := range []string{`CREATE ROLE r CONNECTION LIMIT 2147483647`, `CREATE ROLE r CONNECTION LIMIT -2147483647`, `ALTER ROLE r CONNECTION LIMIT -1`} {
		if _, err := Parse(sql); err != nil {
			t.Errorf("Parse(%q): %v", sql, err)
		}
	}
}
