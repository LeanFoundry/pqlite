package ddl

import (
	"context"
	"os"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/analyze"
	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/exec"
	"github.com/LeanFoundry/pqlite/internal/parser"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgfunc"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
	"github.com/LeanFoundry/pqlite/internal/sqlitex"
	"github.com/LeanFoundry/pqlite/internal/testdb"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

func TestMain(m *testing.M) { os.Exit(testdb.Main(m)) }

// env is a write transaction on a copy of the template database, as the session opens one.
type env struct {
	t       *testing.T
	db      *sqlitex.DB
	x       *Ctx
	cache   *catalog.Cache
	notices []*pgerr.Error
	done    bool
}

func newEnv(t *testing.T) *env {
	t.Helper()
	db, _, _ := testdb.OpenCalls(t, exec.Dispatch, nil)
	e := &env{t: t, db: db, cache: catalog.NewCache(2 << 20)}
	pe := pgtypes.DefaultEnv()
	pe.Enums = txEnums{e}
	fn := &pgfunc.Ctx{Env: pe}
	e.x = &Ctx{Conn: db.Writer(), User: "postgres", Owner: 10, TopLevel: true, Fn: fn, Notice: func(n *pgerr.Error) { e.notices = append(e.notices, n) },
		Analyzer: func() *analyze.Analyzer {
			return &analyze.Analyzer{Cat: e.x.Tx.Snapshot, Path: e.x.Path, Env: pe, Call: fn.Call, Database: "postgres"}
		}}
	e.begin()
	t.Cleanup(func() {
		if !e.done {
			e.end("ROLLBACK")
		}
	})
	return e
}

// begin starts a write transaction and its Tx.
func (e *env) begin() {
	e.t.Helper()
	ctx := context.Background()
	if _, err := e.x.Conn.Exec(ctx, "BEGIN IMMEDIATE"); err != nil {
		e.t.Fatal(err)
	}
	tx, err := e.cache.BeginWrite(ctx, e.x.Conn)
	if err != nil {
		e.t.Fatal(err)
	}
	e.x.Tx, e.done = tx, false
	e.setPath()
}

// setPath sets the search_path to names, which defaults to "$user", public, and resolves it on the Tx.
func (e *env) setPath(names ...string) {
	e.t.Helper()
	if names == nil {
		names = []string{"$user", "public"}
	}
	// The session's temp schema, which the tests of temporary relations create as pg_temp_0, is part of the
	// path while its row is in the catalog, as the session's tempNS validation has it.
	var temp uint32
	if n := e.namespace(catalog.TempSchemaName(0)); n != nil {
		temp = n.OID
	}
	p, err := e.x.Tx.ResolveSearchPath(context.Background(), names, "postgres", temp)
	if err != nil {
		e.t.Fatal(err)
	}
	e.x.Names, e.x.Path = names, p
}

// end finishes the transaction with COMMIT or ROLLBACK and ends the Tx.
func (e *env) end(how string) {
	e.t.Helper()
	if _, err := e.x.Conn.Exec(context.Background(), how); err != nil {
		e.t.Fatal(err)
	}
	e.x.Tx.End()
	e.done = true
}

// exec parses sql, which is one statement, and runs it.
func (e *env) exec(sql string) (string, error) {
	e.t.Helper()
	stmts, err := parser.Parse(sql)
	if err != nil || len(stmts) != 1 {
		e.t.Fatalf("%s: %d statements, error %v", sql, len(stmts), err)
	}
	e.x.SQL = sql
	return Exec(context.Background(), e.x, stmts[0].Node)
}

// namespace returns the pg_namespace row of name, or nil.
func (e *env) namespace(name string) *catalog.Namespace {
	e.t.Helper()
	n, err := e.x.Tx.NamespaceByName(context.Background(), name)
	if err != nil {
		e.t.Fatal(err)
	}
	return n
}

func wantErr(t *testing.T, err error, code, msg string) *pgerr.Error {
	t.Helper()
	pe, ok := err.(*pgerr.Error)
	if !ok {
		t.Fatalf("error %v (%T), want %s %q", err, err, code, msg)
	}
	if pe.Code != code || pe.Message != msg {
		t.Fatalf("error %s %q, want %s %q", pe.Code, pe.Message, code, msg)
	}
	return pe
}

func parseOne(t *testing.T, sql string) nodes.Node {
	t.Helper()
	stmts, err := parser.Parse(sql)
	if err != nil || len(stmts) != 1 {
		t.Fatalf("%s: %d statements, error %v", sql, len(stmts), err)
	}
	return stmts[0].Node
}
