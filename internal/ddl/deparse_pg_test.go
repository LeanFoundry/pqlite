package ddl

// Generated from the output of PostgreSQL 18.7 (pg_get_constraintdef, pg_get_indexdef and pg_get_expr, plain and pretty) for the
// statements below; the expected text is not edited by hand.

var deparseChecks = []struct{ name, expr, plain, pretty string }{
	{`k01`, `a + b * 2 > 3`, `CHECK (((a + (b * 2)) > 3))`, `CHECK ((a + b * 2) > 3)`},
	{`k02`, `(a + b) * 2 > 3`, `CHECK ((((a + b) * 2) > 3))`, `CHECK (((a + b) * 2) > 3)`},
	{`k03`, `a - (b - 1) > 0 AND a - b - 1 < 5`, `CHECK ((((a - (b - 1)) > 0) AND (((a - b) - 1) < 5)))`, `CHECK ((a - (b - 1)) > 0 AND (a - b - 1) < 5)`},
	{`k04`, `a > 0 OR (b > 0 AND c <> 'x') OR NOT h`, `CHECK (((a > 0) OR ((b > 0) AND (c <> 'x'::text)) OR (NOT h)))`, `CHECK (a > 0 OR b > 0 AND c <> 'x'::text OR NOT h)`},
	{`k05`, `NOT (a > 0 OR b > 0)`, `CHECK ((NOT ((a > 0) OR (b > 0))))`, `CHECK (NOT (a > 0 OR b > 0))`},
	{`k06`, `a IS NOT NULL AND b IS NULL AND (a > 1) IS TRUE AND h IS NOT FALSE AND (a > 2) IS UNKNOWN`, `CHECK (((a IS NOT NULL) AND (b IS NULL) AND ((a > 1) IS TRUE) AND (h IS NOT FALSE) AND ((a > 2) IS UNKNOWN)))`, `CHECK (a IS NOT NULL AND b IS NULL AND (a > 1) IS TRUE AND h IS NOT FALSE AND (a > 2) IS UNKNOWN)`},
	{`k07`, `CASE WHEN a > 0 THEN b ELSE 0 END > 0`, `CHECK ((
CASE
    WHEN (a > 0) THEN b
    ELSE 0
END > 0))`, `CHECK (
CASE
    WHEN a > 0 THEN b
    ELSE 0
END > 0)`},
	{`k08`, `CASE a WHEN 1 THEN 'x' WHEN 2 THEN 'y' END = c`, `CHECK ((
CASE a
    WHEN 1 THEN 'x'::text
    WHEN 2 THEN 'y'::text
    ELSE NULL::text
END = c))`, `CHECK (
CASE a
    WHEN 1 THEN 'x'::text
    WHEN 2 THEN 'y'::text
    ELSE NULL::text
END = c)`},
	{`k09`, `COALESCE(a, b, 0) > 0 AND GREATEST(a, b, 3) < 10 AND LEAST(a, b) > -5`, `CHECK (((COALESCE(a, b, 0) > 0) AND (GREATEST(a, b, 3) < 10) AND (LEAST(a, b) > '-5'::integer)))`, `CHECK (COALESCE(a, b, 0) > 0 AND GREATEST(a, b, 3) < 10 AND LEAST(a, b) > '-5'::integer)`},
	{`k10`, `NULLIF(a, 0) IS NOT NULL`, `CHECK ((NULLIF(a, 0) IS NOT NULL))`, `CHECK (NULLIF(a, 0) IS NOT NULL)`},
	{`k11`, `a IS DISTINCT FROM b AND a IS NOT DISTINCT FROM 3`, `CHECK (((a IS DISTINCT FROM b) AND (NOT (a IS DISTINCT FROM 3))))`, `CHECK (a IS DISTINCT FROM b AND NOT a IS DISTINCT FROM 3)`},
	{`k12`, `a IN (1,2,3) AND b NOT IN (4,5) AND a IN (7, 8)`, `CHECK (((a = ANY (ARRAY[1, 2, 3])) AND (b <> ALL (ARRAY[4, 5])) AND (a = ANY (ARRAY[7, 8]))))`, `CHECK ((a = ANY (ARRAY[1, 2, 3])) AND (b <> ALL (ARRAY[4, 5])) AND (a = ANY (ARRAY[7, 8])))`},
	{`k13`, `c COLLATE "C" > 'a' AND i::text = 'z' AND c || i = 'q'`, `CHECK ((((c COLLATE "C") > 'a'::text) AND ((i)::text = 'z'::text) AND ((c || (i)::text) = 'q'::text)))`, `CHECK ((c COLLATE "C") > 'a'::text AND i::text = 'z'::text AND (c || i::text) = 'q'::text)`},
	{`k14`, `d > 1.5 AND d < 1e10 AND d <> -2.5 AND d <> 'NaN'::numeric AND d > 0`, `CHECK (((d > 1.5) AND (d < '10000000000'::numeric) AND (d <> '-2.5'::numeric) AND (d <> 'NaN'::numeric) AND (d > (0)::numeric)))`, `CHECK (d > 1.5 AND d < '10000000000'::numeric AND d <> '-2.5'::numeric AND d <> 'NaN'::numeric AND d > 0::numeric)`},
	{`k17`, `k > 1.5::float8 AND k <> 0 AND k::int > 2`, `CHECK (((k > (1.5)::double precision) AND (k <> (0)::double precision) AND ((k)::integer > 2)))`, `CHECK (k > 1.5::double precision AND k <> 0::double precision AND k::integer > 2)`},
	{`k18`, `l = 'abc' AND l::text = 'x' AND length(c) > 0 AND upper(c) = 'A'`, `CHECK (((l = 'abc'::bpchar) AND ((l)::text = 'x'::text) AND (length(c) > 0) AND (upper(c) = 'A'::text)))`, `CHECK (l = 'abc'::bpchar AND l::text = 'x'::text AND length(c) > 0 AND upper(c) = 'A'::text)`},
	{`k20a`, `extract(year from e) > 2000`, `CHECK ((EXTRACT(year FROM e) > (2000)::numeric))`, `CHECK (EXTRACT(year FROM e) > 2000::numeric)`},
	{`k20b`, `(e AT TIME ZONE 'UTC') > f`, `CHECK (((e AT TIME ZONE 'UTC'::text) > f))`, `CHECK ((e AT TIME ZONE 'UTC'::text) > f)`},
	{`k21`, `c ~~ 'a%' AND c !~~ 'b%' AND c ~ 'x' AND c IS NOT NULL`, `CHECK (((c ~~ 'a%'::text) AND (c !~~ 'b%'::text) AND (c ~ 'x'::text) AND (c IS NOT NULL)))`, `CHECK (c ~~ 'a%'::text AND c !~~ 'b%'::text AND c ~ 'x'::text AND c IS NOT NULL)`},
	{`k22`, `a::bigint > 5 AND a::smallint < 10 AND (a + 1)::numeric > 1`, `CHECK ((((a)::bigint > 5) AND ((a)::smallint < 10) AND (((a + 1))::numeric > (1)::numeric)))`, `CHECK (a::bigint > 5 AND a::smallint < 10 AND (a + 1)::numeric > 1::numeric)`},
	{`k23`, `n > '12:00' AND n < current_time::time AND e < current_timestamp AND g < current_date`, `CHECK (((n > '12:00:00'::time without time zone) AND (n < (CURRENT_TIME)::time without time zone) AND (e < CURRENT_TIMESTAMP) AND (g < CURRENT_DATE)))`, `CHECK (n > '12:00:00'::time without time zone AND n < CURRENT_TIME::time without time zone AND e < CURRENT_TIMESTAMP AND g < CURRENT_DATE)`},
	{`k24`, `m <> '\x00ff'::bytea AND octet_length(m) > 0`, `CHECK (((m <> '\x00ff'::bytea) AND (octet_length(m) > 0)))`, `CHECK (m <> '\x00ff'::bytea AND octet_length(m) > 0)`},
	{`k25`, `c <> 'it''s' AND c <> E'a\\b' AND c <> ''`, `CHECK (((c <> 'it''s'::text) AND (c <> 'a\b'::text) AND (c <> ''::text)))`, `CHECK (c <> 'it''s'::text AND c <> 'a\b'::text AND c <> ''::text)`},
	{`k26`, `a < 2147483647 AND a > -2147483648 AND b <> 3000000000`, `CHECK (((a < 2147483647) AND (a > '-2147483648'::integer) AND (b <> '3000000000'::bigint)))`, `CHECK (a < 2147483647 AND a > '-2147483648'::integer AND b <> '3000000000'::bigint)`},
	{`k27`, `-a < 5 AND @ b < 3 AND abs(-a) > 0`, `CHECK ((((- a) < 5) AND ((@ b) < 3) AND (abs((- a)) > 0)))`, `CHECK ((- a) < 5 AND (@ b) < 3 AND abs(- a) > 0)`},
	{`k28`, `CASE WHEN a > 0 THEN CASE WHEN b > 0 THEN 1 ELSE 2 END ELSE 3 END > 1`, `CHECK ((
CASE
    WHEN (a > 0) THEN
    CASE
        WHEN (b > 0) THEN 1
        ELSE 2
    END
    ELSE 3
END > 1))`, `CHECK (
CASE
    WHEN a > 0 THEN
    CASE
        WHEN b > 0 THEN 1
        ELSE 2
    END
    ELSE 3
END > 1)`},
	{`k29`, `a > 0 AND CASE WHEN b > 0 THEN true ELSE false END`, `CHECK (((a > 0) AND
CASE
    WHEN (b > 0) THEN true
    ELSE false
END))`, `CHECK (a > 0 AND
CASE
    WHEN b > 0 THEN true
    ELSE false
END)`},
	{`k30`, `a % 3 = 0 AND a / b > 1 AND a * b - 3 > 0 AND 2 + a * b > 0 AND a - b + 1 > 0`, `CHECK ((((a % 3) = 0) AND ((a / b) > 1) AND (((a * b) - 3) > 0) AND ((2 + (a * b)) > 0) AND (((a - b) + 1) > 0)))`, `CHECK ((a % 3) = 0 AND (a / b) > 1 AND (a * b - 3) > 0 AND (2 + a * b) > 0 AND (a - b + 1) > 0)`},
	{`kmi1`, `make_interval(days => a) > interval '0'`, `CHECK ((make_interval(days => a) > '00:00:00'::interval))`, `CHECK (make_interval(days => a) > '00:00:00'::interval)`},
	{`kmi2`, `make_interval(a, 1) > interval '0'`, `CHECK ((make_interval(a, 1) > '00:00:00'::interval))`, `CHECK (make_interval(a, 1) > '00:00:00'::interval)`},
}

