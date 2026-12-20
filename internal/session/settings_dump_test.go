package session

import "testing"

// The settings that the preamble of a pg_dump script sets, and SET ROLE, which a dump of a database with owners uses.
func TestDumpPreambleSettings(t *testing.T) {
	s := open(t, nil)
	for _, c := range []struct{ set, show, want string }{
		{"SET row_security = off", "row_security", "off"},
		{"SET xmloption = content", "xmloption", "content"},
		{"SET xmloption = document", "xmloption", "document"},
		{"SET default_tablespace = ''", "default_tablespace", ""},
		{"SET default_tablespace = pg_default", "default_tablespace", "pg_default"},
		{"SET default_with_oids = off", "default_with_oids", "off"},
		{"SET ROLE postgres", "role", "postgres"},
		{"SET ROLE NONE", "role", "none"},
		{"RESET ROLE", "role", "none"},
	} {
		mustRun(t, s, c.set)
		if got := show(t, s, c.show); got != c.want {
			t.Errorf("after %s: %s is %q, want %q", c.set, c.show, got, c.want)
		}
	}
	for _, c := range []struct{ sql, code, msg string }{
		{"SET xmloption = bogus", "22023", `invalid value for parameter "xmloption": "bogus"`},
		{"SET row_security = bogus", "22023", `parameter "row_security" requires a Boolean value`},
		{"SET default_tablespace = nosuch", "22023", `invalid value for parameter "default_tablespace": "nosuch"`},
		{"SET default_with_oids = on", "0A000", "tables declared WITH OIDS are not supported"},
		{"SET ROLE nosuchrole", "0A000", "SET ROLE to a role other than the session user is not supported in pqlite yet"},
	} {
		_, err := run(s, c.sql)
		wantErr(t, err, c.code, c.msg)
	}
}
