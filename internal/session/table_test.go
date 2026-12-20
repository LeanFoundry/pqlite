package session

import (
	"slices"
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/wire"
)

// The table is searched by binary search, so it must stay in the order of the
// settings' names with case ignored, which is also the order of SHOW ALL.
func TestTableIsSorted(t *testing.T) {
	for i := 1; i < len(builtins); i++ {
		if lower(builtins[i-1].name) >= lower(builtins[i].name) {
			t.Errorf("%s is listed before %s", builtins[i-1].name, builtins[i].name)
		}
	}
	for i, d := range builtins {
		if got := index(lower(d.name)); got != i {
			t.Errorf("index(%q) = %d, want %d", d.name, got, i)
		}
	}
	if index("nosuch") != -1 || index("") != -1 {
		t.Error("index finds a setting that does not exist")
	}
}

func TestTableIsConsistent(t *testing.T) {
	seen := map[string]bool{}
	for _, d := range builtins {
		key := lower(d.name)
		if seen[key] {
			t.Errorf("%s is listed twice", d.name)
		}
		seen[key] = true
		if d.desc == "" {
			t.Errorf("%s has no description", d.name)
		}
		if d.kind == kEnum && len(d.enum) == 0 {
			t.Errorf("%s is an enum without values", d.name)
		}
		if d.kind == kEnum && !slices.Contains(d.enum, d.boot) {
			t.Errorf("%s: default %q is not one of %v", d.name, d.boot, d.enum)
		}
		for _, a := range d.alias {
			if !slices.Contains(d.enum, a[1]) && a[0] != a[1] {
				t.Errorf("%s: alias %q maps to unknown %q", d.name, a[0], a[1])
			}
		}
		if d.kind == kInt && d.min > d.max {
			t.Errorf("%s: min %v > max %v", d.name, d.min, d.max)
		}
		if d.kind == kString && d.fl&fIsName != 0 && d.check == nil && d.name != "server_encoding" {
			t.Errorf("%s: a name setting needs its check", d.name)
		}
	}
}

// Every default must be a valid value: NewHandler parses them all.
func TestDefaultsAreValid(t *testing.T) {
	s := open(t, nil)
	for i, d := range builtins {
		v := &s.vars[i]
		if d.name == "session_authorization" {
			continue
		}
		got, err := parseValue(v, d.boot)
		if err != nil {
			t.Errorf("%s: default %q: %v", d.name, d.boot, err)
			continue
		}
		if v.reset != got {
			t.Errorf("%s: reset value %q, want %q", d.name, v.reset, got)
		}
	}
}

