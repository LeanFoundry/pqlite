package wire

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/LeanFoundry/pqlite/tests/harness"
)

// The calls with default_query_exec_mode=simple_protocol run against
// wiretestd, whose fake handler has no extended protocol; the calls without it
// use pgx's default mode, which is the extended protocol, against pqlite.
func pgxConnect(dsn string) (*pgx.Conn, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	return pgx.Connect(ctx, dsn)
}

func selectOne(t *testing.T, dsn string) {
	t.Helper()
	conn, err := pgxConnect(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	rows, err := conn.Query(ctx, "SELECT 1")
	if err != nil {
		t.Fatal(err)
	}
	var n int32
	if !rows.Next() {
		t.Fatalf("no row: %v", rows.Err())
	}
	if err := rows.Scan(&n); err != nil || n != 1 {
		t.Fatalf("scan = %d, %v", n, err)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
}

func TestPgxTrust(t *testing.T) {
	s := startServer(t)
	selectOne(t, fmt.Sprintf("postgres://postgres@%s/postgres?sslmode=prefer&default_query_exec_mode=simple_protocol", s.tcp))
	selectOne(t, fmt.Sprintf("host=%s port=%s user=postgres database=postgres default_query_exec_mode=simple_protocol", s.unix[:strings.LastIndexByte(s.unix, '/')], s.port))

	selectOne(t, harness.Start(t).DSN())
}

// TestPgxServerVersion: pgx reads the major version from the digits that start server_version (derived_types.go
// serverVersion), which the pqlite suffix leaves as they were.
func TestPgxServerVersion(t *testing.T) {
	conn, err := pgxConnect(harness.Start(t).DSN())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	got := conn.PgConn().ParameterStatus("server_version")
	if !regexp.MustCompile(`^18\.7 \(pqlite \S+\)$`).MatchString(got) {
		t.Errorf("server_version = %q, want 18.7 (pqlite <version>)", got)
	}
	if m := regexp.MustCompile(`^[0-9]+`).FindString(got); m != "18" {
		t.Errorf("pgx reads major version %q from %q, want 18", m, got)
	}
}

func TestPgxSCRAM(t *testing.T) {
	s := startServer(t, "-auth", "scram-sha-256")
	selectOne(t, fmt.Sprintf("postgres://postgres:secret@%s/postgres?sslmode=disable&default_query_exec_mode=simple_protocol", s.tcp))
	selectOne(t, harness.StartWith(t, harness.Options{Auth: "scram-sha-256", Password: "secret"}).DSN())

	_, err := pgxConnect(fmt.Sprintf("postgres://postgres:wrong@%s/postgres?sslmode=disable&default_query_exec_mode=simple_protocol", s.tcp))
	if err == nil || !strings.Contains(err.Error(), "28P01") {
		t.Fatalf("wrong password: %v, want SQLSTATE 28P01", err)
	}
	_, err = pgxConnect(fmt.Sprintf("postgres://nobody:secret@%s/postgres?sslmode=disable&default_query_exec_mode=simple_protocol", s.tcp))
	if err == nil || !strings.Contains(err.Error(), "28P01") {
		t.Fatalf("wrong user: %v, want SQLSTATE 28P01", err)
	}

	// The user name is printed raw between double quotes, as PostgreSQL does.
	cfg, err := pgx.ParseConfig(fmt.Sprintf("postgres://postgres:secret@%s/postgres?sslmode=disable&default_query_exec_mode=simple_protocol", s.tcp))
	if err != nil {
		t.Fatal(err)
	}
	cfg.User = `a"b\c`
	_, err = pgx.ConnectConfig(context.Background(), cfg)
	if err == nil || !strings.Contains(err.Error(), `password authentication failed for user "a"b\c" (SQLSTATE 28P01)`) {
		t.Fatalf("odd user name: %v", err)
	}
}

// TestPsql runs psql 18 (tests/bin/psql, a container unless psql 18 is on
// PATH) against both authentication methods. It skips without docker or the
// reference image.
func TestPsql(t *testing.T) {
	if _, err := exec.LookPath("psql"); err != nil {
		if _, err := exec.LookPath("docker"); err != nil {
			t.Skip("neither psql nor docker is available")
		}
		if err := exec.Command("docker", "image", "inspect", "postgres:18-bookworm").Run(); err != nil {
			t.Skip("image postgres:18-bookworm is not present")
		}
	}
	for _, auth := range []string{"trust", "scram-sha-256"} {
		t.Run(auth, func(t *testing.T) {
			s := startServer(t, "-auth", auth)
			host, port := "127.0.0.1", s.port
			cmd := exec.Command("../bin/psql", "-X", "-At", "-h", host, "-p", port, "-U", "postgres", "-d", "postgres", "-c", "SELECT 1")
			cmd.Env = append(os.Environ(), "PGPASSWORD=secret", "PGCONNECT_TIMEOUT=20")
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("psql: %v\n%s", err, out)
			}
			if strings.TrimSpace(string(out)) != "1" {
				t.Fatalf("psql printed %q, want 1", out)
			}
		})
	}
}
