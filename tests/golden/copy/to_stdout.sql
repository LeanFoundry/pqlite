-- COPY TO STDOUT, text format: values, NULL as \N, escapes of tab, newline, backslash
CREATE TABLE cpo_basic (id int, name text, price float8, ok bool, note text);
INSERT INTO cpo_basic VALUES (1, 'apple', 1.50, true, 'fresh'), (2, 'pear', 2.25, false, NULL), (3, NULL, NULL, NULL, NULL);
COPY cpo_basic TO STDOUT;
-- the COPY n tag, which psql -q hides: n rows, 0 rows
\set QUIET off
COPY cpo_basic TO STDOUT;
COPY (SELECT id FROM cpo_basic WHERE id > 99) TO STDOUT;
\set QUIET on
-- escapes on output: \b \f \n \r \t \v, backslash, the empty string, the text \N
CREATE TABLE cpo_esc (id int, v text);
INSERT INTO cpo_esc VALUES
  (1, E'a\tb'), (2, E'line1\nline2'), (3, E'back\\slash'), (4, E'cr\rhere'), (5, E'\b\f\v'),
  (6, ''), (7, '\N'), (8, NULL), (9, E'\\N'), (10, '  padded  '), (12, E'\\\t\\');
COPY cpo_esc TO STDOUT;
-- multibyte text is written as it is
CREATE TABLE cpo_utf8 (id int, v text);
INSERT INTO cpo_utf8 VALUES (1, 'café'), (2, 'snow ☃ man'), (3, '😀');
COPY cpo_utf8 TO STDOUT;
-- the output text of the column types
CREATE TABLE cpo_types (i int, bi bigint, f float8, b bool, by bytea, ia int[], tx varchar(10), ch char(5));
INSERT INTO cpo_types VALUES
  (-5, 9000000000, 1.5e3, true, '\x4142ff', '{1,2,NULL}', 'short', 'ab'),
  (0, -1, '-Infinity', false, '\x', '{}', '', ''),
  (NULL, NULL, 'NaN', NULL, NULL, NULL, NULL, NULL),
  (7, 8, 0.1, true, 'a\\bc', '{3}', 'ten chars!', '12345');
COPY cpo_types TO STDOUT;
-- a table is written in the order the rows were inserted
CREATE TABLE cpo_order (a int, b text);
INSERT INTO cpo_order VALUES (3, 'c'), (1, 'a'), (2, 'b'), (10, 'j');
COPY cpo_order TO STDOUT;
-- column lists: a subset, another order, a column twice is refused
COPY cpo_basic (name, id) TO STDOUT;
COPY cpo_basic (note) TO STDOUT;
COPY cpo_basic (id, id) TO STDOUT;
COPY cpo_basic (nope) TO STDOUT;
-- a dropped column is skipped by the default column list
CREATE TABLE cpo_drop (a int, gone int, b text);
INSERT INTO cpo_drop VALUES (1, 100, 'one'), (2, 200, 'two');
ALTER TABLE cpo_drop DROP COLUMN gone;
COPY cpo_drop TO STDOUT;
-- quoted identifiers and a schema-qualified table
CREATE SCHEMA cpo_s;
CREATE TABLE cpo_s."Mixed Case" ("Col A" int, "select" text);
INSERT INTO cpo_s."Mixed Case" VALUES (1, 'x'), (2, 'y');
COPY cpo_s."Mixed Case" TO STDOUT;
COPY cpo_s."Mixed Case" ("select") TO STDOUT;
-- COPY (query) TO STDOUT: SELECT, VALUES, WITH, joins, aggregates, TABLE
COPY (SELECT id, name FROM cpo_basic ORDER BY id DESC) TO STDOUT;
COPY (VALUES (1, 'a'), (2, NULL), (3, E'tab\there')) TO STDOUT;
COPY (SELECT id * 10 FROM (SELECT id FROM cpo_basic WHERE id < 3) w ORDER BY 1) TO STDOUT;
COPY (SELECT a.id, b.name FROM cpo_basic a JOIN cpo_basic b ON b.id = a.id + 1 ORDER BY a.id) TO STDOUT;
COPY (SELECT count(*), sum(id), max(name) FROM cpo_basic) TO STDOUT;
COPY (TABLE cpo_order ORDER BY a) TO STDOUT;
COPY (SELECT g, g * g FROM (VALUES (1), (2), (3), (4), (5)) v(g)) TO STDOUT;
COPY (SELECT 1 AS one, 'two' AS two, NULL::int AS three) TO STDOUT;
COPY (SELECT 1 WHERE false) TO STDOUT;
-- COPY (INSERT/UPDATE/DELETE ... RETURNING) TO STDOUT writes the returned rows and applies the change
CREATE TABLE cpo_dml (id int PRIMARY KEY, v text);
\set QUIET off
COPY (INSERT INTO cpo_dml VALUES (1, 'one'), (2, 'two'), (3, 'three') RETURNING id, v) TO STDOUT;
COPY (UPDATE cpo_dml SET v = v || '!' WHERE id <> 2 RETURNING id, v) TO STDOUT;
COPY (DELETE FROM cpo_dml WHERE id = 3 RETURNING *) TO STDOUT;
COPY (INSERT INTO cpo_dml VALUES (9, 'nine') RETURNING id) TO STDOUT;
COPY (UPDATE cpo_dml SET v = 'none' WHERE id = 100 RETURNING id) TO STDOUT;
\set QUIET on
SELECT id, v FROM cpo_dml ORDER BY id;
-- a failing RETURNING statement changes nothing
COPY (INSERT INTO cpo_dml VALUES (1, 'dup') RETURNING id) TO STDOUT;
SELECT id, v FROM cpo_dml ORDER BY id;
-- a query without RETURNING and SELECT INTO are refused
COPY (INSERT INTO cpo_dml VALUES (5, 'five')) TO STDOUT;
COPY (UPDATE cpo_dml SET v = 'x') TO STDOUT;
COPY (DELETE FROM cpo_dml) TO STDOUT;
COPY (SELECT 1 INTO cpo_into) TO STDOUT;
SELECT count(*) FROM cpo_dml;
-- syntax the grammar refuses
COPY (SELECT 1) FROM STDIN;
\.
COPY (SELECT 1) (a) TO STDOUT;
COPY (CREATE TABLE cpo_ddl (a int)) TO STDOUT;
COPY (SELECT 1 TO STDOUT);
-- a query that fails while the rows are written: the rows before it were sent
COPY (SELECT 6 / (3 - g) FROM (VALUES (1), (2), (3), (4), (5)) v(g)) TO STDOUT;
-- missing tables, views and sequences
COPY cpo_nosuch TO STDOUT;
CREATE VIEW cpo_view AS SELECT id, name FROM cpo_basic;
COPY cpo_view TO STDOUT;
COPY (SELECT id, name FROM cpo_view ORDER BY id) TO STDOUT;
CREATE SEQUENCE cpo_seq;
COPY cpo_seq TO STDOUT;
COPY (SELECT last_value, is_called FROM cpo_seq) TO STDOUT;