// The settings sent in ParameterStatus are those of wire.DefaultParams, in
// its order and with its values.
func TestParamsMatchWireDefaults(t *testing.T) {
	s := open(t, nil)
	got := s.Params()
	want := wire.DefaultParams("postgres")
	if names(got) != names(want) {
		t.Fatalf("Params() names:\n%s\nwant:\n%s", names(got), names(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("Params()[%d] = %v, want %v", i, got[i], want[i])
		}
	}
	reported := 0
	for _, d := range builtins {
		if d.fl&fReport != 0 {
			reported++
		}
	}
	if reported != len(want) {
		t.Errorf("%d settings carry the REPORT flag, wire.DefaultParams has %d", reported, len(want))
	}
}

func TestParamsUseSessionUser(t *testing.T) {
	h, err := NewHandler(Config{})
	if err != nil {
		t.Fatal(err)
	}
	sess, err := h.Open(t.Context(), wire.Startup{User: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	if got := paramMap(sess.Params())["session_authorization"]; got != "alice" {
		t.Errorf("session_authorization = %q, want alice", got)
	}
}

// Plan section 5 lists the limits and their defaults.
func TestSection5Defaults(t *testing.T) {
	s := open(t, nil)
	for name, want := range map[string]string{
		"max_connections":                     "128",
		"authentication_timeout":              "30s",
		"lock_timeout":                        "30s",
		"statement_timeout":                   "0",
		"idle_in_transaction_session_timeout": "1min",
		"transaction_timeout":                 "0",
		"idle_session_timeout":                "0",
		"pqlite.send_timeout":                 "30s",
		"pqlite.recv_timeout":                 "30s",
		"pqlite.pool_size":                    "4",
		"pqlite.memory_limit":                 "128MB",
		"pqlite.statement_mem":                "8MB",
		"pqlite.max_message_size":             "8MB",
		"pqlite.max_prepared_statements":      "256",
		"synchronous_commit":                  "on",
		"work_mem":                            "4MB",
	} {
		if got := show(t, s, name); got != want {
			t.Errorf("SHOW %s = %q, want %q", name, got, want)
		}
	}
}

// Section 5 marks the settings a session may change with S.
func TestSection5Contexts(t *testing.T) {
	s := open(t, nil)
	for _, name := range []string{
		"lock_timeout", "statement_timeout", "idle_in_transaction_session_timeout",
		"transaction_timeout", "idle_session_timeout", "pqlite.statement_mem", "synchronous_commit",
	} {
		if _, err := run(s, "SET "+name+" = DEFAULT"); err != nil {
			t.Errorf("SET %s: %v", name, err)
		}
	}
	for _, name := range []string{
		"max_connections", "pqlite.send_timeout", "pqlite.recv_timeout", "pqlite.pool_size",
		"pqlite.memory_limit", "pqlite.max_message_size", "pqlite.max_prepared_statements",
	} {
		_, err := run(s, "SET "+name+" = DEFAULT")
		wantErr(t, err, "55P02", `parameter "`+name+`" cannot be changed without restarting the server`)
	}
	_, err := run(s, "SET authentication_timeout = 5")
	wantErr(t, err, "55P02", `parameter "authentication_timeout" cannot be changed now`)
}

// TestServerVersionNamesPqlite: Config.Version puts the pqlite build behind the PostgreSQL version, as a distribution
// does ("18.7 (Debian 18.7-1.pgdg12+5)"); the number stays 180007, and a setting of the configuration wins.
func TestServerVersionNamesPqlite(t *testing.T) {
	s := openWith(t, Config{Version: "1.2.3"}, nil)
	const want = "18.7 (pqlite 1.2.3)"
	if got := paramMap(s.Params())["server_version"]; got != want {
		t.Errorf("ParameterStatus server_version = %q, want %q", got, want)
	}
	if got := show(t, s, "server_version"); got != want {
		t.Errorf("SHOW server_version = %q, want %q", got, want)
	}
	if got := show(t, s, "server_version_num"); got != "180007" {
		t.Errorf("SHOW server_version_num = %q, want 180007", got)
	}
	c := mustRun(t, s, "SELECT version()")
	if got := c.sets[0].rows[0][0]; !strings.HasPrefix(got, "PostgreSQL 18.7 (pqlite 1.2.3) on ") {
		t.Errorf("version() = %q, want it to start with PostgreSQL 18.7 (pqlite 1.2.3) on ", got)
	}
	s = openWith(t, Config{Version: "1.2.3", Settings: map[string]string{"server_version": "18.7 (x)"}}, nil)
	if got := show(t, s, "server_version"); got != "18.7 (x)" {
		t.Errorf("with a setting, SHOW server_version = %q, want 18.7 (x)", got)
	}
	s = openWith(t, Config{}, nil)
	if got := show(t, s, "server_version"); got != "18.7" {
		t.Errorf("without a version, SHOW server_version = %q, want 18.7", got)
	}
}

func TestSettingsOfConfig(t *testing.T) {
	s := openWith(t, Config{Settings: map[string]string{
		"pqlite.pool_size": "2", "Pqlite.Memory_Limit": "64MB", "statement_timeout": "5s", "server_version": "18.7 (x)",
	}}, nil)
	for name, want := range map[string]string{
		"pqlite.pool_size": "2", "pqlite.memory_limit": "64MB", "statement_timeout": "5s", "server_version": "18.7 (x)",
	} {
		if got := show(t, s, name); got != want {
			t.Errorf("SHOW %s = %q, want %q", name, got, want)
		}
	}
	// A server-wide value is the reset value of every session.
	mustRun(t, s, "SET statement_timeout = 1")
	mustRun(t, s, "RESET ALL")
	if got := show(t, s, "statement_timeout"); got != "5s" {
		t.Errorf("after RESET ALL statement_timeout = %q, want 5s", got)
	}
	for _, bad := range []struct{ name, value, msg string }{
		{"nonexistent", "1", `unrecognized configuration parameter "nonexistent"`},
		{"pqlite.pool_size", "0", `0 is outside the valid range for parameter "pqlite.pool_size" (1 .. 1024)`},
		{"pqlite.recv_timeout", "soon", `invalid value for parameter "pqlite.recv_timeout": "soon"`},
	} {
		_, err := NewHandler(Config{Settings: map[string]string{bad.name: bad.value}})
		if err == nil || !strings.Contains(err.Error(), bad.msg) {
			t.Errorf("NewHandler(%s=%s) error %v, want %q", bad.name, bad.value, err, bad.msg)
		}
	}
}
