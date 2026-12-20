package session

import (
	"fmt"
	"strings"
	"testing"
)

func str(s string) *string { return &s }

func TestCurrentSetting(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "SET foo.bar = 'x'")
	for _, c := range []struct {
		name, want string
	}{
		{"work_mem", "4MB"},
		{"WORK_MEM", "4MB"},
		{"statement_timeout", "0"},
		{"lock_timeout", "30s"},
		{"idle_in_transaction_session_timeout", "1min"},
		{"DateStyle", "ISO, MDY"},
		{"datestyle", "ISO, MDY"},
		{"standard_conforming_strings", "on"},
		{"foo.bar", "x"},
		{"FOO.BAR", "x"},
	} {
		got, found, err := s.CurrentSetting(c.name, false)
		if err != nil || !found || got != c.want {
			t.Errorf("current_setting(%q) = %q, %v, %v; want %q", c.name, got, found, err, c.want)
		}
	}
	for _, name := range []string{"nosuch", "foo.missing", "pqlite.nope"} {
		_, _, err := s.CurrentSetting(name, false)
		wantErr(t, err, "42704", `unrecognized configuration parameter "`+name+`"`)
		if _, found, err := s.CurrentSetting(name, true); err != nil || found {
			t.Errorf("current_setting(%q, true) = found %v, err %v; want NULL", name, found, err)
		}
	}
	// Reading never creates a placeholder.
	if _, found, _ := s.CurrentSetting("foo.missing", true); found {
		t.Error("current_setting created foo.missing")
	}
	// RESET creates one with an empty value.
	mustRun(t, s, "RESET foo.reset")
	if got, found, err := s.CurrentSetting("foo.reset", false); err != nil || !found || got != "" {
		t.Errorf("current_setting(foo.reset) = %q, %v, %v; want empty", got, found, err)
	}
}

func TestSetConfig(t *testing.T) {
	s := open(t, nil)
	for _, c := range []struct{ name, value, want string }{
		{"work_mem", "2048kB", "2MB"},
		{"work_mem", "1GB", "1GB"},
		{"statement_timeout", "90s", "90s"},
		{"statement_timeout", "120000", "2min"},
		{"datestyle", "german", "German, DMY"},
		{"standard_conforming_strings", "off", "off"},
		{"foo.bar", "v", "v"},
		{"foo.bar", "", ""},
	} {
		got, err := s.SetConfig(c.name, str(c.value), false)
		if err != nil || got != c.want {
			t.Errorf("set_config(%q, %q) = %q, %v; want %q", c.name, c.value, got, err, c.want)
		}
		if shown := show(t, s, c.name); shown != c.want {
			t.Errorf("after set_config(%q, %q) SHOW = %q, want %q", c.name, c.value, shown, c.want)
		}
	}
	// A NULL value is RESET and returns the reset value.
	if got, err := s.SetConfig("work_mem", nil, false); err != nil || got != "4MB" {
		t.Errorf("set_config(work_mem, NULL) = %q, %v; want 4MB", got, err)
	}
	if got, err := s.SetConfig("foo.bar", nil, false); err != nil || got != "" {
		t.Errorf("set_config(foo.bar, NULL) = %q, %v; want empty", got, err)
	}
	_, err := s.SetConfig("nosuch", str("1"), false)
	wantErr(t, err, "42704", `unrecognized configuration parameter "nosuch"`)
	_, err = s.SetConfig("work_mem", str("abc"), false)
	wantErr(t, err, "22023", `invalid value for parameter "work_mem": "abc"`)
	_, err = s.SetConfig("max_connections", str("5"), false)
	wantErr(t, err, "55P02", `parameter "max_connections" cannot be changed without restarting the server`)
	_, err = s.SetConfig("pqlite.nope", str("1"), false)
	wantErr(t, err, "42602", `invalid configuration parameter name "pqlite.nope"`)
	// The reserved prefix is compared as written.
	if got, err := s.SetConfig("PQLITE.x", str("1"), false); err != nil || got != "1" {
		t.Errorf("set_config(PQLITE.x) = %q, %v; want a placeholder", got, err)
	}
	_, err = s.SetConfig("transaction_read_only", nil, false)
	wantErr(t, err, "0A000", `parameter "transaction_read_only" cannot be reset`)
}

