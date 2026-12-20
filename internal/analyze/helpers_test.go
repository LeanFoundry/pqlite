package analyze

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/parser"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
	"github.com/LeanFoundry/pqlite/internal/sqlitex"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

var templatePath string

// TestMain builds one database with catalog.Init; testAnalyzer copies it.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "analyze-test")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	code := func() int {
		defer os.RemoveAll(dir)
		templatePath = filepath.Join(dir, "template.db")
		db, err := sqlitex.Open(sqlitex.Options{Path: templatePath})
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		if err := catalog.Init(context.Background(), db.Writer(), catalog.InitOptions{}); err != nil {
			fmt.Fprintln(os.Stderr, "Init:", err)
			db.Close()
			return 1
		}
		if err := db.Close(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		return m.Run()
	}()
	os.Exit(code)
}

// testAnalyzer returns an Analyzer over a copy of the initialised catalog, with the search path
// "$user", public for user postgres. The copy and its snapshot are closed at the end of the test.
func testAnalyzer(t testing.TB) *Analyzer {
	t.Helper()
	return testAnalyzerWith(t, nil)
}

// testAnalyzerWith is testAnalyzer, after setup has written to the catalog through tx, in one
// transaction on the writer w that is then committed.
func testAnalyzerWith(t testing.TB, setup func(w *sqlitex.Conn, tx *catalog.Tx)) *Analyzer {
	t.Helper()
	b, err := os.ReadFile(templatePath)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "pqlite.db")
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	db, err := sqlitex.Open(sqlitex.Options{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if setup != nil {
		w := db.Writer()
		if _, err := w.Exec(ctx, "BEGIN IMMEDIATE"); err != nil {
			t.Fatal(err)
		}
		tx, err := catalog.NewCache(2<<20).BeginWrite(ctx, w)
		if err != nil {
			t.Fatal(err)
		}
		setup(w, tx)
		if _, err := w.Exec(ctx, "COMMIT"); err != nil {
			t.Fatal(err)
		}
		tx.End()
	}
	r, err := db.OpenReader()
	if err != nil {
		db.Close()
		t.Fatal(err)
	}
	snap, err := catalog.NewCache(2<<20).Begin(ctx, r)
	if err != nil {
		r.Close()
		db.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() { snap.Close(); r.Close(); db.Close() })
	sp, err := snap.ResolveSearchPath(ctx, []string{"$user", "public"}, "postgres", 0)
	if err != nil {
		t.Fatal(err)
	}
	return &Analyzer{Cat: snap, Path: sp, Env: pgtypes.DefaultEnv(), Database: "postgres"}
}

// parseTarget parses a SELECT of one statement and returns its first target expression and its
// FROM clause, nil if there is none.
func parseTarget(t testing.TB, sql string) (nodes.Node, *nodes.List) {
	t.Helper()
	stmts, err := parser.Parse(sql)
	if err != nil || len(stmts) != 1 {
		t.Fatalf("%s: %d statements, %v", sql, len(stmts), err)
	}
	sel := stmts[0].Node.(*nodes.SelectStmt)
	return sel.TargetList.Items[0].(*nodes.ResTarget).Val, sel.FromClause
}

// scopeFor returns a scope with one visible item, rtindex 1, named and shaped like relation name
// of pg_catalog.
func scopeFor(t testing.TB, a *Analyzer, name string) *Scope {
	t.Helper()
	item, err := relationItem(a, &nodes.RangeVar{Relname: name}, 1)
	if err != nil {
		t.Fatal(err)
	}
	return &Scope{Items: []*ScopeItem{item}}
}

// scopeForFrom returns the scope of a FROM clause that lists plain relations, with their aliases
// and column aliases. A relation that does not exist and a name listed twice are errors that step
// 2.2 gives, not the expression analyzer.
func scopeForFrom(a *Analyzer, from *nodes.List) (*Scope, error) {
	sc := &Scope{}
	for i, it := range from.Items {
		rv, ok := it.(*nodes.RangeVar)
		if !ok {
			return nil, fmt.Errorf("FROM item %T", it)
		}
		item, err := relationItem(a, rv, i+1)
		if err != nil {
			return nil, err
		}
		for _, other := range sc.Items {
			if other.Name == item.Name {
				return nil, fmt.Errorf("table name %q specified more than once", item.Name)
			}
		}
		sc.Items = append(sc.Items, item)
	}
	return sc, nil
}

// relationItem is the visible ScopeItem of a relation of pg_catalog, with its alias, if any.
func relationItem(a *Analyzer, rv *nodes.RangeVar, rtindex int) (*ScopeItem, error) {
	ctx := context.Background()
	oid, err := a.Cat.RelationID(ctx, a.Path, rv.Schemaname, rv.Relname)
	if err != nil {
		return nil, err
	}
	if oid == 0 {
		return nil, fmt.Errorf("relation %q does not exist", rv.Relname)
	}
	attrs, err := a.Cat.Attributes(ctx, oid)
	if err != nil {
		return nil, err
	}
	item := &ScopeItem{Name: rv.Relname, RTIndex: rtindex, RelID: oid, RelVisible: true, ColsVisible: true}
	for _, at := range attrs {
		item.Cols = append(item.Cols, ScopeCol{Name: at.Name, AttNum: at.Num, Type: at.TypeID, TypMod: at.TypMod, Coll: at.Collation, Dropped: at.IsDropped})
	}
	if rv.Alias != nil {
		item.Name, item.Aliased = rv.Alias.Aliasname, true
		if rv.Alias.Colnames != nil {
			for i, c := range rv.Alias.Colnames.Items {
				item.Cols[i].Name = c.(*nodes.String).Str
			}
		}
	}
	return item, nil
}

// analyzeSQL analyzes the first target expression of a SELECT, in the scope of its FROM clause of
// plain relations.
func analyzeSQL(t testing.TB, a *Analyzer, sql string) (Expr, error) {
	t.Helper()
	target, from := parseTarget(t, sql)
	var sc *Scope
	if from != nil {
		var err error
		if sc, err = scopeForFrom(a, from); err != nil {
			t.Fatal(err)
		}
	}
	return a.Expr(context.Background(), sql, target, sc, ExprKindSelectTarget)
}
