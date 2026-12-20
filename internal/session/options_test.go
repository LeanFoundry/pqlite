package session

import (
	"context"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/wire"
)

func openErr(t *testing.T, params map[string]string) error {
	t.Helper()
	h, err := NewHandler(Config{})
	if err != nil {
		t.Fatal(err)
	}
	_, err = h.Open(context.Background(), wire.Startup{User: "postgres", Params: params})
	return err
}

// Startup parameters set the session's value, and RESET goes back to it.
func TestStartupParameters(t *testing.T) {
	s := open(t, map[string]string{"TimeZone": "Asia/Tokyo", "application_name": "psql", "work_mem": "1MB", "my.setting": "hello"})
	for name, want := range map[string]string{"TimeZone": "Asia/Tokyo", "application_name": "psql", "work_mem": "1MB", "my.setting": "hello"} {
		if got := show(t, s, name); got != want {
			t.Errorf("SHOW %s = %q, want %q", name, got, want)
		}
	}
	if got := paramMap(s.Params())["TimeZone"]; got != "Asia/Tokyo" {
		t.Errorf("Params() TimeZone = %q", got)
	}
	mustRun(t, s, "SET work_mem = '2MB'")
	mustRun(t, s, "RESET work_mem")
	if got := show(t, s, "work_mem"); got != "1MB" {
		t.Errorf("RESET goes to %q, want the startup value 1MB", got)
	}
	// RESET ALL keeps the startup values too.
	mustRun(t, s, "SET application_name = 'x'")
	mustRun(t, s, "RESET ALL")
	if got := show(t, s, "application_name"); got != "psql" {
		t.Errorf("RESET ALL goes to %q, want psql", got)
	}
}

// A startup parameter's name is case-insensitive.
func TestStartupParameterNames(t *testing.T) {
	s := open(t, map[string]string{"DATESTYLE": "German", "Application_Name": "n"})
	if got := show(t, s, "DateStyle"); got != "German, DMY" {
		t.Errorf("DateStyle = %q", got)
	}
	if got := show(t, s, "application_name"); got != "n" {
		t.Errorf("application_name = %q", got)
	}
}