// set_config's third argument is SET LOCAL; the functions follow the
// transaction like the statements do.
func TestSetConfigLocalAndRollback(t *testing.T) {
	s := open(t, nil)
	s.BeginTx()
	if _, err := s.SetConfig("work_mem", str("1MB"), true); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := s.CurrentSetting("work_mem", false); got != "1MB" {
		t.Errorf("inside: %q, want 1MB", got)
	}
	s.commitTx()
	if got, _, _ := s.CurrentSetting("work_mem", false); got != "4MB" {
		t.Errorf("after COMMIT of a local setting: %q, want 4MB", got)
	}
	s.BeginTx()
	s.SetConfig("work_mem", str("2MB"), false)
	s.SetConfig("foo.bar", str("v"), false)
	s.AbortTx()
	if got, _, _ := s.CurrentSetting("work_mem", false); got != "4MB" {
		t.Errorf("after ROLLBACK: %q, want 4MB", got)
	}
	// A placeholder survives the rollback that undoes its value.
	if got, found, err := s.CurrentSetting("foo.bar", false); err != nil || !found || got != "" {
		t.Errorf("foo.bar after ROLLBACK = %q, %v, %v; want an empty placeholder", got, found, err)
	}
}

// pg_input_is_valid: a data exception of the input or typmod function is false; the other errors, the
// ones of the type name included, are raised. The golden file analyze/input_valid has the rest.
func TestPgInputIsValid(t *testing.T) {
	s := open(t, nil)
	for _, c := range []struct{ val, typ, want string }{
		{"1", "int4", "t"},
		{"x", "int4", "f"},
		{"{1,40000}", "int2[]", "f"},
		{"{a,\"b c\"}", "text[]", "t"},
		{"{{1,2},{3}}", "int4[]", "f"},
		{"[1:2]={1,2}", "int4[]", "t"},
		{"[2147483647:2147483648]={1,2}", "int4[]", "f"}, // program_limit_exceeded: array_in's ereturn
		{"abc", "pg_catalog.\"varchar\"(5)", "t"},
		{"pg_class", "regclass", "t"},
		{"pg_catalog.pg_class", "regclass", "t"},
		{"nosuch", "regclass", "f"},
		{"nosuch.pg_class", "regclass", "f"},
		{"a..b", "regclass", "f"},
		{"", "regclass", "f"},
		{"int4[]", "regtype", "t"},
		{"nosuchtype", "regtype", "f"},
		{"now", "regproc", "t"},
		{"x", "regproc", "f"},
		{"", "regtype", "f"},
		{"nosuchschema.foo", "regtype", "f"}, // a missing schema is soft too (LookupTypeName, missing_ok)
		{"pg_temp.foo", "regtype", "f"},
		{"nosuch.foo[]", "regtype", "f"},
		{"{1}", "jsonb[]", "t"},
		{"{\"{}\"}", "jsonb[]", "t"},
		{"{foo}", "jsonb[]", "f"},
		{"$.a ? (@ > 1)", "jsonpath", "t"},
		{"$.a.", "jsonpath", "f"},                     // a syntax error (42601) that jsonpath_in reports softly
		{"@", "jsonpath", "f"},                        // so does "@ is not allowed in root expressions"
		{"", "jsonpath", "f"},                         // and the empty path
		{"$ ? (@ like_regex \"(\")", "jsonpath", "f"}, // and an invalid regular expression (2201B)
		{"\"\\u0000\"", "jsonpath", "f"},
	} {
		rs := mustRun(t, s, "SELECT pg_input_is_valid('"+c.val+"', '"+c.typ+"')").sets[0]
		if rs.rows[0][0] != c.want {
			t.Errorf("pg_input_is_valid(%q, %q) = %s, want %s", c.val, c.typ, rs.rows[0][0], c.want)
		}
	}
	for _, c := range []struct{ sql, code, msg string }{
		{"SELECT pg_input_is_valid('1', 'setof int4')", "42601", `invalid type name "setof int4"`},
		{"SELECT pg_input_is_valid('1', 'nosuchschema.int4')", "3F000", `schema "nosuchschema" does not exist`},
		{"SELECT pg_input_is_valid('1', ' ')", "42601", `invalid type name " "`},
		{"SELECT pg_input_is_valid('1', 'varchar(0)')", "22023", "length for type varchar must be at least 1"},
		{"SELECT pg_input_is_valid('1', '\"int4')", "42601", `unterminated quoted identifier at or near ""int4"`},
		// the errors of numeric_in and pg_strtoint32 inside jsonpath_in have no error context: they are raised
		{"SELECT pg_input_is_valid('$ ? (@ > 1e1000000)', 'jsonpath')", "22003", "value overflows numeric format"},
		{"SELECT pg_input_is_valid('$.**{2147483648}', 'jsonpath')", "22003", `value "2147483648" is out of range for type integer`},
	} {
		_, err := run(s, c.sql)
		wantErr(t, err, c.code, c.msg)
	}
	_, err := run(s, "SELECT pg_input_is_valid('1', 'int4(')")
	if pe := errOf(t, err); pe.Position != 6 || pe.Where != `invalid type name "int4("` {
		t.Errorf("syntax error in the type name: position %d, context %q; want 6 and the type name", pe.Position, pe.Where)
	}
}

