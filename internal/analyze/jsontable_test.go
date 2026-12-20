package analyze

import (
	"context"
	"slices"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/parser"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
)

func analyzeJsonTable(t *testing.T, a *Analyzer, sql string) (*Query, error) {
	t.Helper()
	stmts, err := parser.Parse(sql)
	if err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	return a.Statement(context.Background(), sql, stmts[0].Node)
}

// TestJsonTableShape: the entry of a JSON_TABLE is a function entry with a TableFunc, the document as its first
// function and one JsonExpr for each column that is not FOR ORDINALITY; the plan has a scan for each path, joined
// as siblings for NESTED PATHs of one parent; the columns take the types of their declarations.
func TestJsonTableShape(t *testing.T) {
	a := testAnalyzer(t)
	q, err := analyzeJsonTable(t, a, `SELECT * FROM JSON_TABLE(jsonb '[]', '$[*]' PASSING 1 AS x COLUMNS (
		id FOR ORDINALITY, a int, b text FORMAT JSON PATH '$.b', c bool EXISTS PATH '$.c',
		NESTED PATH '$.n[*]' COLUMNS (d int), NESTED PATH '$.m[*]' COLUMNS (e text))) jt`)
	if err != nil {
		t.Fatal(err)
	}
	rte := q.RTable[0]
	tf := rte.TableFunc
	if rte.Kind != RTEFunction || tf == nil || !rte.InFromCl || rte.Lateral {
		t.Fatalf("entry: %+v", rte)
	}
	if got, want := rte.Eref.ColNames, []string{"id", "a", "b", "c", "d", "e"}; !slices.Equal(got, want) {
		t.Errorf("columns %v, want %v", got, want)
	}
	if got, want := rte.ColTypes, []uint32{pgoid.INT4OID, pgoid.INT4OID, pgoid.TEXTOID, pgoid.BOOLOID, pgoid.INT4OID, pgoid.TEXTOID}; !slices.Equal(got, want) {
		t.Errorf("types %v, want %v", got, want)
	}
	// The document, then a JsonExpr for each column but the ordinality.
	if len(rte.Funcs) != 6 || tf.ColExprs[0] != 0 {
		t.Fatalf("funcs %d, column expressions %v", len(rte.Funcs), tf.ColExprs)
	}
	for i := 1; i < 6; i++ {
		if _, ok := rte.Funcs[tf.ColExprs[i]].(*JsonExpr); !ok {
			t.Errorf("column %d: %T", i, rte.Funcs[tf.ColExprs[i]])
		}
	}
	p := tf.Plans[tf.Root]
	if p.Path != "$[*]" || p.Child < 0 {
		t.Fatalf("plan: %+v", p)
	}
	join := tf.Plans[p.Child]
	if join.Left < 0 || tf.Plans[join.Left].Path != "$.\"n\"[*]" || tf.Plans[join.Right].Path != "$.\"m\"[*]" {
		t.Errorf("the NESTED paths: %+v", join)
	}
}

// TestJsonTableErrors: the errors of parse_jsontable.c and of the ON ERROR of the table, with their positions.
func TestJsonTableErrors(t *testing.T) {
	a := testAnalyzer(t)
	for _, c := range []struct {
		sql, code, msg string
		pos            int
	}{
		{`SELECT * FROM JSON_TABLE(jsonb '1', '$' COLUMNS (a int, a int))`, pgerr.DuplicateAlias, "duplicate JSON_TABLE column or path name: a", 57},
		{`SELECT * FROM JSON_TABLE(jsonb '1', '$' AS a COLUMNS (a int))`, pgerr.DuplicateAlias, "duplicate JSON_TABLE column or path name: a", 55},
		{`SELECT * FROM JSON_TABLE(jsonb '1', '$' COLUMNS (a FOR ORDINALITY, b FOR ORDINALITY))`, pgerr.SyntaxError, "only one FOR ORDINALITY column is allowed", 68},
		{`SELECT * FROM JSON_TABLE(jsonb '1', '$' COLUMNS (a int)) AS f (x, y)`, pgerr.InvalidColumnReference, "JSON_TABLE function has 1 columns available but 2 columns specified", 0},
	} {
		_, err := analyzeJsonTable(t, a, c.sql)
		pe, ok := err.(*pgerr.Error)
		if !ok {
			t.Errorf("%s: got %v", c.sql, err)
			continue
		}
		if pe.Code != c.code || pe.Message != c.msg || pe.Position != c.pos {
			t.Errorf("%s: got %s %q at %d, want %s %q at %d", c.sql, pe.Code, pe.Message, pe.Position, c.code, c.msg, c.pos)
		}
	}
}
