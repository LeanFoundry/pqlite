package ddl

import (
	"context"
	"slices"
	"testing"
)

// TestIndexColumnsDef: pg_get_indexdef_columns(indexrelid, true) of ruleutils.c: a column by its quoted
// name, a function call bare, and any other expression in parentheses, with operands parenthesized as
// the pretty rules of isSimpleNode do. INCLUDE columns are no key.
func TestIndexColumnsDef(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE TABLE ddl_dp (a integer, b text, c char(3), "B" integer)`)
	for i, c := range []struct {
		sql  string
		want []string
	}{
		{`(a, "B")`, []string{"a", `"B"`}},
		{`(lower(b))`, []string{"lower(b)"}},
		{`(a, lower(b))`, []string{"a", "lower(b)"}},
		{`(lower(b)) INCLUDE (a)`, []string{"lower(b)"}},
		{`((a + 1))`, []string{"(a + 1)"}},
		{`((a * 2 + 1))`, []string{"(a * 2 + 1)"}},
		{`(((a + 1) * 2))`, []string{"((a + 1) * 2)"}},
		{`((a - 1 - 2))`, []string{"(a - 1 - 2)"}},
		{`((a - (a - 2)))`, []string{"(a - (a - 2))"}},
		{`((b || 'x'))`, []string{"(b || 'x'::text)"}},
		{`(("B" * -1))`, []string{`("B" * '-1'::integer)`}},
		{`(lower(c))`, []string{"lower(c::text)"}},
		{`(coalesce(a, 0))`, []string{"COALESCE(a, 0)"}},
		{`((a::text))`, []string{"(a::text)"}},
	} {
		name := "ddl_dp_" + string(rune('a'+i))
		e.run(`CREATE INDEX ` + name + ` ON ddl_dp ` + c.sql)
		_, ix := e.indexRow(name)
		got, err := IndexColumnsDef(context.Background(), e.x.Tx.Snapshot, ix, nil, nil)
		if err != nil {
			t.Errorf("%s: %v", c.sql, err)
			continue
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: got %q, want %q", c.sql, got, c.want)
		}
	}
}

// TestIndexExpressionKinds: a unique index over an expression builds its key description with the deparser at
// CREATE INDEX (R7); the deparser prints CASE and IS NULL, which it once refused.
func TestIndexExpressionKinds(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE TABLE ddl_dk (a integer, b text)`)
	e.settle()
	e.run(`CREATE UNIQUE INDEX ddl_dk_w ON ddl_dk ((CASE WHEN a > 0 THEN 1 ELSE 2 END))`)
	e.run(`CREATE UNIQUE INDEX ddl_dk_n ON ddl_dk ((a IS NULL))`)
	e.run(`CREATE INDEX ddl_dk_nu ON ddl_dk ((CASE WHEN a > 0 THEN 1 ELSE 2 END))`)
}
