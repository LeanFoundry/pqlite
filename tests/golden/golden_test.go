// Package golden replays the recorded psql sessions of the areas below
// against pqlite and compares psql's output with the .out files byte for byte.
//
// psql comes from tests/bin/psql, which may start a container, so the test
// runs only if PQLITE_GOLDEN_PSQL is set (to any value). The server gets the
// settings and the environment pg_regress gives PostgreSQL, as record.sh does.
package golden

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/LeanFoundry/pqlite/tests/harness"
)

func TestMain(m *testing.M) {
	os.Exit(harness.RunMain(m))
}

// serverSettings are the limits and the version string of the recorded
// PostgreSQL 18.7 server.
var serverSettings = []string{
	"max_connections=100",
	"authentication_timeout=1min",
	"lock_timeout=0",
	"idle_in_transaction_session_timeout=0",
	"server_version=18.7 (Debian 18.7-1.pgdg12+5)",
}

// recordedDatabase is the database that record.sh connects to, which current_database() prints.
const recordedDatabase = "regression"

// regressEnv is pg_regress's environment and the variables it clears.
var regressEnv = []string{
	"PGAPPNAME=pg_regress",
	"PGTZ=America/Los_Angeles",
	"PGDATESTYLE=Postgres, MDY",
	"PGOPTIONS=-c intervalstyle=postgres_verbose",
	"LC_MESSAGES=C",
	"PQLITE_PSQL_MERGE_STDERR=1",
}

var cleared = []string{
	"PGDATABASE", "PGHOSTADDR", "PGSERVICE", "PGSERVICEFILE", "PGPASSFILE", "PGSSLMODE", "PGREQUIRESSL",
	"PGCONNECT_TIMEOUT", "PGCLIENTENCODING", "LC_ALL", "LANGUAGE",
}

func TestGolden(t *testing.T) {
	if os.Getenv("PQLITE_GOLDEN_PSQL") == "" {
		t.Skip("PQLITE_GOLDEN_PSQL is not set: tests/bin/psql may start a container, so the golden replay is opt-in")
	}
	psql, err := filepath.Abs(filepath.Join("..", "bin", "psql"))
	if err != nil {
		t.Fatal(err)
	}
	srv := harness.Start(t, serverSettings...)
	for _, area := range []string{"smoke", "guc", "analyze", "types/bool", "types/int", "types/float", "types/text", "types/bytea", "types/bit", "types/numeric", "types/datetime", "types/array", "types/uuid", "types/json", "types/composite", "types/formatting", "select", "catalog", "ddl", "dml", "extended", "tx", "copy", "temp", "window", "plpgsql", "trigger"} {
		cases, err := filepath.Glob(filepath.Join(area, "*.sql"))
		if err != nil {
			t.Fatal(err)
		}
		for _, sql := range cases {
			name := strings.TrimSuffix(sql, ".sql")
			t.Run(name, func(t *testing.T) {
				if name == filepath.Join("guc", "show_all") {
					t.Skip("pqlite has a subset of PostgreSQL's settings; compared row by row by internal/session TestGoldenShowAll")
				}
				want, err := os.ReadFile(name + ".out")
				if err != nil {
					t.Fatal(err)
				}
				got := runPsql(t, psql, srv, sql)
				if !bytes.Equal(got, want) {
					t.Errorf("psql output differs from %s.out at:\n%s", name, firstDiff(string(got), string(want)))
				}
			})
		}
	}
}

// runPsql runs psql -X -a -q on the file as record.sh does and returns its
// output, with the error messages merged in.
func runPsql(t *testing.T, psql string, srv *harness.Server, sqlFile string) []byte {
	t.Helper()
	in, err := os.Open(sqlFile)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	cmd := exec.Command(psql, "-X", "-a", "-q", "-d", recordedDatabase, "-v", "HIDE_TABLEAM=on", "-v", "HIDE_TOAST_COMPRESSION=on")
	for _, e := range os.Environ() {
		keep := true
		for _, c := range cleared {
			keep = keep && !strings.HasPrefix(e, c+"=")
		}
		if keep {
			cmd.Env = append(cmd.Env, e)
		}
	}
	cmd.Env = append(cmd.Env, regressEnv...)
	// The copy cases read and write server files in this directory: psql passes the name to \getenv.
	cmd.Env = append(cmd.Env, "PG_COPY_DIR="+t.TempDir())
	cmd.Env = append(cmd.Env, "PGHOST="+srv.Host, "PGPORT="+strconv.Itoa(srv.Port), "PGUSER="+harness.User)
	cmd.Stdin = in
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	timer := time.AfterFunc(2*time.Minute, func() { cmd.Process.Kill() })
	defer timer.Stop()
	if err := cmd.Run(); err != nil {
		t.Fatalf("%s: %v\n%s", sqlFile, err, out.String())
	}
	return out.Bytes()
}

// firstDiff shows the first differing line of got and want with its neighbours.
func firstDiff(got, want string) string {
	g, w := strings.Split(got, "\n"), strings.Split(want, "\n")
	for i := 0; i < len(g) || i < len(w); i++ {
		var gl, wl string
		if i < len(g) {
			gl = g[i]
		}
		if i < len(w) {
			wl = w[i]
		}
		if gl != wl {
			lo := max(0, i-3)
			return fmt.Sprintf("context:\n%s\ngot:  %s\nwant: %s", strings.Join(w[lo:i], "\n"), gl, wl)
		}
	}
	return "(equal)"
}
