package session

import (
	"strings"
	"testing"
)

func TestSimpleTags(t *testing.T) {
	s := open(t, nil)
	for sql, tag := range map[string]string{
		"SET statement_timeout = 1": "SET", "SET LOCAL statement_timeout = 2": "SET", "RESET statement_timeout": "RESET",
		"RESET ALL": "RESET", "SET TIME ZONE 'UTC'": "SET", "SET NAMES 'utf8'": "SET", "SET SCHEMA 'x'": "SET",
	} {
		c := mustRun(t, s, sql)
		if len(c.tags) != 1 || c.tags[0] != tag || len(c.sets) != 0 {
			t.Errorf("%s: tags %v, sets %v; want just %s", sql, c.tags, c.sets, tag)
		}
	}
	c := mustRun(t, s, "SHOW statement_timeout")
	if len(c.tags) != 1 || c.tags[0] != "SHOW" {
		t.Errorf("SHOW tag = %v", c.tags)
	}
}

func TestSimpleShowColumn(t *testing.T) {
	s := open(t, nil)
	c := mustRun(t, s, "SHOW timezone")
	if len(c.sets) != 1 || len(c.sets[0].cols) != 1 || c.sets[0].cols[0] != "TimeZone" {
		t.Errorf("SHOW timezone columns = %v, want [TimeZone]", c.sets)
	}
	c = mustRun(t, s, "SHOW TIME ZONE")
	if c.sets[0].cols[0] != "TimeZone" {
		t.Errorf("SHOW TIME ZONE column = %v", c.sets[0].cols)
	}
	c = mustRun(t, s, "SHOW ALL")
	if got := strings.Join(c.sets[0].cols, ","); got != "name,setting,description" {
		t.Errorf("SHOW ALL columns = %s", got)
	}
}

func TestSimpleSeveralStatements(t *testing.T) {
	s := open(t, nil)
	c := mustRun(t, s, "SET application_name = 'x'; SHOW application_name; SHOW extra_float_digits;")
	if len(c.sets) != 2 || c.sets[0].rows[0][0] != "x" || c.sets[1].rows[0][0] != "1" {
		t.Errorf("sets = %v", c.sets)
	}
	if strings.Join(c.tags, ",") != "SET,SHOW,SHOW" {
		t.Errorf("tags = %v", c.tags)
	}
}

func TestSimpleEmptyQuery(t *testing.T) {
	s := open(t, nil)
	for _, sql := range []string{"", "   ", ";", " ; ;", "-- nothing", "/* nothing */"} {
		c := mustRun(t, s, sql)
		if c.empties != 1 || len(c.tags) != 0 || len(c.sets) != 0 {
			t.Errorf("%q: empties %d, tags %v", sql, c.empties, c.tags)
		}
	}
}

func TestSimpleSyntaxErrorRunsNothing(t *testing.T) {
	s := open(t, nil)
	_, err := run(s, "SET application_name = 'x'; SET = ;")
	pe := errOf(t, err)
	if pe.Code != "42601" || pe.Position == 0 {
		t.Errorf("error %s %q at %d, want a 42601 syntax error with a position", pe.Code, pe.Message, pe.Position)
	}
	if got := show(t, s, "application_name"); got != "" {
		t.Errorf("application_name = %q: a statement ran before the syntax error", got)
	}
}

func TestSimpleUnsupported(t *testing.T) {
	s := open(t, nil)
	for sql, want := range map[string]string{
		"ALTER COLLATION t RENAME TO u": "ALTER COLLATION ... RENAME is not supported in pqlite yet",
		"SET TRANSACTION SNAPSHOT 'x'":  "this form of SET is not supported in pqlite yet",
	} {
		_, err := run(s, sql)
		wantErr(t, err, "0A000", want)
	}
}

func TestSimpleLaterStatementUnsupported(t *testing.T) {
	s := open(t, nil)
	_, err := run(s, "SET application_name = 'x'; ALTER COLLATION t RENAME TO u")
	wantErr(t, err, "0A000", "ALTER COLLATION ... RENAME is not supported in pqlite yet")
	if got := show(t, s, "application_name"); got != "" {
		t.Errorf("application_name = %q: the failed query string must roll back", got)
	}
}

