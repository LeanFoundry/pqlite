package mem

import (
	"context"
	"fmt"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgproto3"

	"github.com/LeanFoundry/pqlite/tests/harness"
)

const mb = 1 << 20

func rss(t *testing.T, srv *harness.Server) int64 {
	t.Helper()
	n, err := srv.RSS()
	if err != nil {
		t.Fatalf("reading RSS of pid %d: %v", srv.PID, err)
	}
	return n
}

func anon(t *testing.T, srv *harness.Server) int64 {
	t.Helper()
	n, err := srv.Anon()
	if err != nil {
		t.Fatalf("reading RssAnon of pid %d: %v", srv.PID, err)
	}
	return n
}

// ping proves the server still answers.
func ping(t *testing.T, srv *harness.Server) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	c, err := srv.Connect(ctx)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer c.Close(context.Background())
	if err := harness.Exec(ctx, c, "SELECT 1"); err != nil {
		t.Fatalf("SELECT 1: %v", err)
	}
}

// parallel runs f once per session at the same time and fails the test on the
// first error.
func parallel(t *testing.T, n int, f func(i int) error) {
	t.Helper()
	start := make(chan struct{})
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			errs[i] = f(i)
		}()
	}
	close(start)
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("session %d: %v", i, err)
		}
	}
}

func TestIdleRSS(t *testing.T) {
	srv := harness.Start(t)
	time.Sleep(10 * time.Second)
	got := rss(t, srv)
	t.Logf("idle RSS after 10 s: %.1f MB", float64(got)/mb)
	if got > 32*mb {
		t.Errorf("idle RSS %d MB, want at most 32 MB", got/mb)
	}
	ping(t, srv)
}

func TestIdleSessionsRSS(t *testing.T) {
	srv := harness.Start(t)
	conns := srv.ConnectN(t, 128)
	parallel(t, len(conns), func(i int) error {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		return harness.Exec(ctx, conns[i], "SELECT 1")
	})
	time.Sleep(60 * time.Second)
	got := rss(t, srv)
	t.Logf("RSS with 128 sessions idle for 60 s: %.1f MB", float64(got)/mb)
	if got > 64*mb {
		t.Errorf("RSS %d MB with 128 idle sessions, want at most 64 MB", got/mb)
	}
}

// TestLoadAndRecovery sends a 1 MB query on each of 128 sessions at once,
// three times, then closes the sessions. The peak stays within 128 MB, and 45 s
// after the load the anonymous memory is within 7 MB of the idle value measured
// before it. The 7 MB is the Go runtime's, not pqlite's: after the heap peaks
// near 78 MB, the live heap is back within 0.3 MB of idle, but the runtime keeps
// its stack cache, GC metadata and span structures (about 3 MB), and a run
// varies by about 2 MB. Idle is measured after one query and a reap, so it includes what
// the first query sets up once (a reader, its schema, SQLite's allocator); the
// anonymous value leaves out the binary's file pages, which the kernel keeps or
// drops on its own (from 6.7 to 9.0 MB between two runs of the same code).
func TestLoadAndRecovery(t *testing.T) {
	srv := harness.Start(t)
	ping(t, srv)
	time.Sleep(35 * time.Second) // reaper: IdleAfter 20 s, one tick every 10 s
	idle, idleAnon := rss(t, srv), anon(t, srv)

	query := "SELECT 1 /*" + strings.Repeat("x", mb-len("SELECT 1 /**/")) + "*/"
	conns := srv.ConnectN(t, 128)
	for range 3 {
		parallel(t, len(conns), func(i int) error {
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()
			return harness.Exec(ctx, conns[i], query)
		})
	}
	hwm, err := srv.HWM()
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("idle RSS %.1f MB, VmHWM after load %.1f MB", float64(idle)/mb, float64(hwm)/mb)
	if hwm > 128*mb {
		t.Errorf("VmHWM %d MB during the load, want at most 128 MB", hwm/mb)
	}

	for _, c := range conns {
		c.Close(context.Background())
	}
	time.Sleep(45 * time.Second)
	after, afterAnon := rss(t, srv), anon(t, srv)
	t.Logf("45 s after the load: RSS %.1f MB (idle %.1f), anonymous %.1f MB (idle %.1f)",
		float64(after)/mb, float64(idle)/mb, float64(afterAnon)/mb, float64(idleAnon)/mb)
	if afterAnon > idleAnon+7*mb {
		t.Errorf("anonymous memory %.1f MB 45 s after the load, want at most idle %.1f MB + 7 MB",
			float64(afterAnon)/mb, float64(idleAnon)/mb)
	}
	ping(t, srv)
}

