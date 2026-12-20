package session

import (
	"context"
	"fmt"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// TestDistinctAggregate: DISTINCT inside the aggregates that pqlite runs in Go (string_agg, sum, avg, bool_and and
// the interval ones), which sorts the rows by the distinct list and skips a row whose keys are those of the row
// before it. The expected values were recorded from PostgreSQL 18.7 (the reviewer's scripts of WP3.2 M). A query
// whose result depends on which of several equal values in different forms the sort keeps is not here: sum(DISTINCT n)
// over 1.0, 1.00 and 1.000, or sum(DISTINCT v) over '1 mon' and '30 days' (docs/differences.md).
func TestDistinctAggregate(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE dd (g int, x text, d text, i int, b bool)")
	mustRun(t, s, `INSERT INTO dd VALUES (1,'b',',',1,true), (1,'a',',',2,false), (1,'b',';',1,true), (1,NULL,',',NULL,NULL),
		(1,'a',',',2,true), (2,'c',',',5,true), (2,'c',',',5,true)`)
	mustRun(t, s, "CREATE TABLE de (i int, m numeric(10,2), v interval, s text)")
	mustRun(t, s, "INSERT INTO de VALUES (1, 1.5, 'infinity', 'x'), (2, 1.50, 'infinity', 'x'), (3, 2, '-infinity', 'y'), (4, NULL, '1 day', NULL)")
	for _, c := range []struct{ sql, want string }{
		// one key, then two keys (the delimiter varies), with the NULL value skipped
		{"SELECT g, string_agg(DISTINCT x, ',') FROM dd GROUP BY g ORDER BY g", "[[1 a,b] [2 c]]"},
		{"SELECT g, string_agg(DISTINCT x, ',' ORDER BY x DESC) FROM dd GROUP BY g ORDER BY g", "[[1 b,a] [2 c]]"},
		{"SELECT g, string_agg(DISTINCT x, d) FROM dd GROUP BY g ORDER BY g", "[[1 a,b;b] [2 c]]"},
		{"SELECT g, string_agg(DISTINCT x, d ORDER BY x DESC NULLS FIRST) FROM dd GROUP BY g ORDER BY g", "[[1 b;b,a] [2 c]]"},
		{"SELECT string_agg(DISTINCT x, NULL), string_agg(DISTINCT x, d) FROM (VALUES ('a', NULL), ('a', NULL), ('b', ','), (NULL, ','), ('b', NULL)) t(x, d)", "[[ab a,bb]]"},
		{"SELECT string_agg(DISTINCT upper(x), ',') FROM dd", "[[A,B,C]]"},
		{"SELECT string_agg(DISTINCT x || '', '' ORDER BY x || '') FROM dd", "[[abc]]"},
		{"SELECT string_agg(DISTINCT x COLLATE \"C\", ',') FROM dd", "[[a,b,c]]"},
		{"SELECT string_agg(DISTINCT 'k', ',') FROM dd", "[[k]]"},
		// integers, booleans, NULL keys
		{"SELECT g, sum(DISTINCT i), avg(DISTINCT i), count(DISTINCT i) FROM dd GROUP BY g ORDER BY g", "[[1 3 1.5000000000000000 2] [2 5 5.0000000000000000 1]]"},
		{"SELECT sum(DISTINCT i::int2), sum(DISTINCT i::int8) FROM dd", "[[8 8]]"},
		{"SELECT sum(DISTINCT 1) FROM dd", "[[1]]"},
		{"SELECT g, bool_and(DISTINCT b), bool_or(DISTINCT b) FROM dd GROUP BY g ORDER BY g", "[[1 f t] [2 t t]]"},
		{"SELECT sum(DISTINCT i) FROM dd WHERE false", "[[]]"},
		{"SELECT g, sum(DISTINCT i) FILTER (WHERE x = 'a'), string_agg(DISTINCT x, ',') FILTER (WHERE i > 1) FROM dd GROUP BY g ORDER BY g", "[[1 2 a] [2  c]]"},
		{"SELECT sum(DISTINCT i ORDER BY i), sum(i ORDER BY i), sum(DISTINCT i) FROM de", "[[10 10 10]]"},
		{"SELECT max(DISTINCT s), min(DISTINCT s), count(DISTINCT v) FROM de", "[[y x 3]]"},
		// HAVING and a correlated sub-select
		{"SELECT string_agg(DISTINCT x, ',') FROM dd HAVING sum(DISTINCT i) > 1", "[[a,b,c]]"},
		{"SELECT g FROM dd GROUP BY g HAVING sum(DISTINCT i) = 3 ORDER BY 1", "[[1]]"},
		{"SELECT g, (SELECT string_agg(DISTINCT y.x, ',') FROM dd y WHERE y.g = dd.g) FROM dd GROUP BY g ORDER BY g", "[[1 a,b] [2 c]]"},
		// numeric of one scale, and intervals, with the infinities
		{"SELECT sum(DISTINCT m), avg(DISTINCT m) FROM de", "[[3.50 1.7500000000000000]]"},
		{"SELECT sum(DISTINCT v) FROM de WHERE i < 3", "[[infinity]]"},
		{"SELECT sum(DISTINCT v ORDER BY v DESC) FROM de WHERE i <> 3", "[[infinity]]"},
		// 1 day, 24 hours and 86400 seconds are one value: 1 day is kept
		{"SELECT sum(DISTINCT v), avg(DISTINCT v) FROM (VALUES ('1 day'::interval), ('24 hours'), ('86400 seconds'), ('2 days')) t(v)", "[[3 days 1 day 12:00:00]]"},
	} {
		if got := fmt.Sprint(mustRun(t, s, c.sql).sets[0].rows); got != c.want {
			t.Errorf("%s:\n got %s\nwant %s", c.sql, got, c.want)
		}
	}

	_, err := run(s, "SELECT avg(DISTINCT v) FROM de")
	wantErr(t, err, pgerr.DatetimeFieldOverflow, "interval out of range")
	_, err = run(s, "SELECT string_agg(DISTINCT x, ',' ORDER BY d) FROM dd")
	wantErr(t, err, pgerr.InvalidColumnReference, "in an aggregate with DISTINCT, ORDER BY expressions must appear in argument list")
	// a key that is evaluated twice, once to sort and once to pass on
	_, err = run(s, "SELECT string_agg(DISTINCT x || random()::text, ',') FROM dd")
	wantErr(t, err, pgerr.FeatureNotSupported, "DISTINCT in aggregate function string_agg over a volatile expression or a bpchar is not supported in pqlite yet")

	// A parameter as the delimiter, and inside a key.
	ctx := context.Background()
	for _, c := range []struct{ sql, param, want string }{
		{"SELECT string_agg(DISTINCT s, $1) FROM de", ",", "x,y"},
		{"SELECT string_agg(DISTINCT s || $1, ',') FROM de", "!", "x!,y!"},
	} {
		mustParse(t, s, "", c.sql, 25)
		if err := s.Bind(ctx, "", "", nil, [][]byte{[]byte(c.param)}, nil); err != nil {
			t.Fatal(err)
		}
		if rows, _ := rowsAndTag(t, mustExec(t, s, "")); len(rows) != 1 || rows[0] != c.want {
			t.Errorf("%s with %q: %q, want %q", c.sql, c.param, rows, c.want)
		}
		mustSync(t, s)
	}
}
