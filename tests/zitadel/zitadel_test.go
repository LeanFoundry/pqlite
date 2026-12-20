// Package zitadel replays on pqlite the statements that Zitadel sends
// PostgreSQL 18 during start-from-init. record.sh records them (make
// qa-zitadel does when the log is missing); the log is not in the repository.
package zitadel

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/LeanFoundry/pqlite/tests/harness"
)

func TestMain(m *testing.M) {
	os.Exit(harness.RunMain(m))
}

// logPath is the log that record.sh writes, or $PQLITE_ZITADEL_LOG.
func logPath() string {
	if p := os.Getenv("PQLITE_ZITADEL_LOG"); p != "" {
		return p
	}
	return "../results/zitadel/start-from-init.log"
}

func TestZitadelStartFromInit(t *testing.T) {
	path := logPath()
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		t.Skipf("%s is missing: run make qa-zitadel, which records it", path)
	}
	if err != nil {
		t.Fatal(err)
	}
	es, err := parse(f)
	f.Close()
	if err != nil {
		t.Fatal(err)
	}
	if v, err := os.ReadFile(strings.TrimSuffix(path, "start-from-init.log") + "VERSION"); err == nil {
		t.Logf("log of %s", strings.TrimSpace(string(v)))
	}
	srv := harness.Start(t, "max_connections=60")
	n, fails := replay(t, srv, es)
	t.Logf("statements %d, failed %d", n, len(fails))
	for _, fl := range fails {
		t.Errorf("statement %d (pid %s): %s %s\n%s", fl.index, fl.pid, fl.code, fl.msg, fl.sql)
	}
	if n < 1000 {
		t.Errorf("only %d statements in %s", n, path)
	}
}

// TestReplayReportsFailures checks the replay itself: parameters arrive, a
// failing statement is reported, and a statement that waits for another
// connection's transaction does not stop the replay.
func TestReplayReportsFailures(t *testing.T) {
	log := `2026-12-18 01:00:00.000 UTC [1] LOG:  statement: CREATE TABLE t (a int PRIMARY KEY, b text)
2026-12-18 01:00:00.001 UTC [1] LOG:  statement: BEGIN
2026-12-18 01:00:00.002 UTC [1] LOG:  execute <unnamed>: INSERT INTO t VALUES ($1, $2)
2026-12-18 01:00:00.002 UTC [1] DETAIL:  Parameters: $1 = '1', $2 = 'it''s
two lines'
2026-12-18 01:00:00.003 UTC [2] LOG:  statement: INSERT INTO t VALUES (2, 'waits for pid 1')
2026-12-18 01:00:00.004 UTC [1] LOG:  statement: COMMIT
2026-12-18 01:00:00.005 UTC [2] LOG:  execute <unnamed>: SELECT 1/$1
2026-12-18 01:00:00.005 UTC [2] DETAIL:  Parameters: $1 = '0'
2026-12-18 01:00:00.006 UTC [3] LOG:  statement: SELECT count(*) FROM t WHERE b = E'it\'s\ntwo lines' HAVING count(*) = 1
2026-12-18 01:00:00.007 UTC [3] LOG:  duration: 0.1 ms
`
	es, err := parse(strings.NewReader(log))
	if err != nil {
		t.Fatal(err)
	}
	srv := harness.Start(t)
	n, fails := replay(t, srv, es)
	if n != 7 || len(fails) != 1 || fails[0].code != "22012" || fails[0].index != 5 {
		t.Fatalf("replayed %d, failures %+v; want 7 and one 22012 at statement 5", n, fails)
	}
	c, err := srv.Connect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close(context.Background())
	rs, err := c.Exec(context.Background(), "SELECT count(*) FROM t").ReadAll()
	if err != nil || string(rs[0].Rows[0][0]) != "2" {
		t.Fatalf("rows after the replay: %v %v", rs, err)
	}
}

type entry struct{ pid, kind, text string }

var head = regexp.MustCompile(`^\d{4}-\d\d-\d\d \d\d:\d\d:\d\d\.\d+ \S+ \[(\d+)\] ([A-Z]+):  (.*)$`)

// parse reads a PostgreSQL log in the default format with log_statement=all.
func parse(r interface{ Read([]byte) (int, error) }) ([]entry, error) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	var es []entry
	for sc.Scan() {
		l := sc.Text()
		if m := head.FindStringSubmatch(l); m != nil {
			es = append(es, entry{m[1], m[2], m[3]})
		} else if len(es) > 0 {
			es[len(es)-1].text += "\n" + l
		}
	}
	return es, sc.Err()
}