// TestEightMBStatements sends a statement just under pqlite.max_message_size
// (8 MiB) on each of 128 raw connections at once. The inbound budget admits
// two at a time and queues the rest; none is refused, and the peak stays
// within 128 MB. The client keeps one encoded message and sockets with a 64 KB
// send buffer, so it holds no copy per connection.
func TestEightMBStatements(t *testing.T) {
	const sessions = 128
	srv := harness.Start(t, "pqlite.recv_timeout=120s")
	msg, err := (&pgproto3.Query{String: "SELECT 1 /*" + strings.Repeat("x", 8*mb-1024) + "*/"}).Encode(nil)
	if err != nil {
		t.Fatal(err)
	}

	conns := make([]net.Conn, sessions)
	fes := make([]*pgproto3.Frontend, sessions)
	t.Cleanup(func() {
		for _, c := range conns {
			if c != nil {
				c.Close()
			}
		}
	})
	parallel(t, sessions, func(i int) error {
		c, err := harness.DialTCP(srv.Addr(), 0, 64<<10)
		if err != nil {
			return err
		}
		conns[i] = c
		fes[i] = pgproto3.NewFrontend(c, c)
		c.SetDeadline(time.Now().Add(30 * time.Second))
		fes[i].Send(&pgproto3.StartupMessage{
			ProtocolVersion: pgproto3.ProtocolVersionNumber,
			Parameters:      map[string]string{"user": harness.User, "database": harness.Database},
		})
		if err := fes[i].Flush(); err != nil {
			return err
		}
		return untilReady(fes[i], nil)
	})

	begin := time.Now()
	parallel(t, sessions, func(i int) error {
		conns[i].SetDeadline(time.Now().Add(150 * time.Second))
		if _, err := conns[i].Write(msg); err != nil {
			return fmt.Errorf("sending the 8 MB statement: %w", err)
		}
		completed := false
		if err := untilReady(fes[i], &completed); err != nil {
			return err
		}
		if !completed {
			return fmt.Errorf("no CommandComplete for the 8 MB statement")
		}
		return nil
	})
	hwm, err := srv.HWM()
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("128 statements of 8 MB took %v; VmHWM %.1f MB", time.Since(begin), float64(hwm)/mb)
	if hwm > 128*mb {
		t.Errorf("VmHWM %d MB with 128 statements of 8 MB, want at most 128 MB", hwm/mb)
	}
	if srv.WatchdogFired() {
		t.Error("the watchdog killed the server")
	}
	// The server still answers. A new connection would be the 129th, so ask on
	// one of the 128.
	conns[0].SetDeadline(time.Now().Add(15 * time.Second))
	fes[0].Send(&pgproto3.Query{String: "SELECT 1"})
	if err := fes[0].Flush(); err != nil {
		t.Fatal(err)
	}
	completed := false
	if err := untilReady(fes[0], &completed); err != nil || !completed {
		t.Fatalf("SELECT 1 after the 8 MB statements: completed %v, %v", completed, err)
	}
}

// untilReady reads to the next ReadyForQuery. It returns a server error, and
// sets *completed if a CommandComplete came first.
func untilReady(fe *pgproto3.Frontend, completed *bool) error {
	for {
		m, err := fe.Receive()
		if err != nil {
			return err
		}
		switch m := m.(type) {
		case *pgproto3.ErrorResponse:
			return fmt.Errorf("server error %s %s", m.Code, m.Message)
		case *pgproto3.CommandComplete:
			if completed != nil {
				*completed = true
			}
		case *pgproto3.ReadyForQuery:
			return nil
		}
	}
}