var deparseIndexes = []struct{ name, create, plain, pretty string }{
	{`ki1`, `CREATE INDEX ki1 ON k ((a + b))`, `CREATE INDEX ki1 ON public.k USING btree (((a + b)))`, `CREATE INDEX ki1 ON k USING btree ((a + b))`},
	{`ki2`, `CREATE INDEX ki2 ON k (lower(c), (a * 2), (c || 'x'))`, `CREATE INDEX ki2 ON public.k USING btree (lower(c), ((a * 2)), ((c || 'x'::text)))`, `CREATE INDEX ki2 ON k USING btree (lower(c), (a * 2), (c || 'x'::text))`},
	{`ki3`, `CREATE INDEX ki3 ON k ((CASE WHEN a > 0 THEN 1 ELSE 0 END))`, `CREATE INDEX ki3 ON public.k USING btree ((
CASE
    WHEN (a > 0) THEN 1
    ELSE 0
END))`, `CREATE INDEX ki3 ON k USING btree ((
CASE
    WHEN a > 0 THEN 1
    ELSE 0
END))`},
	{`ki4`, `CREATE INDEX ki4 ON k (a) WHERE a > 0 AND b IS NOT NULL OR h`, `CREATE INDEX ki4 ON public.k USING btree (a) WHERE (((a > 0) AND (b IS NOT NULL)) OR h)`, `CREATE INDEX ki4 ON k USING btree (a) WHERE a > 0 AND b IS NOT NULL OR h`},
	{`ki5`, `CREATE INDEX ki5 ON k (c varchar_pattern_ops, i text_pattern_ops, l bpchar_pattern_ops)`, `CREATE INDEX ki5 ON public.k USING btree (c varchar_pattern_ops, i text_pattern_ops, l bpchar_pattern_ops)`, `CREATE INDEX ki5 ON k USING btree (c varchar_pattern_ops, i text_pattern_ops, l bpchar_pattern_ops)`},
	{`ki6`, `CREATE INDEX ki6 ON k (a DESC, b NULLS FIRST, c DESC NULLS FIRST, i ASC NULLS LAST)`, `CREATE INDEX ki6 ON public.k USING btree (a DESC, b NULLS FIRST, c DESC, i)`, `CREATE INDEX ki6 ON k USING btree (a DESC, b NULLS FIRST, c DESC, i)`},
	{`ki7`, `CREATE INDEX ki7 ON k (c COLLATE "C", (c COLLATE "POSIX"), lower(c) COLLATE "C")`, `CREATE INDEX ki7 ON public.k USING btree (c COLLATE "C", c COLLATE "POSIX", lower(c) COLLATE "C")`, `CREATE INDEX ki7 ON k USING btree (c COLLATE "C", c COLLATE "POSIX", lower(c) COLLATE "C")`},
	{`ki8`, `CREATE INDEX ki8 ON k USING hash (a)`, `CREATE INDEX ki8 ON public.k USING hash (a)`, `CREATE INDEX ki8 ON k USING hash (a)`},
	{`ki9`, `CREATE INDEX ki9 ON k ((e AT TIME ZONE 'UTC'), COALESCE(c, 'x'))`, `CREATE INDEX ki9 ON public.k USING btree (((e AT TIME ZONE 'UTC'::text)), COALESCE(c, 'x'::text))`, `CREATE INDEX ki9 ON k USING btree (((e AT TIME ZONE 'UTC'::text)), COALESCE(c, 'x'::text))`},
	{`ki10`, `CREATE INDEX ki10 ON k (a) INCLUDE (b, c)`, `CREATE INDEX ki10 ON public.k USING btree (a) INCLUDE (b, c)`, `CREATE INDEX ki10 ON k USING btree (a) INCLUDE (b, c)`},
	{`ki11`, `CREATE UNIQUE INDEX ki11 ON k (a, b) NULLS NOT DISTINCT`, `CREATE UNIQUE INDEX ki11 ON public.k USING btree (a, b) NULLS NOT DISTINCT`, `CREATE UNIQUE INDEX ki11 ON k USING btree (a, b) NULLS NOT DISTINCT`},
	{`ki12`, `CREATE INDEX ki12 ON k USING hash (c)`, `CREATE INDEX ki12 ON public.k USING hash (c)`, `CREATE INDEX ki12 ON k USING hash (c)`},
	{`ki13`, `CREATE INDEX ki13 ON k (upper(c), (a)) `, `CREATE INDEX ki13 ON public.k USING btree (upper(c), a)`, `CREATE INDEX ki13 ON k USING btree (upper(c), a)`},
}

