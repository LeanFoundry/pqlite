-- COPY FROM STDIN, text format: tab-separated fields, \N is NULL
CREATE TABLE cpi_basic (id int, name text, price float8, ok bool, note text);
COPY cpi_basic FROM STDIN;
1	apple	1.50	t	fresh
2	pear	2.25	f	\N
3	\N	\N	\N	\N
\.
SELECT id, name, price, ok, note FROM cpi_basic ORDER BY id;
-- the COPY n tag, which psql -q hides: n rows, 0 rows
\set QUIET off
COPY cpi_basic FROM STDIN;
4	date	3.00	t	x
5	fig	4.00	f	y
\.
COPY cpi_basic FROM STDIN;
\.
\set QUIET on
SELECT count(*) FROM cpi_basic;
-- backslash escapes in the data: \t \n \r \b \f \v, \\, octal, hex, other characters
CREATE TABLE cpi_esc (id int, v text);
COPY cpi_esc FROM STDIN;
1	a\tb
2	line1\nline2
3	back\\slash
4	\101\x42\103
5	q\zq
6	cr\rhere
7	\b\f\v
8	\N
9	\\N
10	
11	  padded
13	\1\12\123\1234
\.
SELECT id, v IS NULL AS is_null, length(v) AS len FROM cpi_esc ORDER BY id;
-- the same rows written back show the escapes of COPY TO
COPY (SELECT id, v FROM cpi_esc ORDER BY id) TO STDOUT;
-- NULL option: only the exact string is NULL, before the escapes are processed
CREATE TABLE cpi_null (id int, v text);
COPY cpi_null FROM STDIN (NULL 'NA');
1	NA
2	\N
3	
4	NAN
5	\NA
6	na
\.
SELECT id, v, v IS NULL AS is_null FROM cpi_null ORDER BY id;
CREATE TABLE cpi_null2 (id int, v text);
COPY cpi_null2 FROM STDIN (NULL '');
1	
2	x
3	\N
\.
SELECT id, v, v IS NULL AS is_null FROM cpi_null2 ORDER BY id;
-- other types: the text input function of each column type runs on the field
CREATE TABLE cpi_types (i int, bi bigint, f float8, b bool, by bytea, ia int[], tx varchar(10), ch char(5));
COPY cpi_types FROM STDIN;
-5	9000000000	1.5e3	true	\\x4142ff	{1,2,NULL}	short	ab
0	-1	-Infinity	f	\\x	{}		
\N	\N	NaN	\N	\N	\N	\N	\N
7	8	0.1	yes	a\\\\bc	{3}	ten chars!	12345
\.
SELECT i, bi, f, b, by, ia, tx, ch, length(ch) AS chlen FROM cpi_types ORDER BY i NULLS LAST;
-- multibyte text
CREATE TABLE cpi_utf8 (id int, v text);
COPY cpi_utf8 FROM STDIN;
1	café
2	snow ☃ man
3	😀
\.
SELECT id, v, length(v) AS chars, octet_length(v) AS bytes FROM cpi_utf8 ORDER BY id;
-- data lines that look like SQL or psql commands are data
CREATE TABLE cpi_sql (id int, v text);
\set name zzz
COPY cpi_sql FROM STDIN;
1	select 1;
2	-- a comment
3	:name
4	\\q
5	a;b
\.
SELECT id, v FROM cpi_sql ORDER BY id;
-- column lists: a subset, another order, defaults for the columns left out
CREATE TABLE cpi_cols (a int, b text DEFAULT 'dflt', c int DEFAULT 7, d text);
COPY cpi_cols (a) FROM STDIN;
1
2
\.
COPY cpi_cols (c, a) FROM STDIN;
30	3
\N	4
\.
COPY cpi_cols (b, d, a) FROM STDIN;
\N	dd	5
bb	\N	6
\.
COPY cpi_cols FROM STDIN;
7	bee	70	dee
\.
SELECT a, b, c, d FROM cpi_cols ORDER BY a;
-- a dropped column is skipped by the default column list
CREATE TABLE cpi_drop (a int, gone int, b text);
ALTER TABLE cpi_drop DROP COLUMN gone;
COPY cpi_drop FROM STDIN;
1	one
2	two
\.
SELECT a, b FROM cpi_drop ORDER BY a;
-- a serial column: the default fills it unless the column is listed
CREATE TABLE cpi_serial (id serial, v text);
COPY cpi_serial (v) FROM STDIN;
a
b
\.
SELECT id, v FROM cpi_serial ORDER BY id;
-- quoted identifiers and a schema-qualified table
CREATE SCHEMA cpi_s;
CREATE TABLE cpi_s."Mixed Case" ("Col A" int, "select" text);
COPY cpi_s."Mixed Case" ("select", "Col A") FROM STDIN;
x	1
y	2
\.
SELECT "Col A", "select" FROM cpi_s."Mixed Case" ORDER BY 1;
-- rows are added to the rows already there
COPY cpi_s."Mixed Case" FROM STDIN;
3	z
\.
SELECT count(*) FROM cpi_s."Mixed Case";
-- varchar(n) and char(n) are applied to the field
CREATE TABLE cpi_typmod (v varchar(5), c char(3));
COPY cpi_typmod FROM STDIN;
abcde	ab
\N	\N
é	x y
\.
SELECT v, c, length(c) AS clen FROM cpi_typmod ORDER BY length(c) NULLS LAST;
-- a primary key and an index are maintained by the load
CREATE TABLE cpi_pk (id int PRIMARY KEY, grp int, UNIQUE (grp, id));
COPY cpi_pk FROM STDIN;
3	1
1	1
2	2
\.
SELECT id, grp FROM cpi_pk ORDER BY id;
SELECT count(*) FROM cpi_pk WHERE grp = 1;
