package stream

import (
	"context"
	"net"
	"os"
	"os/exec"
	"testing"

	"github.com/jackc/pgx/v5"
)

func freePort(t *testing.T) string {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().String()
}

// inPQLiteChild runs the calling test again in a process of its own and returns
// true in the parent, so that the test returns; in the child it returns false.
// pqlite turns SQLite's memory count on, which only the first SQLite open of a
// process may do.
func inPQLiteChild(t *testing.T) bool {
	t.Helper()
	if os.Getenv("SQLRAFT_TEST_PQLITE_CHILD") != "" {
		return false
	}
	cmd := exec.Command(os.Args[0], "-test.run=^"+t.Name()+"$", "-test.count=1")
	cmd.Env = append(os.Environ(), "SQLRAFT_TEST_PQLITE_CHILD=1")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	return true
}

func pgExec(t *testing.T, c *pgx.Conn, stmts ...string) {
	t.Helper()
	for _, q := range stmts {
		if _, err := c.Exec(context.Background(), q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
}
