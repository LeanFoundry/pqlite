package session

import (
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// TestGenerateSeries: generate_series of int4, int8, numeric, timestamp, timestamptz (session zone and given zone)
// and date in FROM and in the select list, as PostgreSQL 18.7 gives them (golden select/srf_generate_series).
func TestGenerateSeries(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "SET timezone = 'America/Los_Angeles'")
	mustRun(t, s, "CREATE TABLE gs_n (n int)")
	mustRun(t, s, "INSERT INTO gs_n VALUES (1), (3), (0), (NULL)")
	for _, c := range [][2]string{
		{"SELECT * FROM generate_series(1, 5)", "1,2,3,4,5"},
		{"SELECT * FROM generate_series(1, 10, 3)", "1,4,7,10"},
		{"SELECT * FROM generate_series(10, 1, -3)", "10,7,4,1"},
		{"SELECT * FROM generate_series(1, 10, -1)", ""},
		{"SELECT * FROM generate_series(5, 1)", ""},
		{"SELECT * FROM generate_series(1, NULL)", ""},
		{"SELECT * FROM generate_series(1, 3, NULL)", ""},
		{"SELECT g, pg_typeof(g) FROM generate_series(1, 2) g", "1|integer,2|integer"},
		{"SELECT g, pg_typeof(g) FROM generate_series(1::int8, 2) g", "1|bigint,2|bigint"},
		{"SELECT g FROM generate_series(2147483645, 2147483647) g", "2147483645,2147483646,2147483647"},
		{"SELECT g FROM generate_series(2147483646, 2147483647, 2) g", "2147483646"},
		{"SELECT g FROM generate_series(-2147483646, -2147483648, -2) g", "-2147483646,-2147483648"},
		{"SELECT g FROM generate_series(9223372036854775805, 9223372036854775807) g", "9223372036854775805,9223372036854775806,9223372036854775807"},
		{"SELECT g FROM generate_series(9223372036854775806::int8, 9223372036854775807::int8, 5) g", "9223372036854775806"},
		{"SELECT g FROM generate_series(-9223372036854775807::int8, -9223372036854775807::int8 - 1, -5) g", "-9223372036854775807"},
		{"SELECT g, pg_typeof(g) FROM generate_series(1.5, 3) g", "1.5|numeric,2.5|numeric"},
		{"SELECT * FROM generate_series(0.0::numeric, 4.0::numeric)", "0.0,1.0,2.0,3.0,4.0"},
		{"SELECT * FROM generate_series(0.1::numeric, 4.0::numeric, 1.3::numeric)", "0.1,1.4,2.7,4.0"},
		{"SELECT * FROM generate_series(4.0::numeric, -1.5::numeric, -2.2::numeric)", "4.0,1.8,-0.4"},
		{"SELECT * FROM generate_series(4.0::numeric, -1.5::numeric, 2.2::numeric)", ""},
		{"SELECT * FROM generate_series(1::numeric, NULL::numeric)", ""},
		{"SELECT * FROM generate_series('2020-01-01 00:00'::timestamp, '2020-01-02 03:00'::timestamp, '10 hours')",
			"2020-01-01 00:00:00,2020-01-01 10:00:00,2020-01-01 20:00:00"},
		{"SELECT * FROM generate_series('2020-01-31'::timestamp, '2020-06-01'::timestamp, '1 month')",
			"2020-01-31 00:00:00,2020-02-29 00:00:00,2020-03-29 00:00:00,2020-04-29 00:00:00,2020-05-29 00:00:00"},
		{"SELECT * FROM generate_series('2020-03-01'::timestamp, '2020-02-01'::timestamp, '1 week')", ""},
		{"SELECT g, pg_typeof(g) FROM generate_series('2020-01-01'::timestamp, '2020-01-01'::timestamp, '1 day') g",
			"2020-01-01 00:00:00|timestamp without time zone"},
		{"SELECT * FROM generate_series('2020-01-01'::timestamp, NULL, '1 day'::interval)", ""},
		{"SELECT generate_series('2020-01-01'::timestamp, 'infinity'::timestamp, '1 month') LIMIT 3",
			"2020-01-01 00:00:00,2020-02-01 00:00:00,2020-03-01 00:00:00"},
		{"SELECT * FROM generate_series('2020-03-07'::timestamptz, '2020-03-10'::timestamptz, '1 day')",
			"2020-03-07 00:00:00-08,2020-03-08 00:00:00-08,2020-03-09 00:00:00-07,2020-03-10 00:00:00-07"},
		{"SELECT * FROM generate_series('2020-03-07'::timestamptz, '2020-03-10'::timestamptz, '24 hours')",
			"2020-03-07 00:00:00-08,2020-03-08 00:00:00-08,2020-03-09 01:00:00-07"},
		{"SELECT * FROM generate_series('2020-03-07'::timestamptz, '2020-03-10'::timestamptz, '1 day', 'UTC')",
			"2020-03-07 00:00:00-08,2020-03-08 00:00:00-08,2020-03-09 01:00:00-07"},
		{"SELECT g, pg_typeof(g) FROM generate_series('2020-03-07'::timestamptz, '2020-03-07'::timestamptz, '1 day') g",
			"2020-03-07 00:00:00-08|timestamp with time zone"},
		{"SELECT g::date FROM generate_series('2020-02-27'::date, '2020-03-02'::date, '1 day') g",
			"2020-02-27,2020-02-28,2020-02-29,2020-03-01,2020-03-02"},
		{"SELECT * FROM generate_series('2020-02-27'::date, '2020-02-27'::date + 2, '1 day')",
			"2020-02-27 00:00:00-08,2020-02-28 00:00:00-08,2020-02-29 00:00:00-08"},
		{"SELECT * FROM generate_series(1, 3) WITH ORDINALITY", "1|1,2|2,3|3"},
		{"SELECT * FROM generate_series(5, 7) WITH ORDINALITY AS t(v, n)", "5|1,6|2,7|3"},
		{"SELECT * FROM ROWS FROM (generate_series(1, 3), generate_series(10, 15)) AS r(a, b)",
			"1|10,2|11,3|12,<null>|13,<null>|14,<null>|15"},
		{"SELECT * FROM ROWS FROM (generate_series(1, 3), generate_series(10, 15, 2), generate_series(0.5, 1.5)) WITH ORDINALITY AS r(a, b, c, n)",
			"1|10|0.5|1,2|12|1.5|2,3|14|<null>|3"},
		{"SELECT * FROM ROWS FROM (generate_series(1, 2), unnest(ARRAY['x','y','z'])) AS r(a, b)", "1|x,2|y,<null>|z"},
		{"SELECT * FROM generate_series(1, 2) a, generate_series(1, 3) b ORDER BY a, b", "1|1,1|2,1|3,2|1,2|2,2|3"},
		{"SELECT n, g FROM gs_n, generate_series(1, n) g ORDER BY n, g", "1|1,3|1,3|2,3|3"},
		{"SELECT n, g FROM gs_n LEFT JOIN LATERAL generate_series(1, n) g ON true ORDER BY n, g", "0|<null>,1|1,3|1,3|2,3|3,<null>|<null>"},
		{"SELECT n, g FROM gs_n JOIN generate_series(1, 3) g ON g <= n ORDER BY n, g", "1|1,3|1,3|2,3|3"},
		{"SELECT g FROM generate_series(1, 5) g ORDER BY g DESC LIMIT 2 OFFSET 1", "4,3"},
		{"SELECT count(*), sum(g), min(g), max(g) FROM generate_series(1, 100000) g", "100000|5000050000|1|100000"},
		{"SELECT g FROM generate_series(1, 1000000000) g LIMIT 3", "1,2,3"},
		{"SELECT (SELECT count(*) FROM generate_series(1, x)) FROM generate_series(1, 4) x", "1,2,3,4"},
		{"SELECT x FROM generate_series(1, 5) x WHERE x IN (SELECT * FROM generate_series(2, 3))", "2,3"},
		{"SELECT generate_series(1, 3)", "1,2,3"},
		{"SELECT generate_series(1, 3) AS g, generate_series(1, 2) AS h", "1|1,2|2,3|<null>"},
		{"SELECT generate_series(1, 2), generate_series(1, 4), 'x'", "1|1|x,2|2|x,<null>|3|x,<null>|4|x"},
		{"SELECT generate_series(1, 0)", ""},
		{"SELECT generate_series(1, 2) + 10, generate_series(1, 2) * generate_series(3, 4)", "11|3,12|8"},
		{"SELECT generate_series(0.5, 2), generate_series('2020-01-01'::timestamp, '2020-01-02'::timestamp, '1 day')",
			"0.5|2020-01-01 00:00:00,1.5|2020-01-02 00:00:00"},
		{"SELECT n, generate_series(1, n) FROM gs_n WHERE n IS NOT NULL", "1|1,3|1,3|2,3|3"},
		{"SELECT generate_series(1, 5) ORDER BY 1 DESC", "5,4,3,2,1"},
		{"SELECT generate_series(1, 1000000000) LIMIT 2", "1,2"},
		{"SELECT unnest(ARRAY[1, 2]), generate_series(1, 3)", "1|1,2|2,<null>|3"},
		{"WITH s AS (SELECT generate_series(1, 3) g) SELECT * FROM s", "1,2,3"},
		{"SELECT generate_series(1, 3) FROM generate_series(1, 2)", "1,2,3,1,2,3"},
	} {
		if got := strings.Join(rowsOf(t, s, c[0]), ","); got != c[1] {
			t.Errorf("%s: %q, want %q", c[0], got, c[1])
		}
	}
	mustRun(t, s, "CREATE TABLE gs_t (a int, b int8, c numeric, d timestamp)")
	mustRun(t, s, "INSERT INTO gs_t SELECT g, g * 10, g / 4.0, '2020-01-01'::timestamp + g * interval '1 day' FROM generate_series(1, 2) g")
	mustRun(t, s, "INSERT INTO gs_t (a) SELECT generate_series(10, 11)")
	if got := strings.Join(rowsOf(t, s, "SELECT * FROM gs_t ORDER BY a"), ","); got != "1|10|0.25000000000000000000|2020-01-02 00:00:00,2|20|0.50000000000000000000|2020-01-03 00:00:00,10|<null>|<null>|<null>,11|<null>|<null>|<null>" {
		t.Errorf("rows from generate_series: %q", got)
	}
}