func TestSimpleErrorPositionOfParser(t *testing.T) {
	s := open(t, nil)
	_, err := run(s, "SHOW")
	if pe := errOf(t, err); pe.Code != "42601" {
		t.Errorf("SHOW: %s %q", pe.Code, pe.Message)
	}
}

func TestSetFlattensArguments(t *testing.T) {
	s := open(t, nil)
	for _, tc := range []struct{ sql, name, want string }{
		{"SET search_path = a, b", "search_path", "a, b"},
		{`SET search_path = "A", 'b c', "select", public`, "search_path", `"A", "b c", "select", public`},
		{"SET search_path = 42", "search_path", "42"},
		{"SET search_path = 1.50, on", "search_path", `1.50, "on"`},
		{"SET DateStyle = ISO, DMY", "DateStyle", "ISO, DMY"},
		{"SET application_name = 42", "application_name", "42"},
		{"SET application_name = 1.50", "application_name", "1.50"},
		{"SET application_name = on", "application_name", "on"},
		{"SET application_name = true", "application_name", "true"},
		{"SET application_name = -3", "application_name", "-3"},
		{"SET application_name TO DEFAULT", "application_name", ""},
		{"SET SCHEMA 'sc'", "search_path", "sc"},
		{"SET search_path TO DEFAULT", "search_path", `"$user", public`},
		{"SET statement_timeout = '1 s'", "statement_timeout", "1s"},
		{"SET SESSION application_name = 'session'", "application_name", "session"},
	} {
		if _, err := run(s, tc.sql); err != nil {
			t.Errorf("%s: %v", tc.sql, err)
			continue
		}
		if got := show(t, s, tc.name); got != tc.want {
			t.Errorf("%s: SHOW %s = %q, want %q", tc.sql, tc.name, got, tc.want)
		}
	}
}

func TestApplicationName(t *testing.T) {
	s := open(t, nil)
	long := strings.Repeat("a", 70)
	for in, want := range map[string]string{
		long:        strings.Repeat("a", 63),
		"café":      `caf\xc3\xa9`,
		"tab\there": `tab\x09here`,
		"x\x7fy":    `x\x7fy`,
		"ok name":   "ok name",
		// the cut comes first, then the escapes: 63 bytes become 69 characters
		"é" + long: `\xc3\xa9` + strings.Repeat("a", 61),
	} {
		mustRun(t, s, "SET application_name = '"+in+"'")
		if got := show(t, s, "application_name"); got != want {
			t.Errorf("SET application_name = %q: shows %q, want %q", in, got, want)
		}
	}
	// 62 ASCII bytes and a 2-byte character: the character does not fit and is cut whole.
	mustRun(t, s, "SET application_name = '"+strings.Repeat("a", 62)+"é'")
	if got := show(t, s, "application_name"); got != strings.Repeat("a", 62) {
		t.Errorf("cut inside a character: %q", got)
	}
}

func TestEnumAliases(t *testing.T) {
	s := open(t, nil)
	for in, want := range map[string]string{
		"on": "on", "OFF": "off", "true": "on", "False": "off", "yes": "on", "no": "off", "1": "on", "0": "off",
		"LOCAL": "local", "Remote_Write": "remote_write",
	} {
		mustRun(t, s, "SET synchronous_commit = '"+in+"'")
		if got := show(t, s, "synchronous_commit"); got != want {
			t.Errorf("SET synchronous_commit = %q: %q, want %q", in, got, want)
		}
	}
	_, err := run(s, "SET synchronous_commit = 'tru'")
	wantErr(t, err, "22023", `invalid value for parameter "synchronous_commit": "tru"`)
}

