package session

import (
	"strings"
	"testing"
)

// TestArrayFuncs: the array functions and the || operators through SQL, over constants and columns.
// A NULL array of array_append and array_prepend takes the element type of the other argument.
func TestArrayFuncs(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE ar_f (id int, a int[], t text[])")
	mustRun(t, s, "INSERT INTO ar_f VALUES (1, '{5,6,7}', '{x,NULL}'), (2, NULL, NULL), (3, '{}', '{}')")
	for _, c := range [][2]string{
		{"SELECT array_append(NULL::int[], 1), array_prepend(1, NULL::int[]), array_append(NULL::text[], 'a'), array_prepend(NULL, NULL::float8[])", "{1}|{1}|{a}|{NULL}"},
		{"SELECT id, array_append(a, id), array_prepend(id, a), a || id, id || a FROM ar_f ORDER BY id", "1|{5,6,7,1}|{1,5,6,7}|{5,6,7,1}|{1,5,6,7}\n2|{2}|{2}|{2}|{2}\n3|{3}|{3}|{3}|{3}"},
		{"SELECT id, array_append(a, id), array_prepend(id, a), a || id, id || a FROM ar_f WHERE id > 1 ORDER BY id", "2|{2}|{2}|{2}|{2}\n3|{3}|{3}|{3}|{3}"},
		{"SELECT array_length(a, 1), cardinality(a), array_ndims(a), array_dims(a), array_lower(a, 1), array_upper(a, 1) FROM ar_f WHERE id = 1", "3|3|1|[1:3]|1|3"},
		{"SELECT array_length(a, 1), cardinality(a), array_ndims(a) FROM ar_f WHERE id = 3", "<null>|0|<null>"},
		{"SELECT array_length(a, 1), cardinality(a) FROM ar_f WHERE id = 2", "<null>|<null>"},
		{"SELECT array_position(a, 6), array_positions(a, 5), array_remove(a, 6), array_to_string(a, '-') FROM ar_f WHERE id = 1", "2|{1}|{5,7}|5-6-7"},
		{"SELECT array_to_string(t, ',', '?'), array_to_string(t, ','), array_position(t, NULL) FROM ar_f WHERE id = 1", "x,?|x|2"},
		{"SELECT string_to_array('a:b', ':') || t FROM ar_f WHERE id = 1", "{a,b,x,NULL}"},
		{"SELECT id FROM ar_f WHERE a @> '{6}' OR a && '{9}' OR '{1}' <@ a ORDER BY id", "1"},
		{"SELECT id FROM ar_f WHERE a <@ '{5,6,7,8}' ORDER BY id", "1\n3"},
		{"SELECT '{1}'::int[] || '{2,3}', array_cat(NULL::int[], NULL), array_append('{}'::text[], NULL)", "{1,2,3}|<null>|{NULL}"},
		{"SELECT array_append(ARRAY[1, 2]::smallint[], 3::smallint)::text, array_prepend(1.5::float8, ARRAY[2.5::float8])::text", "{1,2,3}|{1.5,2.5}"},
	} {
		got := rowsOf(t, s, c[0])
		if strings.Join(got, "\n") != c[1] {
			t.Errorf("%s: %q, want %q", c[0], got, c[1])
		}
	}
	for _, c := range [][2]string{
		{"SELECT array_append('{{1,2}}'::int[], 3)", "argument must be empty or one-dimensional array"},
		{"SELECT array_position('{{1,2}}'::int[], 1)", "searching for elements in multidimensional arrays is not supported"},
		{"SELECT array_position(ARRAY[1, 2], 1, NULL)", "initial position must not be null"},
		{"SELECT array_length(5, 1)", "function array_length(integer, integer) does not exist"},
	} {
		if _, err := run(s, c[0]); err == nil || errOf(t, err).Message != c[1] {
			t.Errorf("%s: %v, want %q", c[0], err, c[1])
		}
	}
}