// TestGenerateSeriesErrors: the errors of the first call and the places where a set-returning function is refused.
func TestGenerateSeriesErrors(t *testing.T) {
	s := open(t, nil)
	for _, c := range []struct{ sql, code, msg string }{
		{"SELECT * FROM generate_series(1, 5, 0)", pgerr.InvalidParameterValue, "step size cannot equal zero"},
		{"SELECT * FROM generate_series(1::int8, 5, 0)", pgerr.InvalidParameterValue, "step size cannot equal zero"},
		{"SELECT generate_series(1, 5, 0)", pgerr.InvalidParameterValue, "step size cannot equal zero"},
		{"SELECT * FROM generate_series(1::numeric, 2::numeric, 0::numeric)", pgerr.InvalidParameterValue, "step size cannot equal zero"},
		{"SELECT * FROM generate_series('NaN'::numeric, 2::numeric)", pgerr.InvalidParameterValue, "start value cannot be NaN"},
		{"SELECT * FROM generate_series(1::numeric, 'NaN'::numeric)", pgerr.InvalidParameterValue, "stop value cannot be NaN"},
		{"SELECT * FROM generate_series(1::numeric, 2::numeric, 'NaN'::numeric)", pgerr.InvalidParameterValue, "step size cannot be NaN"},
		{"SELECT * FROM generate_series('Infinity'::numeric, 2::numeric)", pgerr.InvalidParameterValue, "start value cannot be infinity"},
		{"SELECT * FROM generate_series(1::numeric, '-Infinity'::numeric)", pgerr.InvalidParameterValue, "stop value cannot be infinity"},
		{"SELECT * FROM generate_series(1::numeric, 2::numeric, 'Infinity'::numeric)", pgerr.InvalidParameterValue, "step size cannot be infinity"},
		{"SELECT * FROM generate_series('2020-01-01'::timestamp, '2020-01-02'::timestamp, '0 hour')", pgerr.InvalidParameterValue, "step size cannot equal zero"},
		{"SELECT * FROM generate_series('2020-01-01'::timestamp, '2020-01-02'::timestamp, 'infinity')", pgerr.InvalidParameterValue, "step size cannot be infinite"},
		{"SELECT * FROM generate_series('2020-01-01'::timestamptz, '2020-01-02'::timestamptz, '-infinity')", pgerr.InvalidParameterValue, "step size cannot be infinite"},
		{"SELECT * FROM generate_series('2020-01-01'::timestamptz, '2020-01-02'::timestamptz, '1 day', 'nowhere')", pgerr.InvalidParameterValue, `time zone "nowhere" not recognized`},
		{"SELECT generate_series(1) ", pgerr.UndefinedFunction, "function generate_series(integer) does not exist"},
		{"SELECT * FROM generate_series(1, 'x')", pgerr.InvalidTextRepresentation, `invalid input syntax for type integer: "x"`},
		{"SELECT generate_series(1, 3) WHERE generate_series(1, 3) > 1", pgerr.FeatureNotSupported, "set-returning functions are not allowed in WHERE"},
	} {
		_, err := run(s, c.sql)
		if err == nil {
			t.Errorf("%s: no error, want %s %q", c.sql, c.code, c.msg)
			continue
		}
		if pe := errOf(t, err); pe.Code != c.code || pe.Message != c.msg {
			t.Errorf("%s: %s %q, want %s %q", c.sql, pe.Code, pe.Message, c.code, c.msg)
		}
	}
}