// The options parameter is split as postgres's pg_split_opts does, then read as
// the command line: -c name=value, -cname=value and --name=value, with - in
// the name standing for _.
func TestStartupOptions(t *testing.T) {
	for _, c := range []struct{ options, name, want string }{
		{"-c work_mem=64MB", "work_mem", "64MB"},
		{"-cwork_mem=64MB", "work_mem", "64MB"},
		{"--work-mem=1MB", "work_mem", "1MB"},
		{"--work_mem=1MB", "work_mem", "1MB"},
		{"  -c   work_mem=1MB  ", "work_mem", "1MB"},
		{"-c\twork_mem=1MB", "work_mem", "1MB"},
		{`-c application_name=my\ app`, "application_name", "my app"},
		{`-c application_name=a\\b`, "application_name", `a\b`},
		{`-c application_name=end\`, "application_name", "end"},
		{"-c datestyle=german", "DateStyle", "German, DMY"},
		{"-c statement_timeout=5s -c statement_timeout=7s", "statement_timeout", "7s"},
		{"-c pqlite.statement_mem=1MB", "pqlite.statement_mem", "1MB"},
		{"-c my.setting=a=b", "my.setting", "a=b"},
		{"-c timezone=UTC", "TimeZone", "UTC"},
	} {
		s := open(t, map[string]string{"options": c.options})
		if got := show(t, s, c.name); got != c.want {
			t.Errorf("options %q: SHOW %s = %q, want %q", c.options, c.name, got, c.want)
		}
	}
}

// Options are applied before the other startup parameters, which win.
func TestStartupOptionsComeFirst(t *testing.T) {
	s := open(t, map[string]string{"options": "-c work_mem=1MB -c application_name=o", "work_mem": "2MB"})
	if got := show(t, s, "work_mem"); got != "2MB" {
		t.Errorf("work_mem = %q, want the parameter's 2MB", got)
	}
	if got := show(t, s, "application_name"); got != "o" {
		t.Errorf("application_name = %q, want the option's o", got)
	}
}

// A bad startup value refuses the connection with PostgreSQL's FATAL text.
func TestStartupErrors(t *testing.T) {
	hint := `Try "postgres --help" for more information.`
	for _, c := range []struct {
		params            map[string]string
		code, msg, detail string
		hint              string
	}{
		{map[string]string{"nosuch": "1"}, "42704", `unrecognized configuration parameter "nosuch"`, "", ""},
		{map[string]string{"work_mem": "abc"}, "22023", `invalid value for parameter "work_mem": "abc"`, "", ""},
		{map[string]string{"DateStyle": "foo"}, "22023", `invalid value for parameter "DateStyle": "foo"`, `Unrecognized key word: "foo".`, ""},
		{map[string]string{"max_connections": "5"}, "55P02", `parameter "max_connections" cannot be changed without restarting the server`, "", ""},
		{map[string]string{"authentication_timeout": "5"}, "55P02", `parameter "authentication_timeout" cannot be changed now`, "", ""},
		{map[string]string{"server_version": "1"}, "55P02", `parameter "server_version" cannot be changed`, "", ""},
		{map[string]string{"is_superuser": "off"}, "55P02", `parameter "is_superuser" cannot be changed`, "", ""},
		{map[string]string{"session_authorization": "foo"}, "22023", `role "foo" does not exist`, "", ""},
		{map[string]string{"lc_messages": "xx"}, "22023", `invalid value for parameter "lc_messages": "xx"`, "", ""},
		{map[string]string{"1a.b": "1"}, "42602", `invalid configuration parameter name "1a.b"`, "Custom parameter names must be two or more simple identifiers separated by dots.", ""},
		{map[string]string{"pqlite.x": "1"}, "42602", `invalid configuration parameter name "pqlite.x"`, `"pqlite" is a reserved prefix.`, ""},
		{map[string]string{"options": "-c nosuch=1"}, "42704", `unrecognized configuration parameter "nosuch"`, "", ""},
		{map[string]string{"options": "-c work_mem=abc"}, "22023", `invalid value for parameter "work_mem": "abc"`, "", ""},
		{map[string]string{"options": "-c max_connections=5"}, "55P02", `parameter "max_connections" cannot be changed without restarting the server`, "", ""},
		{map[string]string{"options": "-c work_mem"}, "42601", `-c work_mem requires a value`, "", ""},
		{map[string]string{"options": "--work-mem"}, "42601", `--work-mem requires a value`, "", ""},
		{map[string]string{"options": "--work-mem=1MB --foo"}, "42601", `--foo requires a value`, "", ""},
		{map[string]string{"options": "-c=work_mem"}, "42704", `unrecognized configuration parameter ""`, "", ""},
		// getopt's complaints name the argument before optind
		{map[string]string{"options": "-x"}, "42601", "invalid command-line argument for server process: -x", "", hint},
		{map[string]string{"options": "-c"}, "42601", "invalid command-line argument for server process: -c", "", hint},
		{map[string]string{"options": "work_mem=1"}, "42601", "invalid command-line argument for server process: work_mem=1", "", hint},
		{map[string]string{"options": "-c work_mem=1MB -x"}, "42601", "invalid command-line argument for server process: -x", "", hint},
		{map[string]string{"options": "-- -c work_mem=1MB"}, "42601", "invalid command-line argument for server process: -c", "", hint},
		{map[string]string{"options": "-xc work_mem=1"}, "42601", "invalid command-line argument for server process: postgres", "", hint},
	} {
		pe := wantErr(t, openErr(t, c.params), c.code, c.msg)
		if pe.Detail != c.detail || pe.Hint != c.hint {
			t.Errorf("%v: detail %q hint %q, want detail %q hint %q", c.params, pe.Detail, pe.Hint, c.detail, c.hint)
		}
	}
}

func TestHandlerInt(t *testing.T) {
	h, err := NewHandler(Config{Settings: map[string]string{"pqlite.memory_limit": "64MB", "pqlite.recv_timeout": "2s"}})
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]int64{
		"pqlite.memory_limit":     64 << 10, // kB
		"pqlite.recv_timeout":     2000,     // ms
		"pqlite.send_timeout":     30000,    // default
		"authentication_timeout":  30,       // s
		"max_connections":         128,
		"pqlite.max_message_size": 8 << 10, // kB
	} {
		if got := h.Int(name); got != want {
			t.Errorf("Int(%q) = %d, want %d", name, got, want)
		}
	}
}