func TestClientEncoding(t *testing.T) {
	s := open(t, nil)
	for in, want := range map[string]string{
		"utf8": "UTF8", "UTF-8": "UTF8", "Unicode": "UTF8", "UNICODE": "UNICODE", "utf_8": "UTF8", "SQL_ASCII": "SQL_ASCII", "sqlascii": "SQL_ASCII",
	} {
		mustRun(t, s, "SET client_encoding = '"+in+"'")
		if got := show(t, s, "client_encoding"); got != want {
			t.Errorf("SET client_encoding = %q: %q, want %q", in, got, want)
		}
	}
	for _, in := range []string{"LATIN1", "bogus", ""} {
		_, err := run(s, "SET client_encoding = '"+in+"'")
		wantErr(t, err, "22023", `invalid value for parameter "client_encoding": "`+in+`"`)
	}
}

func TestTimeZone(t *testing.T) {
	s := open(t, nil)
	for in, want := range map[string]string{
		"UTC": "UTC", "utc": "UTC", "Europe/Berlin": "Europe/Berlin", "europe/berlin": "Europe/Berlin",
		"America/New_York": "America/New_York", "Etc/UTC": "Etc/UTC", "GMT": "GMT",
		"-8": "<-08>+08", "5.5": "<+05:30>-05:30", "0": "<+00>-00", "+3": "<+03>-03", "-0.25": "<-00:15>+00:15", " 5": "<+05>-05", "1e1": "<+10>-10", "167": "<+167>-167",
		"america/port-au-prince": "America/Port-au-Prince", "america/los_angeles": "America/Los_Angeles",
		"ETC/GMT+5": "Etc/GMT+5", "us/pacific": "US/Pacific", "est": "EST", "gmt": "GMT",
		"UTC+3": "UTC+3", "utc-3": "UTC-3", "PST8": "PST8", "abc5": "ABC5", "utc+3:30": "UTC+3:30", "Etc/utc": "Etc/UTC",
		// POSIX forms recorded on PostgreSQL 18.7
		"<+03>-03": "<+03>-03", "-08:00": "-08:00", "AB5": "AB5", "est5": "EST5", "abc5:00:60": "ABC5:00:60", "<+0330>-03:30": "<+0330>-03:30",
		"xxx3yyy,m3.2.0,m11.1.0": "XXX3YYY,M3.2.0,M11.1.0", "<+0330>-3:30<+0430>,J79/24,J263/24": "<+0330>-3:30<+0430>,J79/24,J263/24",
		":america/new_york": "America/New_York", "posixrules": "posixrules", ":posixrules": "posixrules",
		"posix/europe/berlin": "posix/Europe/Berlin", ":POSIX/UTC": "posix/UTC", "<é>5": "<é>5", "ſ5": "ſ5", "é5ü,m3.2.0,m11.1.0": "é5ü,M3.2.0,M11.1.0",
	} {
		mustRun(t, s, "SET timezone = '"+in+"'")
		if got := show(t, s, "TimeZone"); got != want {
			t.Errorf("SET timezone = %q: %q, want %q", in, got, want)
		}
	}
	for _, in := range []string{"Nowhere/Land", "", "A/B/C", "foo", "Local", "../x", "1000", "168", "ABC5:60", "Z"} {
		_, err := run(s, "SET timezone = '"+in+"'")
		if in == "1000" || in == "168" {
			wantErr(t, err, "22023", `invalid value for parameter "TimeZone": "`+in+`"`)
			if pe := errOf(t, err); pe.Detail != "UTC timezone offset is out of range." {
				t.Errorf("detail %q", pe.Detail)
			}
			continue
		}
		wantErr(t, err, "22023", `invalid value for parameter "TimeZone": "`+in+`"`)
	}
	// check_timezone refuses a zone that is not at a whole minute in 2000 (pg_tz_acceptable), recorded on 18.7
	_, err := run(s, "SET timezone = 'XXX-1:30:15'")
	if pe := wantErr(t, err, "22023", `time zone "XXX-1:30:15" appears to use leap seconds`); pe.Detail != "PostgreSQL does not support leap seconds." {
		t.Errorf("detail %q", pe.Detail)
	}
	for _, in := range []string{"XXX3YYY,M3.2.0,M14.1.0", "XXX3YYY,M3.2.0", ":xxx3yyy"} {
		_, err := run(s, "SET timezone = '"+in+"'")
		wantErr(t, err, "22023", `invalid value for parameter "TimeZone": "`+in+`"`)
	}
}

