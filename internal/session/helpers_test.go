package session

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/exec"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/rewrite"
	"github.com/LeanFoundry/pqlite/internal/sched"
	"github.com/LeanFoundry/pqlite/internal/sqlitex"
	"github.com/LeanFoundry/pqlite/internal/testdb"
	"github.com/LeanFoundry/pqlite/internal/wire"
)

func TestMain(m *testing.M) { os.Exit(testdb.Main(m)) }

// capture records what a query sends to wire.Results.
type capture struct {
	sets    []resultSet // sets with a RowDescription, in order; the last has complete false until its Complete
	tags    []string
	empties int
	notices []*pgerr.Error
}

type resultSet struct {
	cols []string
	oids []uint32
	rows [][]string
	nils [][]bool // nils[i][j] is true if rows[i][j] is NULL

	complete bool // the statement that sent the set reached its CommandComplete
}

func (c *capture) RowDescription(cols []wire.Column) {
	rs := resultSet{}
	for _, col := range cols {
		rs.cols = append(rs.cols, string(col.Name))
		rs.oids = append(rs.oids, col.DataTypeOID)
	}
	c.sets = append(c.sets, rs)
}

func (c *capture) DataRow(values [][]byte) error {
	row := make([]string, len(values))
	null := make([]bool, len(values))
	for i, v := range values {
		row[i], null[i] = string(v), v == nil
	}
	last := &c.sets[len(c.sets)-1]
	last.rows = append(last.rows, row)
	last.nils = append(last.nils, null)
	return nil
}

func (c *capture) Complete(tag string) {
	c.tags = append(c.tags, tag)
	if n := len(c.sets); n > 0 {
		c.sets[n-1].complete = true // a tag without a set (SET) finds the last set already complete
	}
}

func (c *capture) Empty()                { c.empties++ }
func (c *capture) Notice(e *pgerr.Error) { c.notices = append(c.notices, e) }

// open starts a session of user "postgres" with the given startup parameters.
func open(t *testing.T, params map[string]string) *Session {
	t.Helper()
	return openWith(t, Config{}, params)
}

func openWith(t *testing.T, cfg Config, params map[string]string) *Session {
	t.Helper()
	return openCached(t, cfg, params, 2<<20)
}

// openCached is openWith with a catalog cache of catBytes.
func openCached(t *testing.T, cfg Config, params map[string]string, catBytes int) *Session {
	t.Helper()
	return openStartup(t, cfg, wire.Startup{User: "postgres", Database: "postgres", Params: params}, catBytes)
}

// openStartup is openCached for a startup packet st.
func openStartup(t *testing.T, cfg Config, st wire.Startup, catBytes int) *Session {
	t.Helper()
	h, err := NewHandler(cfg)
	if err != nil {
		t.Fatalf("NewHandler: %v", err)
	}
	db, _, _ := testdb.OpenCalls(t, Dispatch, exec.AggDispatch)
	sch := sched.New(sched.Config[*sqlitex.Conn]{
		PoolSize:  2,
		OpenRead:  db.OpenReader,
		OpenWrite: func() (*sqlitex.Conn, error) { return db.Writer(), nil },
	})
	t.Cleanup(sch.Close)
	h.SetScheduler(sch)
	h.SetCaches(catalog.NewCache(catBytes), rewrite.NewCache(4<<20))
	sess, err := h.Open(context.Background(), st)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(sess.Close) // runs before sch.Close: the writer goes back first
	return sess.(*Session)
}

// run sends sql through Simple.
func run(s *Session, sql string) (*capture, error) {
	c := &capture{}
	err := s.Simple(context.Background(), sql, c)
	return c, err
}

// mustRun runs sql and fails the test on an error.
func mustRun(t *testing.T, s *Session, sql string) *capture {
	t.Helper()
	c, err := run(s, sql)
	if err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	return c
}

// show returns the value SHOW name prints.
func show(t *testing.T, s *Session, name string) string {
	t.Helper()
	c := mustRun(t, s, "SHOW "+name)
	if len(c.sets) != 1 || len(c.sets[0].rows) != 1 || len(c.sets[0].rows[0]) != 1 {
		t.Fatalf("SHOW %s returned %+v", name, c.sets)
	}
	return c.sets[0].rows[0][0]
}

// errOf returns the *pgerr.Error that err is, failing the test if it is not one.
func errOf(t *testing.T, err error) *pgerr.Error {
	t.Helper()
	pe, ok := err.(*pgerr.Error)
	if !ok {
		t.Fatalf("error %v (%T) is not a *pgerr.Error", err, err)
	}
	return pe
}

// wantErr checks that err is a *pgerr.Error with the SQLSTATE and message.
func wantErr(t *testing.T, err error, code, msg string) *pgerr.Error {
	t.Helper()
	if err == nil {
		t.Fatalf("no error, want %s %q", code, msg)
	}
	pe := errOf(t, err)
	if pe.Code != code || pe.Message != msg {
		t.Fatalf("error %s %q, want %s %q", pe.Code, pe.Message, code, msg)
	}
	return pe
}

func paramMap(ps []wire.Param) map[string]string {
	m := map[string]string{}
	for _, p := range ps {
		m[p.Name] = p.Value
	}
	return m
}

func names(ps []wire.Param) string {
	var n []string
	for _, p := range ps {
		n = append(n, p.Name)
	}
	return strings.Join(n, ",")
}