var deparseDefaults = []struct{ name, column, plain, pretty string }{
	{`a`, `a int DEFAULT 1 + 2`, `(1 + 2)`, `1 + 2`},
	{`b`, `b text DEFAULT 'a' || 'b'`, `('a'::text || 'b'::text)`, `'a'::text || 'b'::text`},
	{`d`, `d numeric(5,2) DEFAULT 1.5`, `1.5`, `1.5`},
	{`e`, `e text DEFAULT lower('X')`, `lower('X'::text)`, `lower('X'::text)`},
	{`f`, `f int DEFAULT -5`, `'-5'::integer`, `'-5'::integer`},
	{`g`, `g int[] DEFAULT '{1,2}'`, `'{1,2}'::integer[]`, `'{1,2}'::integer[]`},
	{`h`, `h bool DEFAULT (NOT true)`, `(NOT true)`, `NOT true`},
	{`i`, `i date DEFAULT current_date`, `CURRENT_DATE`, `CURRENT_DATE`},
	{`j`, `j float8 DEFAULT 1.5e10`, `'15000000000'::numeric`, `'15000000000'::numeric`},
	{`k`, `k char(3) DEFAULT 'ab'`, `'ab'::bpchar`, `'ab'::bpchar`},
	{`l`, `l text DEFAULT CASE WHEN true THEN 'y' ELSE 'n' END`, `
CASE
    WHEN true THEN 'y'::text
    ELSE 'n'::text
END`, `
CASE
    WHEN true THEN 'y'::text
    ELSE 'n'::text
END`},
	{`m`, `m int DEFAULT (3 * 4) + 1`, `((3 * 4) + 1)`, `3 * 4 + 1`},
	{`n`, `n varchar(5) DEFAULT 'abc'`, `'abc'::character varying`, `'abc'::character varying`},
	{`o`, `o int DEFAULT COALESCE(NULL, 4)`, `COALESCE(NULL::integer, 4)`, `COALESCE(NULL::integer, 4)`},
	{`p`, `p bigint DEFAULT 5000000000`, `'5000000000'::bigint`, `'5000000000'::bigint`},
	{`r`, `r text DEFAULT current_user`, `CURRENT_USER`, `CURRENT_USER`},
	{`s`, `s timestamp DEFAULT localtimestamp(3)`, `LOCALTIMESTAMP(3)`, `LOCALTIMESTAMP(3)`},
	{`t`, `t numeric DEFAULT 0`, `0`, `0`},
	{`u`, `u numeric DEFAULT 10.50`, `10.50`, `10.50`},
	{`w`, `w int DEFAULT (1 + 2) * 3`, `((1 + 2) * 3)`, `(1 + 2) * 3`},
	{`y`, `y text DEFAULT ''::text`, `''::text`, `''::text`},
	{`z`, `z oid DEFAULT 5`, `5`, `5`},
	{`mi1`, `mi1 interval DEFAULT make_interval(days => 1)`, `make_interval(days => 1)`, `make_interval(days => 1)`},
	{`mi2`, `mi2 interval DEFAULT make_interval(0,0,0,1)`, `make_interval(0, 0, 0, 1)`, `make_interval(0, 0, 0, 1)`},
	{`mi3`, `mi3 interval DEFAULT make_interval(1, 2)`, `make_interval(1, 2)`, `make_interval(1, 2)`},
	{`mi4`, `mi4 interval DEFAULT make_interval(years => 1, secs => 2.5)`, `make_interval(years => 1, secs => (2.5)::double precision)`, `make_interval(years => 1, secs => 2.5::double precision)`},
	{`mi5`, `mi5 interval DEFAULT make_interval(1, days => 3)`, `make_interval(1, days => 3)`, `make_interval(1, days => 3)`},
	{`mi6`, `mi6 interval DEFAULT make_interval()`, `make_interval()`, `make_interval()`},
	{`mi7`, `mi7 interval DEFAULT make_interval(secs => 1, years => 2)`, `make_interval(secs => (1)::double precision, years => 2)`, `make_interval(secs => 1::double precision, years => 2)`},
}
