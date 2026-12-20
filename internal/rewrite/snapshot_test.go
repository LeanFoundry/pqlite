package rewrite_test

import (
	"context"
	"database/sql/driver"
	"errors"
	"flag"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/analyze"
	"github.com/LeanFoundry/pqlite/internal/exec"
	"github.com/LeanFoundry/pqlite/internal/parser"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgfunc"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
	"github.com/LeanFoundry/pqlite/internal/rewrite"
	"github.com/LeanFoundry/pqlite/internal/testdb"
)

var update = flag.Bool("update", false, "rewrite the testdata/*.golden files")

func TestMain(m *testing.M) { os.Exit(testdb.Main(m)) }

// failsPrefix starts the last line of a golden file whose SQL fails when it runs: the line is
// "-- fails: " and the SQLSTATE.
const failsPrefix = "-- fails: "

// fakeSession is the SessionInfo of the snapshot tests: the setting pqlite.x, user alice, schema public.
type fakeSession struct {
	testdb.NoSequences
	settings map[string]string
}

func (s *fakeSession) CurrentSetting(name string, missingOK bool) (string, bool, error) {
	if v, ok := s.settings[name]; ok {
		return v, true, nil
	}
	if missingOK {
		return "", false, nil
	}
	return "", false, pgerr.New(pgerr.UndefinedObject, "unrecognized configuration parameter \"%s\"", name)
}

func (s *fakeSession) SetConfig(name string, value *string, local bool) (string, error) {
	if value == nil {
		return "", nil
	}
	s.settings[name] = *value
	return *value, nil
}

func (s *fakeSession) User() string                         { return "alice" }
func (s *fakeSession) Database() string                     { return "postgres" }
func (s *fakeSession) CurrentSchema() (string, bool, error) { return "public", true, nil }

// runner runs SQL on the writer connection of a testdb database with the callbacks of package
// exec; it returns every row.
type runner func(sql string, args ...driver.Value) ([][]driver.Value, error)

// harness is a testdb database with its analyzer, rewriter and runner.
type harness struct {
	rw  *rewrite.Rewriter
	a   *analyze.Analyzer
	run runner
}

// newHarness opens a testdb database. Its callbacks are exec.Dispatch and exec.AggDispatch, and the
// writer connection holds the function context.
func newHarness(t testing.TB) *harness {
	t.Helper()
	db, snap, sp := testdb.OpenCalls(t, exec.Dispatch, exec.AggDispatch)
	fctx := &pgfunc.Ctx{Env: pgtypes.DefaultEnv(), Mem: pgfunc.NewAccountant(1 << 30), Session: &fakeSession{settings: map[string]string{"pqlite.x": "v"}}}
	w := db.Writer()
	w.Data = fctx
	return &harness{
		rw: &rewrite.Rewriter{Cat: snap},
		a:  &analyze.Analyzer{Cat: snap, Path: sp, Env: fctx.Env, Call: fctx.Call, VarParams: true, Database: "postgres"},
		run: func(sql string, args ...driver.Value) ([][]driver.Value, error) {
			rows, err := w.Query(context.Background(), sql, args...)
			if err != nil {
				return nil, err
			}
			defer rows.Close()
			var out [][]driver.Value
			for {
				dest := make([]driver.Value, len(rows.Columns()))
				if err := rows.Next(dest); err != nil {
					if err == io.EOF {
						return out, nil
					}
					return nil, err
				}
				out = append(out, dest)
			}
		},
	}
}

// plan analyzes, folds and rewrites the one statement of sql.
func (h *harness) plan(t *testing.T, sql string) (*rewrite.Plan, error) {
	t.Helper()
	stmts, err := parser.Parse(sql)
	if err != nil || len(stmts) != 1 {
		t.Fatalf("%s: %d statements, %v", sql, len(stmts), err)
	}
	ctx := context.Background()
	q, err := h.a.Statement(ctx, sql, stmts[0].Node)
	if err == nil {
		err = h.a.FoldQuery(ctx, q)
	}
	if err != nil {
		return nil, err
	}
	return h.rw.Query(ctx, q)
}

// sqlstate is the SQLSTATE of err, "XX000" for an error that is not a pgerr.Error.
func sqlstate(err error) string {
	var pe *pgerr.Error
	if errors.As(err, &pe) {
		return pe.Code
	}
	return "XX000"
}

// snapshot is the text of a golden file for sql: the emitted SQL, then "-- fails: <SQLSTATE>" when
// running it fails; or "ERROR <SQLSTATE>: <message>" when the statement does not reach SQLite.
func snapshot(t *testing.T, sql string) string {
	t.Helper()
	h := newHarness(t)
	p, err := h.plan(t, sql)
	if err != nil {
		var pe *pgerr.Error
		if errors.As(err, &pe) {
			return "ERROR " + pe.Code + ": " + pe.Message + "\n"
		}
		t.Fatalf("%s: %v", sql, err)
	}
	var b strings.Builder
	for _, s := range p.Steps {
		e, ok := s.(rewrite.ExecSQL)
		if !ok {
			t.Fatalf("%s: step %T", sql, s)
		}
		b.WriteString(e.SQL + "\n")
		// A statement with parameters runs with each of them NULL.
		if _, err := h.run(e.SQL, make([]driver.Value, len(e.Args))...); err != nil {
			b.WriteString(failsPrefix + sqlstate(err) + "\n")
			t.Logf("%s: execution failed with %v", sql, err)
		}
	}
	return b.String()
}

// TestSnapshots: each testdata/<name>.sql holds one statement; the SQL that the rewriter emits for
// it, and the SQLSTATE of running that SQL when it fails, must equal testdata/<name>.golden. With
// -update the golden files are rewritten.
func TestSnapshots(t *testing.T) {
	files, err := filepath.Glob("testdata/*.sql")
	if err != nil || len(files) == 0 {
		t.Fatalf("no testdata: %v", err)
	}
	for _, f := range files {
		name := strings.TrimSuffix(filepath.Base(f), ".sql")
		t.Run(name, func(t *testing.T) {
			src, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			sql := strings.TrimSpace(string(src))
			got := snapshot(t, sql)
			golden := strings.TrimSuffix(f, ".sql") + ".golden"
			if *update {
				if err := os.WriteFile(golden, []byte(got), 0o644); err != nil {
					t.Fatal(err)
				}
				return
			}
			want, err := os.ReadFile(golden)
			if err != nil {
				t.Fatal(err)
			}
			if got != string(want) {
				t.Errorf("%s\n got: %s want: %s", sql, got, want)
			}
		})
	}
}
