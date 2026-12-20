package session

import (
	"strings"
	"testing"
)

// TestUnnestWith: unnest, generate_subscripts and arrays inside WITH items, as the item's own query, in the FROM
// of the main query over an item's array column, and under a data-modifying statement that reads its target.
func TestUnnestWith(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE srf_w (id int, nums int[])")
	mustRun(t, s, "INSERT INTO srf_w VALUES (1, '{10,20}'), (2, '{30}')")
	for _, c := range [][2]string{
		{"WITH c AS (SELECT unnest(ARRAY[1, 2]) AS v) SELECT v FROM c ORDER BY v", "1,2"},
		{"WITH c AS (SELECT unnest(ARRAY[1, 2]) AS v, generate_subscripts(ARRAY['a', 'b', 'c'], 1) AS i) SELECT * FROM c ORDER BY i", "1|1,2|2,<null>|3"},
		{"WITH c AS (SELECT id, nums FROM srf_w) SELECT id, n FROM c, unnest(c.nums) AS n ORDER BY id, n", "1|10,1|20,2|30"},
		{"WITH c AS (SELECT array_agg(id) AS ids FROM srf_w) SELECT i FROM c, unnest(c.ids) AS i ORDER BY i", "1,2"},
		{"WITH c AS (SELECT id, unnest(nums) AS n FROM srf_w) SELECT count(*), sum(n) FROM c", "3|60"},
		{"WITH c AS (SELECT 1 AS k) SELECT (SELECT sum(n) FROM unnest(ARRAY[k, 2]) AS n) FROM c", "3"},
	} {
		if got := strings.Join(rowsOf(t, s, c[0]), ","); got != c[1] {
			t.Errorf("%s: %q, want %q", c[0], got, c[1])
		}
	}
	mustRun(t, s, "WITH x AS (SELECT unnest(nums) AS v FROM srf_w) INSERT INTO srf_w SELECT v, ARRAY[v] FROM x")
	if got := strings.Join(rowsOf(t, s, "SELECT id, nums FROM srf_w ORDER BY id, nums"), ","); got != "1|{10,20},2|{30},10|{10},20|{20},30|{30}" {
		t.Errorf("after the INSERT: %q", got)
	}
	mustRun(t, s, "WITH d AS (DELETE FROM srf_w WHERE id < 10 RETURNING nums) INSERT INTO srf_w SELECT n, ARRAY[n] FROM d, unnest(d.nums) AS n")
	if got := strings.Join(rowsOf(t, s, "SELECT id FROM srf_w ORDER BY id"), ","); got != "10,10,20,20,30,30" {
		t.Errorf("after the DELETE: %q", got)
	}
}