func TestLocaleAndAbbreviations(t *testing.T) {
	s := open(t, nil)
	for _, in := range []string{"C", "POSIX", "en_US.UTF-8", ""} {
		mustRun(t, s, "SET lc_numeric = '"+in+"'")
		if got := show(t, s, "lc_numeric"); got != in {
			t.Errorf("lc_numeric = %q, want %q", got, in)
		}
	}
	for _, in := range []string{"Default", "Australia", "India"} {
		mustRun(t, s, "SET timezone_abbreviations = '"+in+"'")
	}
	// Recorded on PostgreSQL 18.7: the regional files are not sets, and the name is case-sensitive.
	for _, in := range []string{"Africa", "Africa.txt", "default"} {
		_, err := run(s, "SET timezone_abbreviations = '"+in+"'")
		wantErr(t, err, "22023", `invalid value for parameter "timezone_abbreviations": "`+in+`"`)
	}
	_, err := run(s, "SET lc_time = 'xx'")
	wantErr(t, err, "22023", `invalid value for parameter "lc_time": "xx"`)
}

func TestSessionAuthorization(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "SET SESSION AUTHORIZATION postgres")
	mustRun(t, s, "SET SESSION AUTHORIZATION DEFAULT")
	mustRun(t, s, "SET session_authorization = 'postgres'")
	_, err := run(s, "SET SESSION AUTHORIZATION nobody")
	wantErr(t, err, "22023", `role "nobody" does not exist`)
	// A role that exists is not the session user: pqlite cannot become it.
	mustRun(t, s, "CREATE ROLE other_role")
	_, err = run(s, "SET SESSION AUTHORIZATION other_role")
	wantErr(t, err, "0A000", "SET SESSION AUTHORIZATION to a role other than the session user is not supported in pqlite yet")
	_, err = run(s, "SET session_authorization = 'other_role'")
	wantErr(t, err, "0A000", "SET SESSION AUTHORIZATION to a role other than the session user is not supported in pqlite yet")
	_, err = run(s, "SELECT set_config('session_authorization', 'other_role', false)")
	wantErr(t, err, "0A000", "SET SESSION AUTHORIZATION to a role other than the session user is not supported in pqlite yet")
	// A role that the transaction made itself, and a transaction that has a snapshot.
	mustRun(t, s, "BEGIN")
	mustRun(t, s, "CREATE ROLE tx_role")
	_, err = run(s, "SET SESSION AUTHORIZATION tx_role")
	wantErr(t, err, "0A000", "SET SESSION AUTHORIZATION to a role other than the session user is not supported in pqlite yet")
	mustRun(t, s, "ROLLBACK")
	mustRun(t, s, "BEGIN ISOLATION LEVEL REPEATABLE READ")
	_, err = run(s, "SET SESSION AUTHORIZATION other_role")
	wantErr(t, err, "0A000", "SET SESSION AUTHORIZATION to a role other than the session user is not supported in pqlite yet")
	mustRun(t, s, "ROLLBACK")
	mustRun(t, s, "RESET ALL")
	if got := show(t, s, "SESSION AUTHORIZATION"); got != "postgres" {
		t.Errorf("session_authorization = %q", got)
	}
}

func TestShowAllHidesNoShowAllSettings(t *testing.T) {
	s := open(t, nil)
	c := mustRun(t, s, "SHOW ALL")
	var names []string
	for _, r := range c.sets[0].rows {
		names = append(names, r[0])
		if r[0] == "is_superuser" || r[0] == "session_authorization" {
			t.Errorf("SHOW ALL lists %s", r[0])
		}
	}
	for i := 1; i < len(names); i++ {
		if lower(names[i-1]) >= lower(names[i]) {
			t.Errorf("SHOW ALL: %s before %s", names[i-1], names[i])
		}
	}
	if len(names) != len(builtins)-4 {
		t.Errorf("SHOW ALL lists %d settings, want %d", len(names), len(builtins)-4)
	}
	// Units: SHOW ALL prints the value as SHOW does.
	for _, r := range c.sets[0].rows {
		if r[0] == "work_mem" && r[1] != "4MB" {
			t.Errorf("work_mem = %q", r[1])
		}
		if r[2] == "" {
			t.Errorf("%s has no description", r[0])
		}
	}
}

