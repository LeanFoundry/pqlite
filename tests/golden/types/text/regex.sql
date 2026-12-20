-- The regular-expression and ILIKE operators on text and on name.
SELECT 'abc' ~ 'b' AS m, 'abc' ~ '^b' AS anchored, 'abc' !~ '^b' AS not_m, 'ABC' ~* '^abc$' AS icase, 'ABC' !~* '^abc$' AS not_icase;
SELECT 'abc'::name ~ 'b' AS m, 'abc'::name ~ '^b' AS anchored, 'abc'::name !~ '^b' AS not_m, 'ABC'::name ~* '^abc$' AS icase, 'ABC'::name !~* '^abc$' AS not_icase;
SELECT E'a\nb' ~ 'a.b' AS dot_newline, E'a\nb'::name ~ 'a.b' AS name_dot_newline;
SELECT 'ABC' ILIKE 'a%' AS i, 'ABC' NOT ILIKE 'a%' AS ni, 'ABC'::name ILIKE 'a_c' AS name_i, 'ABC'::name NOT ILIKE 'a_c' AS name_ni, 'ABC' LIKE 'a%' AS plain;
SELECT NULL::name ~ 'a' AS n1, 'a'::name ~ NULL AS n2, NULL::name !~* 'a' AS n3, NULL::name ILIKE 'a' AS n4;
-- The queries of psql's \d patterns and \du.
CREATE TABLE regex_t1 (a int);
CREATE TABLE regex_t2 (a int);
CREATE TABLE other_t (a int);
SELECT c.relname FROM pg_catalog.pg_class c WHERE c.relname OPERATOR(pg_catalog.~) '^(regex_t1)$' COLLATE pg_catalog.default AND pg_catalog.pg_table_is_visible(c.oid) ORDER BY 1;
SELECT c.relname FROM pg_catalog.pg_class c WHERE c.relname OPERATOR(pg_catalog.~) '^(regex_.*)$' COLLATE pg_catalog.default AND c.relkind = 'r' ORDER BY 1;
SELECT c.relname FROM pg_catalog.pg_class c WHERE c.relname ~* '^REGEX_T' AND c.relkind = 'r' ORDER BY 1;
SELECT c.relname FROM pg_catalog.pg_class c WHERE c.relname !~ '^(pg_|sql_|regex_)' AND c.relkind = 'r' ORDER BY 1;
SELECT c.relname FROM pg_catalog.pg_class c WHERE c.relname ILIKE 'REGEX\_T%' AND c.relkind = 'r' ORDER BY 1;
SELECT n.nspname FROM pg_catalog.pg_namespace n WHERE n.nspname !~ '^pg_' AND n.nspname <> 'information_schema' ORDER BY 1;
DROP TABLE regex_t1, regex_t2, other_t;
