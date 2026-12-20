package mem

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgproto3"

	"github.com/LeanFoundry/pqlite/tests/harness"
)

// settle waits up to 45 s for the RSS of the server to fall below limit, and fails the test if it does not.
func settle(t *testing.T, srv *harness.Server, limit int64) {
	t.Helper()
	var got int64
	for deadline := time.Now().Add(45 * time.Second); ; time.Sleep(time.Second) {
		if got = rss(t, srv); got < limit || time.Now().After(deadline) {
			break
		}
	}
	t.Logf("RSS after the sessions closed: %.1f MB", float64(got)/mb)
	if got >= limit {
		t.Errorf("RSS %d MB 45 s after the sessions closed, want under %d MB", got/mb, limit/mb)
	}
}

// TestPreparedStatements parses and executes 10,000 distinct named statements, 78 or 79 on each of 128
// sessions at once, and keeps them all open. The peak stays within 128 MB, and the RSS falls under 64 MB
// within 45 s of closing the sessions.
func TestPreparedStatements(t *testing.T) {
	const sessions, statements = 128, 10000
	srv := harness.Start(t)
	conns := srv.ConnectN(t, sessions)
	begin := time.Now()
	parallel(t, sessions, func(i int) error {
		ctx, cancel := context.WithTimeout(context.Background(), 180*time.Second)
		defer cancel()
		for n := i; n < statements; n += sessions {
			name := fmt.Sprint("s", n)
			if _, err := conns[i].Prepare(ctx, name, fmt.Sprintf("SELECT %d + $1", n), nil); err != nil {
				return fmt.Errorf("Prepare %s: %w", name, err)
			}
			res := conns[i].ExecPrepared(ctx, name, [][]byte{[]byte("1000000")}, nil, nil).Read()
			if res.Err != nil {
				return fmt.Errorf("Execute %s: %w", name, res.Err)
			}
			if got, want := string(res.Rows[0][0]), fmt.Sprint(n+1000000); got != want {
				return fmt.Errorf("statement %s returned %s, want %s", name, got, want)
			}
		}
		return nil
	})
	t.Logf("%d statements took %v; RSS %.1f MB with them open", statements, time.Since(begin), float64(rss(t, srv))/mb)
	checkHWM(t, srv, "10,000 prepared statements")
	for _, c := range conns {
		c.Close(context.Background())
	}
	settle(t, srv, 64*mb)
	ping(t, srv)
}

// rawConnect opens a session on a socket and reads to its first ReadyForQuery.
func rawConnect(srv *harness.Server) (net.Conn, *pgproto3.Frontend, error) {
	c, err := harness.DialTCP(srv.Addr(), 0, 0)
	if err != nil {
		return nil, nil, err
	}
	fe := pgproto3.NewFrontend(c, c)
	c.SetDeadline(time.Now().Add(30 * time.Second))
	fe.Send(&pgproto3.StartupMessage{
		ProtocolVersion: pgproto3.ProtocolVersionNumber,
		Parameters:      map[string]string{"user": harness.User, "database": harness.Database},
	})
	if err := fe.Flush(); err != nil {
		c.Close()
		return nil, nil, err
	}
	if err := untilReady(fe, nil); err != nil {
		c.Close()
		return nil, nil, err
	}
	return c, fe, nil
}

// fetch sends the frontend messages and a Flush, and reads until the Execute among them ends. It
// returns the DataRows seen and whether the portal was suspended.
func fetch(fe *pgproto3.Frontend, msgs ...pgproto3.FrontendMessage) (rows int, suspended bool, err error) {
	for _, m := range msgs {
		fe.Send(m)
	}
	fe.Send(&pgproto3.Flush{})
	if err := fe.Flush(); err != nil {
		return 0, false, err
	}
	for {
		m, err := fe.Receive()
		if err != nil {
			return rows, false, err
		}
		switch m := m.(type) {
		case *pgproto3.ErrorResponse:
			return rows, false, fmt.Errorf("server error %s %s", m.Code, m.Message)
		case *pgproto3.DataRow:
			rows++
		case *pgproto3.PortalSuspended:
			return rows, true, nil
		case *pgproto3.CommandComplete:
			return rows, false, nil
		}
	}
}

// TestSuspendedPortals has 128 sessions each run a SELECT of 100,000 rows through one portal, 100 rows
// per Execute, with a Flush and no Sync between the Executes. The first Execute spools the rest of the
// rows (D5). The peak stays within 128 MB, the RSS falls under 64 MB within 45 s of closing the sessions,
// and no spool file is left.
func TestSuspendedPortals(t *testing.T) {
	const sessions, total, fetchSize = 128, 100000, 100
	srv := harness.Start(t)
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	c, err := srv.Connect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{
		"CREATE TABLE k (x integer)",
		"CREATE TABLE big (id integer, b text)",
		fmt.Sprintf("INSERT INTO k VALUES %s", values1000()),
		"INSERT INTO big SELECT a.x * 100 + b.x, 'row' FROM k a, k b WHERE b.x < 100",
	} {
		if err := harness.Exec(ctx, c, s); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
	}
	c.Close(ctx)
	time.Sleep(time.Second) // the server frees the slot: the 128 sessions below need all of them

	conns := make([]net.Conn, sessions)
	fes := make([]*pgproto3.Frontend, sessions)
	t.Cleanup(func() {
		for _, c := range conns {
			if c != nil {
				c.Close()
			}
		}
	})
	parallel(t, sessions, func(i int) (err error) {
		conns[i], fes[i], err = rawConnect(srv)
		return err
	})

	begin := time.Now()
	parallel(t, sessions, func(i int) error {
		conns[i].SetDeadline(time.Now().Add(180 * time.Second))
		fe := fes[i]
		rows, suspended, err := fetch(fe,
			&pgproto3.Parse{Query: "SELECT id, b FROM big ORDER BY id"},
			&pgproto3.Bind{},
			&pgproto3.Execute{MaxRows: fetchSize})
		for executes := 1; err == nil && suspended; executes++ {
			var n int
			n, suspended, err = fetch(fe, &pgproto3.Execute{MaxRows: fetchSize})
			rows += n
			if executes > total/fetchSize+2 {
				return fmt.Errorf("the portal is still suspended after %d Executes", executes)
			}
		}
		if err != nil {
			return err
		}
		if rows != total {
			return fmt.Errorf("fetched %d rows, want %d", rows, total)
		}
		fe.Send(&pgproto3.Sync{})
		if err := fe.Flush(); err != nil {
			return err
		}
		return untilReady(fe, nil)
	})
	t.Logf("128 portals of %d rows took %v", total, time.Since(begin))
	checkHWM(t, srv, "128 suspended portals")
	for _, c := range conns {
		c.Close()
	}
	settle(t, srv, 64*mb)
	ping(t, srv)
	left, err := filepath.Glob(filepath.Join(srv.Dir, "spool", "*"))
	if err != nil || len(left) != 0 {
		t.Errorf("spool files left after the sessions closed: %v, %v", left, err)
	}
	if _, err := os.Stat(filepath.Join(srv.Dir, "spool")); err != nil {
		t.Logf("spool directory: %v", err)
	}
}

// values1000 is the VALUES list of the integers 0 to 999.
func values1000() string {
	b := make([]byte, 0, 8000)
	for i := range 1000 {
		if i > 0 {
			b = append(b, ',')
		}
		b = fmt.Appendf(b, "(%d)", i)
	}
	return string(b)
}
