-- COPY options in text format: DELIMITER, NULL, HEADER, ENCODING, FREEZE; legacy syntax; option errors
CREATE TABLE cpx_t (a int, b text, c text);
INSERT INTO cpx_t VALUES (1, 'x', NULL), (2, 'a|b,c', ''), (3, E'tab\t', 'z');
-- DELIMITER and NULL on output: the delimiter inside a value is prefixed with a backslash
COPY cpx_t TO STDOUT (DELIMITER '|');
COPY cpx_t TO STDOUT (DELIMITER ',');
COPY cpx_t TO STDOUT (DELIMITER ' ');
COPY cpx_t TO STDOUT (DELIMITER ':', NULL '<null>');
COPY cpx_t TO STDOUT (NULL 'NULL');
COPY cpx_t TO STDOUT (NULL '');
COPY cpx_t TO STDOUT (FORMAT text, DELIMITER E'\t', NULL E'\\N');
COPY cpx_t TO STDOUT (FORMAT 'text');
COPY cpx_t TO STDOUT (ENCODING 'UTF8');
COPY cpx_t TO STDOUT (ENCODING 'utf8');
-- HEADER on output: the column names, escaped, for a table, a column list and a query
COPY cpx_t TO STDOUT (HEADER);
COPY cpx_t TO STDOUT (HEADER true);
COPY cpx_t TO STDOUT (HEADER on);
COPY cpx_t TO STDOUT (HEADER 1);
COPY cpx_t TO STDOUT (HEADER 'true');
COPY cpx_t TO STDOUT (HEADER false);
COPY cpx_t TO STDOUT (HEADER off);
COPY cpx_t TO STDOUT (HEADER 0);
COPY cpx_t (c, a) TO STDOUT (HEADER, DELIMITER ',');
COPY (SELECT a AS first, b AS "Second Col", a + 1, 'x' FROM cpx_t ORDER BY a) TO STDOUT (HEADER);
CREATE TABLE cpx_hdr ("tab	col" int, "back\slash" int);
INSERT INTO cpx_hdr VALUES (1, 2);
COPY cpx_hdr TO STDOUT (HEADER);
COPY (SELECT 1 WHERE false) TO STDOUT (HEADER);
-- legacy syntax: WITH, DELIMITER [AS], NULL [AS], USING DELIMITERS
COPY cpx_t TO STDOUT WITH DELIMITER ',';
COPY cpx_t TO STDOUT DELIMITER AS '|';
COPY cpx_t TO STDOUT WITH NULL AS 'nil';
COPY cpx_t TO STDOUT WITH NULL 'nil' DELIMITER ';';
COPY cpx_t TO STDOUT USING DELIMITERS ':';
COPY cpx_t TO STDOUT WITH (DELIMITER '|', NULL 'nil', HEADER);
COPY cpx_t TO STDOUT WITH (FORMAT text, HEADER false);
COPY cpx_t TO STDOUT WITH (HEADER true, DELIMITER ',', NULL '~', ENCODING 'UTF8');
-- options on input: DELIMITER and NULL
CREATE TABLE cpx_in (a int, b text, c text);
COPY cpx_in FROM STDIN (DELIMITER '|');
1|x|y
2|a\|b|\N
3|has	tab|z
\.
COPY cpx_in FROM STDIN (DELIMITER ',', NULL 'NULL');
4,NULL,\N
5,,
\.
COPY cpx_in FROM STDIN WITH DELIMITER ';' NULL AS '-';
6;-;-
7;x;y
\.
COPY cpx_in FROM STDIN USING DELIMITERS ':';
8:x:y
\.
COPY cpx_in FROM STDIN WITH (FORMAT text, DELIMITER ' ');
9 nine ten
\.
COPY cpx_in FROM STDIN (ENCODING 'UTF8');
10	é	☃
\.
SELECT a, b, c, b IS NULL AS b_null, c IS NULL AS c_null FROM cpx_in ORDER BY a;
-- HEADER on input: true skips the first line, false and the default do not
CREATE TABLE cpx_h (a int, b text);
COPY cpx_h FROM STDIN (HEADER);
a	b
1	one
\.
COPY cpx_h FROM STDIN (HEADER true);
anything	not checked
2	two
\.
COPY cpx_h FROM STDIN (HEADER on, DELIMITER ',');
a,b
3,three
\.
COPY cpx_h FROM STDIN (HEADER false);
4	four
\.
COPY cpx_h FROM STDIN (HEADER true);
\.
COPY cpx_h FROM STDIN (HEADER true);
only the header line
\.
SELECT a, b FROM cpx_h ORDER BY a;
-- HEADER match: the header line must have the column names, in column list order
COPY cpx_h FROM STDIN (HEADER match);
a	b
5	five
\.
COPY cpx_h (b, a) FROM STDIN (HEADER match);
b	a
six	6
\.
COPY cpx_h FROM STDIN (HEADER match, DELIMITER '|');
a|b
7|seven
\.
SELECT a, b FROM cpx_h WHERE a > 4 ORDER BY a;
COPY cpx_h FROM STDIN (HEADER match);
a	c
8	eight
\.
COPY cpx_h FROM STDIN (HEADER match);
b	a
8	eight
\.
COPY cpx_h FROM STDIN (HEADER match);
a
8	eight
\.
COPY cpx_h FROM STDIN (HEADER match);
a	b	c
8	eight
\.
COPY cpx_h FROM STDIN (HEADER match);
A	B
8	eight
\.
COPY cpx_h FROM STDIN (HEADER match);
\.
SELECT count(*) FROM cpx_h;
-- FREEZE is accepted for a table created in the same transaction
BEGIN;
CREATE TABLE cpx_frz (a int, b text);
COPY cpx_frz FROM STDIN (FREEZE);
1	one
2	two
\.
COPY cpx_frz FROM STDIN;
3	three
\.
COMMIT;
SELECT a, b FROM cpx_frz ORDER BY a;
-- option errors: unknown option and format, bad values, conflicts
COPY cpx_t TO STDOUT (foo);
COPY cpx_t TO STDOUT (foo 'bar');
COPY cpx_t TO STDOUT (FORMAT foo);
COPY cpx_t TO STDOUT (FORMAT);
COPY cpx_t TO STDOUT (FORMAT 7);
COPY cpx_t FROM STDIN (FORMAT foo);
\.
COPY cpx_t TO STDOUT (DELIMITER);
COPY cpx_t TO STDOUT (DELIMITER 'ab');
COPY cpx_t TO STDOUT (DELIMITER '');
COPY cpx_t TO STDOUT (DELIMITER 'é');
COPY cpx_t TO STDOUT (DELIMITER E'\n');
COPY cpx_t TO STDOUT (DELIMITER E'\r');
COPY cpx_t TO STDOUT (DELIMITER '\');
COPY cpx_t TO STDOUT (DELIMITER '.');
COPY cpx_t TO STDOUT (DELIMITER 'a');
COPY cpx_t TO STDOUT (DELIMITER '7');
COPY cpx_t TO STDOUT (NULL E'a\nb');
COPY cpx_t TO STDOUT (NULL E'a\rb');
COPY cpx_t TO STDOUT (DELIMITER '|', NULL 'a|b');
COPY cpx_t TO STDOUT (DELIMITER ',', NULL ',');
COPY cpx_t TO STDOUT (HEADER 'foo');
COPY cpx_t TO STDOUT (HEADER 2);
COPY cpx_t TO STDOUT (HEADER match);
COPY cpx_t TO STDOUT (HEADER 'match');
COPY cpx_t TO STDOUT (ENCODING 'nosuch');
COPY cpx_t TO STDOUT (ENCODING 7);
COPY cpx_t TO STDOUT (ENCODING);
COPY cpx_t TO STDOUT (FREEZE);
COPY cpx_t TO STDOUT (FREEZE false);
COPY cpx_t FROM STDIN (FREEZE foo);
\.
-- options only CSV mode has are errors in text mode
COPY cpx_t TO STDOUT (QUOTE '"');
COPY cpx_t TO STDOUT (ESCAPE '\');
COPY cpx_t TO STDOUT (FORCE_QUOTE (a));
COPY cpx_t TO STDOUT (FORCE_QUOTE *);
COPY cpx_t FROM STDIN (FORCE_NOT_NULL (a));
\.
COPY cpx_t FROM STDIN (FORCE_NULL (a));
\.
-- conflicting and redundant options
COPY cpx_t TO STDOUT (FORMAT text, FORMAT text);
COPY cpx_t TO STDOUT (HEADER, HEADER false);
COPY cpx_t TO STDOUT (DELIMITER '|', DELIMITER ',');
COPY cpx_t TO STDOUT (NULL 'a', NULL 'b');
COPY cpx_t TO STDOUT (ENCODING 'UTF8', ENCODING 'UTF8');
COPY cpx_t TO STDOUT WITH DELIMITER ',' DELIMITER ';';
COPY cpx_t TO STDOUT (DELIMITER ',') DELIMITER ';';
COPY cpx_t TO STDOUT WITH (DELIMITER ',') WITH (NULL 'x');
-- syntax errors in the option list
COPY cpx_t TO STDOUT ();
COPY cpx_t TO STDOUT (DELIMITER ',',,);
COPY cpx_t TO STDOUT (HEADER true false);
COPY cpx_t TO STDOUT WITH HEADER;
COPY cpx_t TO STDOUT (DELIMITER '|' NULL 'x');
-- the session is usable after each error
SELECT 'still here' AS state;
