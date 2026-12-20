package wire

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/LeanFoundry/pqlite/tests/harness"
	"github.com/jackc/pgx/v5/pgproto3"
)

// spoolFiles lists the files in the spool directory of a data directory.
func spoolFiles(t *testing.T, dir string) []string {
	t.Helper()
	es, err := os.ReadDir(filepath.Join(dir, "spool"))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	var names []string
	for _, e := range es {
		names = append(names, e.Name())
	}
	return names
}

// A portal that is suspended with more rows than the memory of its spool holds keeps them in a file, which goes
// when the connection ends (R14).
func TestSpoolRemovedOnDisconnect(t *testing.T) {
	srv := harness.Start(t)
	c := dial(t, "tcp", srv.Addr())
	trustStartup(c)
	c.exchange("CREATE TABLE wire_spool (a integer PRIMARY KEY, b text)")
	var q strings.Builder
	q.WriteString("INSERT INTO wire_spool VALUES ")
	for i := 1; i <= 400; i++ {
		if i > 1 {
			q.WriteString(", ")
		}
		fmt.Fprintf(&q, "(%d, '%s')", i, strings.Repeat("x", 1000))
	}
	if out := c.exchange(q.String()); out[0] != "CommandComplete INSERT 0 400" {
		t.Fatalf("insert: %v", out)
	}
	c.send(&pgproto3.Parse{Name: "s", Query: "SELECT a, b FROM wire_spool ORDER BY a"}, &pgproto3.Bind{DestinationPortal: "p", PreparedStatement: "s"},
		&pgproto3.Execute{Portal: "p", MaxRows: 1}, &pgproto3.Flush{})
	for _, want := range []string{"*pgproto3.ParseComplete", "*pgproto3.BindComplete", "*pgproto3.DataRow", "*pgproto3.PortalSuspended"} {
		if got := fmt.Sprintf("%T", c.recv()); got != want {
			t.Fatalf("got %s, want %s", got, want)
		}
	}
	if n := spoolFiles(t, srv.Dir); len(n) != 1 {
		t.Fatalf("spool files %v while the portal is suspended, want one", n)
	}
	c.conn.Close()
	for deadline := time.Now().Add(5 * time.Second); len(spoolFiles(t, srv.Dir)) != 0; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("spool files %v 5 s after the connection closed", spoolFiles(t, srv.Dir))
		}
	}
}

// A server clears the spool directory at start: a server that stopped suddenly left files there.
func TestStartClearsSpool(t *testing.T) {
	srv := harness.StartWith(t, harness.Options{Prepare: func(dir string) {
		if err := os.MkdirAll(filepath.Join(dir, "spool"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "spool", "s123"), []byte("stale"), 0o600); err != nil {
			t.Fatal(err)
		}
	}})
	if n := spoolFiles(t, srv.Dir); len(n) != 0 {
		t.Errorf("spool files %v after the start", n)
	}
}