// The names of pg_input_is_valid are looked up on the search_path that the statement has set by now, as
// format_type reads it.
func TestPgInputIsValidSearchPath(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE SCHEMA s1")
	mustRun(t, s, "CREATE TABLE s1.t1 (a int)")
	rs := mustRun(t, s, "SELECT pg_input_is_valid('t1', 'regclass'), pg_input_is_valid('t1', 'regtype')").sets[0]
	if got := rs.rows[0][0] + rs.rows[0][1]; got != "ff" {
		t.Errorf("t1 before search_path: %s, want ff", got)
	}
	rs = mustRun(t, s, "SELECT set_config('search_path', 's1', true), pg_input_is_valid('t1', 'regclass'), pg_input_is_valid('t1', 'regtype')").sets[0]
	if got := rs.rows[0][0] + "|" + rs.rows[0][1] + "|" + rs.rows[0][2]; got != "s1|t|t" {
		t.Errorf("t1 after set_config: %s, want s1|t|t", got)
	}
}

// A chain of 1500 terms of AND, OR, ANY over a list and an IN list with columns is no deeper for SQLite than its
// limit of 1000 levels of an expression tree (PostgreSQL has none).
func TestLongBooleanChains(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE lb_t (n int)")
	mustRun(t, s, "INSERT INTO lb_t VALUES (0), (5), (1000), (1499), (3000)")
	chain := func(f string, op string) string {
		var xs []string
		for i := 0; i < 1500; i++ {
			xs = append(xs, fmt.Sprintf(f, i))
		}
		return strings.Join(xs, op)
	}
	list := func(f string) string { return chain(f, ", ") }
	for _, c := range [][2]string{
		{"SELECT count(*) FROM lb_t WHERE " + chain("n = %d", " OR "), "4"},
		{"SELECT count(*) FROM lb_t WHERE " + chain("n <> %d", " AND "), "1"},
		{"SELECT count(*) FROM lb_t WHERE (n, n) IN (" + list("(%[1]d, %[1]d)") + ")", "4"},
		{"SELECT count(*) FROM lb_t WHERE n > ANY(ARRAY[" + list("%d") + "])", "4"},
		{"SELECT count(*) FROM lb_t WHERE n <> ALL(ARRAY[" + list("%d") + "])", "1"},
		{"SELECT count(*) FROM lb_t WHERE n IN (" + list("n + %d") + ")", "5"},
	} {
		if got := strings.Join(rowsOf(t, s, c[0]), ","); got != c[1] {
			t.Errorf("%.60s...: %q, want %q", c[0], got, c[1])
		}
	}
}
