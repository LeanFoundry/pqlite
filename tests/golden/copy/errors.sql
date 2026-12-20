-- COPY FROM STDIN errors: the message, DETAIL and the CONTEXT line (table, line, column, text)
-- a failed COPY leaves no row of its own, whatever the failing row's position
CREATE TABLE cpe_t (a int, b int, c text);
INSERT INTO cpe_t VALUES (0, 0, 'before');
-- conversion error: the CONTEXT names the column and shows the field
COPY cpe_t FROM STDIN;
1	1	ok
2	abc	bad
3	3	ok
\.
SELECT a, b, c FROM cpe_t ORDER BY a;
-- the first line, the last column, an empty field, out-of-range values
COPY cpe_t FROM STDIN;
x	1	first line
\.
COPY cpe_t FROM STDIN;
1	2	ok
3	4x	last
\.
COPY cpe_t FROM STDIN;
1		empty int
\.
COPY cpe_t FROM STDIN;
1	2147483648	too big
\.
COPY cpe_t FROM STDIN;
1	1.5	not an integer
\.
COPY cpe_t FROM STDIN;
9	2	fine
10	 	one blank
\.
SELECT a, b, c FROM cpe_t ORDER BY a;
-- other types: boolean, varchar(n), bytea, arrays
CREATE TABLE cpe_types (v varchar(5), b bool, by bytea, ia int[]);
COPY cpe_types FROM STDIN;
ab	maybe	\\x41	{1}
\.
COPY cpe_types FROM STDIN;
abcdef	t	\\x41	{1}
\.
COPY cpe_types FROM STDIN;
ab	t	\\xZZ	{1}
\.
COPY cpe_types FROM STDIN;
ab	t	\\x41	{1,x}
\.
SELECT count(*) FROM cpe_types;
-- null input into a NOT NULL column: the whole line is shown
CREATE TABLE cpe_nn (a int, b int NOT NULL, c text);
COPY cpe_nn FROM STDIN;
1	1	ok
2	\N	null in b
\.
SELECT count(*) FROM cpe_nn;
-- missing data and extra data, SQLSTATE 22P04, with the line as CONTEXT
CREATE TABLE cpe_cols (a int, b int, c int);
COPY cpe_cols FROM STDIN;
1	2	3
4	5
\.
COPY cpe_cols FROM STDIN;
1	2	3
4
\.
COPY cpe_cols FROM STDIN;
1	2	3
\.
COPY cpe_cols FROM STDIN;
1	2	3	4
\.
COPY cpe_cols FROM STDIN;
1	2	3	
\.
COPY cpe_cols (a, b) FROM STDIN;
1	2	3
\.
COPY cpe_cols (a, b) FROM STDIN;
1
\.
COPY cpe_cols FROM STDIN;
1	2	3

\.
SELECT count(*) FROM cpe_cols;
-- one column: an empty line is an empty field, a tab is one field too many
CREATE TABLE cpe_one (v int);
COPY cpe_one FROM STDIN;
1

\.
COPY cpe_one FROM STDIN;
1	2
\.
-- a check constraint: the CONTEXT shows the line, not the column
CREATE TABLE cpe_chk (a int CHECK (a > 0), t text);
COPY cpe_chk FROM STDIN;
1	ok
-5	bad
\.
SELECT count(*) FROM cpe_chk;
-- a unique violation: the CONTEXT has the line number only
CREATE TABLE cpe_uq (id int PRIMARY KEY, t text, u int UNIQUE);
INSERT INTO cpe_uq VALUES (1, 'existing', 100);
COPY cpe_uq FROM STDIN;
2	new	200
1	same id	300
\.
COPY cpe_uq FROM STDIN;
2	new	200
3	same u	200
\.
COPY cpe_uq FROM STDIN;
5	five	500
6	six	600
5	five again	700
\.
SELECT id, t, u FROM cpe_uq ORDER BY id;
CREATE TABLE cpe_uq2 (a int, b text, PRIMARY KEY (a, b));
COPY cpe_uq2 FROM STDIN;
1	x
1	y
1	x
\.
-- a foreign key violation has no CONTEXT line (PostgreSQL checks it after the last row)
CREATE TABLE cpe_parent (id int PRIMARY KEY);
INSERT INTO cpe_parent VALUES (1), (2);
CREATE TABLE cpe_child (id int, pid int REFERENCES cpe_parent);
COPY cpe_child FROM STDIN;
1	1
2	2
3	9
\.
SELECT count(*) FROM cpe_child;
-- the CONTEXT clips the text it shows to 100 bytes and ends with ...
CREATE TABLE cpe_long (a int, t text);
COPY cpe_long FROM STDIN;
xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx	x
\.
CREATE TABLE cpe_long2 (a int CHECK (a > 0), t text);
COPY cpe_long2 FROM STDIN;
-1	xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx
\.
CREATE TABLE cpe_long3 (a int, t text);
COPY cpe_long3 FROM STDIN;
xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxéééé	x
\.
COPY cpe_long3 FROM STDIN;
xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx	x
\.
COPY cpe_long3 FROM STDIN;
xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx	x
\.
-- the column value in the CONTEXT is shown after the escapes are processed
COPY cpe_long3 FROM STDIN;
a\tb\\c	x
\.
-- a backslash in the field: the CONTEXT shows the value after de-escaping
CREATE TABLE cpe_ctx (a int, b int);
COPY cpe_ctx FROM STDIN;
1	2
3\\4	5
\.
-- end-of-copy marker: \. followed by something
CREATE TABLE cpe_eod (v text);
COPY cpe_eod FROM STDIN;
one
\.x
two
\.
-- a literal carriage return in the data
COPY cpe_eod FROM STDIN;
one
two
\.
SELECT count(*) FROM cpe_eod;
-- errors before the data is read: the relation and the column list (no data lines follow)
COPY cpe_nosuch FROM STDIN;
\.
COPY cpe_t (nope) FROM STDIN;
\.
COPY cpe_t (a, a) FROM STDIN;
\.
COPY cpe_t () FROM STDIN;
\.
COPY cpe_t FROM;
COPY FROM STDIN;
\.
-- views and sequences are not targets
CREATE VIEW cpe_view AS SELECT a, b FROM cpe_t;
COPY cpe_view FROM STDIN;
\.
COPY cpe_view TO STDOUT;
CREATE SEQUENCE cpe_seq;
COPY cpe_seq FROM STDIN;
\.
COPY cpe_seq TO STDOUT;
-- a quoted table name is shown without quotes in the CONTEXT, without the schema
CREATE SCHEMA cpe_s;
CREATE TABLE cpe_s."Mixed Case" (a int);
COPY cpe_s."Mixed Case" FROM STDIN;
x
\.
-- the session is usable after each error
SELECT 'still here' AS state;
