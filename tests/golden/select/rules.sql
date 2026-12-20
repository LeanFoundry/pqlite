-- One statement per translation rule (plan section 7): results that SQLite alone would get wrong
-- rule 1: functions SQLite lacks or computes differently run as PostgreSQL's
SELECT upper('straße'), lower('ÀB'), length('ñ'), substr('hello', 2, 3), 7 / 2 AS int_div, -7 % 3 AS int_mod;
-- rule 2: types are kept without casts: integer, float and text results print as PostgreSQL's
SELECT 1 AS i, '1'::float8 AS f, '1e20'::float8 AS big, '0.1'::float8 + '0.2'::float8 AS sum, 'Infinity'::float8 AS inf, '1'::text AS t;
SELECT 2147483647::int8 + 1 AS widened, 32767::int2 AS small, 'NaN'::float8 AS nan;
-- rule 3: user names never reach SQLite: odd identifiers work
SELECT "select", "a b", "Mixed" FROM (VALUES (1, 2, 3)) v("select", "a b", "Mixed");
SELECT x."order" FROM (VALUES ('o')) x("order");
-- rule 4: NULLs sort as PostgreSQL's: last ascending, first descending
SELECT n FROM (VALUES (2), (NULL), (1)) v(n) ORDER BY n;
SELECT n FROM (VALUES (2), (NULL), (1)) v(n) ORDER BY n DESC;
-- rule 5: a stable function gives one value per statement; a volatile one still runs per row
SELECT count(DISTINCT current_setting('application_name')) FROM (VALUES (1), (2), (3)) v(n);
SELECT count(*) FROM (VALUES (1), (2), (3)) v(n) WHERE random() < 2;
-- comparisons: text compares bytewise in the C collation, bpchar ignores trailing spaces
SELECT 'a' < 'B' AS lt, 'a'::char(3) = 'a  '::char(3) AS padded, 'ab'::char(4) || 'c' AS cat;
SELECT DISTINCT c FROM (VALUES ('x'::char(3)), ('x  '::char(3))) v(c);
-- folding: CASE arms PostgreSQL never evaluates raise no error
SELECT CASE WHEN n > 0 THEN 10 / n ELSE 0 END FROM (VALUES (0), (5)) v(n) ORDER BY 1;
-- range checks: int4 and int2 arithmetic overflows as in PostgreSQL
SELECT 2147483647 + 1;
SELECT (-32768)::int2 * -1::int2;
SELECT abs(-2147483648);
-- boolean and NULL logic
SELECT NULL::bool AND false AS f, NULL::bool OR true AS t, NOT NULL::bool AS n, true IS TRUE AS tt, NULL IS UNKNOWN AS u;
-- concatenation with non-text values
SELECT 'a' || 1 || true || NULL::text AS n, 'v' || 2 AS v, concat('a', 1, NULL, true) AS c;
-- pg_typeof and output of special floats
SELECT pg_typeof(1), pg_typeof('1'::float8), pg_typeof('x'::text), '-0'::float8 AS negzero, '1e-320'::float8 AS sub;