// params parses a Parameters detail: $1 = 'text with doubled quotes', $2 = NULL.
func params(s string) [][]byte {
	var out [][]byte
	s = strings.TrimPrefix(s, "Parameters: ")
	for len(s) > 0 {
		i := strings.Index(s, " = ")
		if i < 0 {
			break
		}
		s = s[i+3:]
		if strings.HasPrefix(s, "NULL") {
			out = append(out, nil)
			s = s[4:]
		} else {
			var b strings.Builder
			j := 1
			for ; j < len(s); j++ {
				if s[j] == '\'' {
					if j+1 < len(s) && s[j+1] == '\'' {
						b.WriteByte('\'')
						j++
						continue
					}
					break
				}
				b.WriteByte(s[j])
			}
			out = append(out, []byte(b.String()))
			s = s[min(j+1, len(s)):]
		}
		s = strings.TrimPrefix(s, ", ")
	}
	return out
}

type stmt struct {
	index int
	pid   string
	sql   string
	ps    [][]byte
	ext   bool
}

type failure struct {
	index          int
	pid, code, msg string
	sql            string
}

// replay runs the logged statements on srv, one connection per logged
// backend pid, each pid's in order. It waits for a statement up to a second
// before it sends the next one of another pid, as a statement that PostgreSQL
// logged can wait there for a lock of a later one's connection.
func replay(t *testing.T, srv *harness.Server, es []entry) (int, []failure) {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
	defer cancel()
	var ss []stmt
	for i, e := range es {
		if e.kind != "LOG" {
			continue
		}
		s := stmt{index: len(ss), pid: e.pid}
		switch {
		case strings.HasPrefix(e.text, "statement: "):
			s.sql = strings.TrimPrefix(e.text, "statement: ")
		case strings.HasPrefix(e.text, "execute "):
			s.sql = e.text[strings.Index(e.text, ": ")+2:]
			s.ext = true
			if i+1 < len(es) && es[i+1].pid == e.pid && es[i+1].kind == "DETAIL" && strings.HasPrefix(es[i+1].text, "Parameters: ") {
				s.ps = params(es[i+1].text)
			}
		default:
			continue
		}
		ss = append(ss, s)
	}

	queues := map[string]chan stmt{}
	results := make(chan failure, len(ss))
	done := make([]chan struct{}, len(ss))
	for i := range done {
		done[i] = make(chan struct{})
	}
	worker := func(q chan stmt) {
		var c *pgconn.PgConn
		for s := range q {
			err := ctx.Err()
			if c == nil && err == nil {
				c, err = srv.Connect(ctx)
			}
			if err == nil {
				err = run(ctx, c, s)
			}
			if err != nil {
				fl := failure{index: s.index, pid: s.pid, code: "?", msg: err.Error(), sql: s.sql}
				var pe *pgconn.PgError
				if errors.As(err, &pe) {
					fl.code, fl.msg = pe.Code, pe.Message
				}
				results <- fl
				if c != nil && c.IsClosed() {
					c = nil
				}
			}
			close(done[s.index])
		}
		if c != nil {
			c.Close(context.Background())
		}
	}
	for _, s := range ss {
		q := queues[s.pid]
		if q == nil {
			q = make(chan stmt, len(ss))
			queues[s.pid] = q
			go worker(q)
		}
		q <- s
		select {
		case <-done[s.index]:
		case <-time.After(time.Second):
		}
	}
	for _, q := range queues {
		close(q)
	}
	for i := range done {
		select {
		case <-done[i]:
		case <-ctx.Done():
			t.Fatalf("replay did not finish: statement %d (pid %s) still runs: %s", i, ss[i].pid, ss[i].sql)
		}
	}
	close(results)
	var fails []failure
	for fl := range results {
		fails = append(fails, fl)
	}
	slices.SortFunc(fails, func(a, b failure) int { return a.index - b.index })
	return len(ss), fails
}

func run(ctx context.Context, c *pgconn.PgConn, s stmt) error {
	if !s.ext {
		_, err := c.Exec(ctx, s.sql).ReadAll()
		return err
	}
	sd, err := c.Prepare(ctx, "", s.sql, nil)
	if err != nil {
		return err
	}
	if len(sd.ParamOIDs) != len(s.ps) {
		return fmt.Errorf("the log has %d parameters, the statement %d", len(s.ps), len(sd.ParamOIDs))
	}
	return c.ExecParams(ctx, s.sql, s.ps, sd.ParamOIDs, nil, nil).Read().Err
}