func TestPlaceholders(t *testing.T) {
	s := open(t, nil)
	_, err := run(s, "SET pqlite.nope = 1")
	pe := wantErr(t, err, "42602", `invalid configuration parameter name "pqlite.nope"`)
	if pe.Detail != `"pqlite" is a reserved prefix.` {
		t.Errorf("detail = %q", pe.Detail)
	}
	_, err = run(s, "RESET pqlite.nope")
	wantErr(t, err, "42602", `invalid configuration parameter name "pqlite.nope"`)
	// The prefix is compared as written, as PostgreSQL does.
	mustRun(t, s, `SET "PQLITE.mine" = 1`)
	if got := show(t, s, "pqlite.mine"); got != "1" {
		t.Errorf("PQLITE.mine = %q", got)
	}
	_, err = run(s, "SHOW pqlite.nope")
	wantErr(t, err, "42704", `unrecognized configuration parameter "pqlite.nope"`)
	// RESET creates a placeholder too.
	mustRun(t, s, "RESET foo.created")
	if got := show(t, s, "foo.created"); got != "" {
		t.Errorf("foo.created = %q", got)
	}
	// A quoted name keeps its spelling; later lookups ignore case.
	mustRun(t, s, `SET "My.Name" = 'v'`)
	c := mustRun(t, s, "SHOW my.name")
	if c.sets[0].cols[0] != "My.Name" || c.sets[0].rows[0][0] != "v" {
		t.Errorf("SHOW my.name = %v", c.sets)
	}
}

func TestSetFromCurrentOfUnknownName(t *testing.T) {
	s := open(t, nil)
	_, err := run(s, "SET foo.nothing FROM CURRENT")
	wantErr(t, err, "42704", `unrecognized configuration parameter "foo.nothing"`)
}

func TestClientMinMessages(t *testing.T) {
	s := open(t, nil)
	if got := show(t, s, "client_min_messages"); got != "notice" {
		t.Errorf("default = %q, want notice", got)
	}
	for in, want := range map[string]string{
		"debug5": "debug5", "DEBUG1": "debug1", "log": "log", "Warning": "warning", "error": "error", "info": "info",
	} {
		mustRun(t, s, "SET client_min_messages = '"+in+"'")
		if got := show(t, s, "client_min_messages"); got != want {
			t.Errorf("SET client_min_messages = %q: %q, want %q", in, got, want)
		}
	}
	_, err := run(s, "SET client_min_messages = 'fatal'")
	pe := wantErr(t, err, "22023", `invalid value for parameter "client_min_messages": "fatal"`)
	if pe.Hint != "Available values: debug5, debug4, debug3, debug2, debug1, log, notice, warning, error." {
		t.Errorf("hint = %q", pe.Hint)
	}
}

func TestDateStyleDefaultAndQuotes(t *testing.T) {
	s := open(t, map[string]string{"DateStyle": "Postgres, MDY"})
	for _, c := range []struct{ in, want string }{
		{"ISO, DEFAULT", "ISO, MDY"},
		{"DMY, DEFAULT", "Postgres, DMY"},
		{"German, DEFAULT", "German, MDY"}, // DEFAULT fills the order German implied
		{"DEFAULT", "Postgres, MDY"},
		{`"ISO", "DMY"`, "ISO, DMY"},
		{`"Postgres", YMD`, "Postgres, YMD"},
	} {
		mustRun(t, s, "SET DateStyle = '"+c.in+"'")
		if got := show(t, s, "DateStyle"); got != c.want {
			t.Errorf("SET DateStyle = %q: %q, want %q", c.in, got, c.want)
		}
	}
	// DEFAULT fills only what was not given, and not from the current value.
	mustRun(t, s, "SET DateStyle = 'SQL, YMD'")
	mustRun(t, s, "SET DateStyle = 'ISO, DEFAULT'")
	if got := show(t, s, "DateStyle"); got != "ISO, MDY" {
		t.Errorf("after ISO, DEFAULT from SQL, YMD: %q, want ISO, MDY", got)
	}
}
