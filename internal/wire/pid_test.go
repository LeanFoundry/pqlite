package wire

import (
	"context"
	"net"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

// pids connects n times to the server at addr and returns the process IDs that BackendKeyData gave.
func pids(t *testing.T, addr string, n int) []uint32 {
	t.Helper()
	var out []uint32
	for range n {
		host, port, _ := net.SplitHostPort(addr)
		c, err := pgconn.Connect(context.Background(), "host="+host+" port="+port+" user=postgres dbname=postgres sslmode=disable")
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, c.PID())
		t.Cleanup(func() { c.Close(context.Background()) })
	}
	return out
}

// A session's process ID is a random positive number, never one in use: a notification carries it between nodes, where a
// counter would give the same number on every node. With a NodeID the high 8 bits of the 31 are the node's, so that
// the nodes of a cluster do not share one.
func TestPIDsAreRandomUniqueAndCarryTheNode(t *testing.T) {
	seen := map[uint32]bool{}
	check := func(id string, got []uint32) {
		t.Helper()
		for _, p := range got {
			if p == 0 || p >= 1<<31 {
				t.Errorf("node %q: PID %d is not positive and below 2^31", id, p)
			}
			if seen[p] {
				t.Errorf("node %q: PID %d is in use by another session", id, p)
			}
			seen[p] = true
			if id != "" && p>>23 != pidPrefix(id) {
				t.Errorf("node %q: PID %#x does not start with the node's prefix %#x", id, p, pidPrefix(id))
			}
		}
	}
	for _, id := range []string{"", "node-a", "node-b"} {
		addr := startServer(t, Config{NodeID: id})
		check(id, pids(t, addr, 20))
	}
	if pidPrefix("node-a") == pidPrefix("node-b") {
		t.Error("two node IDs of the test have the same prefix")
	}
	if got := pids(t, startServer(t, Config{}), 5); got[1] == got[0]+1 && got[2] == got[1]+1 && got[3] == got[2]+1 && got[4] == got[3]+1 {
		t.Errorf("the PIDs %v count up", got)
	}
}
