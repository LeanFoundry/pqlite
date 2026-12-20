package session

import (
	"context"
	"slices"
	"testing"
)

// TestArraySubscripts: subscripts and slices of arrays (SubscriptingRef) over constants, columns and
// parameters, in the select list, WHERE and ORDER BY, and the errors of the analyzer.
func TestArraySubscripts(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE ar_s (id int, a int[], t text[], g int[])")
	mustRun(t, s, "INSERT INTO ar_s VALUES (1, '{5,6,7}', '{x,\"y z\"}', '{{1,2,3},{4,5,6}}'), (2, NULL, '{}', NULL), (3, '{}', NULL, '{}')")
	for _, c := range [][2]string{
		{"SELECT a[1], a[3], a[4], a[0], t[2], g[2][3], g[2], g[1][4] FROM ar_s WHERE id = 1", "5|7|<null>|<null>|y z|6|<null>|<null>"},
		{"SELECT a[1:2], a[:2], a[2:], a[:], a[2:1], a[5:9] FROM ar_s WHERE id = 1", "{5,6}|{5,6}|{6,7}|{5,6,7}|{}|{}"},
		{"SELECT g[1:2][2:3], g[2:2], g[1:2][2], g[:1][3:] FROM ar_s WHERE id = 1", "{{2,3},{5,6}}|{{4,5,6}}|{{1,2},{4,5}}|{{3}}"},
		{"SELECT a[1], a[1:2], t[1] FROM ar_s WHERE id = 2", "<null>|<null>|<null>"},
		{"SELECT a[1], a[1:2], g[1][1] FROM ar_s WHERE id = 3", "<null>|{}|<null>"},
		{"SELECT a[id], a[id + 1:id + 2] FROM ar_s WHERE id = 1", "5|{6,7}"},
		{"SELECT a[NULL], a[1:NULL], a[NULL:1] FROM ar_s WHERE id = 1", "<null>|<null>|<null>"},
		{"SELECT (ARRAY[10, 20, 30])[2], (ARRAY[ARRAY[1, 2], ARRAY[3, 4]])[2][1], (ARRAY['a', 'b'])[1:1]", "20|3|{a}"},
		{"SELECT ('1 2 3'::int2vector)[0], ('1 2 3'::int2vector)[1:2], ('10 20'::oidvector)[1], (('1 2'::int2vector)[0:1])::text", "1|{2,3}|20|{1,2}"},
		{"SELECT ('{1,2,3}'::int[])[2:3], (('{1,2,3}'::int[])[2:3])[2], ('{1,2,3}'::int[])[2:3][1]", "{2,3}|3|{}"},
		{"SELECT (ARRAY[1.5, 2.5])[2], (ARRAY[1.5::float8, 2.5])[1]", "2.5|1.5"},
		{"SELECT (ARRAY[1, 2, 3])[1.5], (ARRAY[1, 2, 3])[2.5::numeric]", "2|3"},
	} {
		if got := rowsOf(t, s, c[0]); len(got) != 1 || got[0] != c[1] {
			t.Errorf("%s: %q, want %q", c[0], got, c[1])
		}
	}
	if got := rowsOf(t, s, "SELECT id FROM ar_s WHERE a[1] = 5 OR g[1][1] IS NULL ORDER BY a[1] DESC NULLS LAST, id"); !slices.Equal(got, []string{"1", "2", "3"}) {
		t.Errorf("WHERE and ORDER BY: %q", got)
	}
	if got := rowsOf(t, s, "SELECT id, t[1] FROM ar_s ORDER BY t[1] NULLS LAST, id"); !slices.Equal(got, []string{"1|x", "2|<null>", "3|<null>"}) {
		t.Errorf("ORDER BY a subscript: %q", got)
	}

	mustParse(t, s, "", "SELECT ($1::int[])[$2], ($1::int[])[$2:$3]")
	if err := s.Bind(context.Background(), "", "", nil, [][]byte{[]byte("{4,5,6}"), []byte("2"), []byte("3")}, nil); err != nil {
		t.Fatal(err)
	}
	if rows, _ := rowsAndTag(t, mustExec(t, s, "")); len(rows) != 1 || rows[0] != "5|{5,6}" {
		t.Errorf("parameters: %q", rows)
	}

	for _, c := range [][2]string{
		{"SELECT (5)[1]", "cannot subscript type integer because it does not support subscripting"},
		{"SELECT (ARRAY[1, 2])['a']", `invalid input syntax for type integer: "a"`},
		{"SELECT (ARRAY[1, 2])[true]", "array subscript must have type integer"},
		{"SELECT (ARRAY[1])[1][1][1][1][1][1][1]", "number of array dimensions (7) exceeds the maximum allowed (6)"},
	} {
		if _, err := run(s, c[0]); err == nil || errOf(t, err).Message != c[1] {
			t.Errorf("%s: %v, want %q", c[0], err, c[1])
		}
	}
}
