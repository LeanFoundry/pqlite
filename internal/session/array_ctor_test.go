package session

import (
	"context"
	"slices"
	"strings"
	"testing"
)

// TestArrayConstructorParams: ARRAY[...] over parameters and columns runs through helper -50 and -51
// and prints as array_out does.
func TestArrayConstructorParams(t *testing.T) {
	s := open(t, nil)
	mustParse(t, s, "", "SELECT ARRAY[$1, $2], ARRAY[[$1, 'x'], [$2, NULL]]")
	if err := s.Bind(context.Background(), "", "", nil, [][]byte{[]byte("a b"), nil}, nil); err != nil {
		t.Fatal(err)
	}
	rows, _ := rowsAndTag(t, mustExec(t, s, ""))
	if len(rows) != 1 || rows[0] != `{"a b",NULL}|{{"a b",x},{NULL,NULL}}` {
		t.Errorf("rows %q", rows)
	}
	mustRun(t, s, "CREATE TABLE ar_c (a int, b float8)")
	mustRun(t, s, "INSERT INTO ar_c VALUES (1, 2), (2, 2.5), (NULL, NULL)")
	if got := rowsOf(t, s, "SELECT ARRAY[a, a * 2], ARRAY[b, 1] FROM ar_c ORDER BY a"); !slices.Equal(got, []string{"{1,2}|{2,1}", "{2,4}|{2.5,1}", "{NULL,NULL}|{NULL,1}"}) {
		t.Errorf("rows %q", got)
	}
}

// TestArrayCoerce: a cast of an array converts each element (ArrayCoerceExpr, parse_coerce.c:922)
// and keeps the dimensions and lower bounds, over constants and columns.
func TestArrayCoerce(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE ar_k (id int, a int[], t text[])")
	mustRun(t, s, "INSERT INTO ar_k VALUES (1, '{1,NULL,3}', '{1.5,x}'), (2, NULL, NULL), (3, '{}', '{}')")
	for _, c := range [][2]string{
		{"SELECT '{1,2,3}'::int[]::bigint[], '{1.5,2.5}'::numeric[]::int[], '{1,2}'::int[]::text[]", "{1,2,3}|{2,3}|{1,2}"},
		{"SELECT '{abc,de}'::text[]::varchar(2)[], ARRAY[1, 2]::float8[]", "{ab,de}|{1,2}"},
		{"SELECT '[0:1][2:3]={{1,2},{3,4}}'::int[]::bigint[]", "[0:1][2:3]={{1,2},{3,4}}"},
		{"SELECT a::bigint[], a::float8[], a::text[] FROM ar_k WHERE id = 1", "{1,NULL,3}|{1,NULL,3}|{1,NULL,3}"},
		{"SELECT t::varchar(1)[] FROM ar_k WHERE id = 1", "{1,x}"},
		{"SELECT a::bigint[], a::text[], a::int[] FROM ar_k WHERE id = 3", "{}|{}|{}"},
		{"SELECT a::bigint[], a::text[] FROM ar_k WHERE id = 2", "<null>|<null>"},
	} {
		if got := rowsOf(t, s, c[0]); len(got) != 1 || got[0] != c[1] {
			t.Errorf("%s: %q, want %q", c[0], got, c[1])
		}
	}
	for _, c := range [][2]string{
		{"SELECT '{1.5,x}'::text[]::int[]", `invalid input syntax for type integer: "1.5"`},
		{"SELECT '{2147483648}'::bigint[]::int[]", "integer out of range"},
	} {
		if _, err := run(s, c[0]); err == nil || errOf(t, err).Message != c[1] {
			t.Errorf("%s: %v, want %q", c[0], err, c[1])
		}
	}
}

// An ARRAY[...] of 50,000 elements that are not constants is built from pieces joined as a balanced tree: SQLite's
// parser refuses a nesting of a few hundred levels.
func TestArrayConstructorLong(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE al_t (n int)")
	mustRun(t, s, "INSERT INTO al_t VALUES (1), (2)")
	sql := "SELECT array_length(ARRAY[" + strings.TrimSuffix(strings.Repeat("n, ", 50000), ", ") + "], 1), (ARRAY[" +
		strings.TrimSuffix(strings.Repeat("n, ", 1500), ", ") + "])[1500] FROM al_t WHERE n = 2"
	if got := rowsOf(t, s, sql); !slices.Equal(got, []string{"50000|2"}) {
		t.Errorf("rows %q", got)
	}
}
