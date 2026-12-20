-- LANGUAGE sql scalar functions, CREATE OR REPLACE, DROP FUNCTION (WP6 Part 1)
CREATE FUNCTION add2(a int, b int) RETURNS int LANGUAGE sql AS 'select a + b';
SELECT add2(3, 4);
SELECT add2(10, NULL);

-- $1 notation and IMMUTABLE STRICT
CREATE FUNCTION add_pos(int, int) RETURNS int LANGUAGE sql IMMUTABLE STRICT AS 'select $1 + $2';
SELECT add_pos(5, 6);
SELECT add_pos(5, NULL);
SELECT add_pos(NULL, 6);

-- RETURNS uuid with gen_random_uuid()
CREATE FUNCTION make_uid() RETURNS uuid LANGUAGE sql AS 'select gen_random_uuid()';
SELECT pg_typeof(make_uid());

-- Body reading a table
CREATE TABLE sqlfunc_t (id int PRIMARY KEY, name text);
INSERT INTO sqlfunc_t VALUES (1, 'alice'), (2, 'bob');
CREATE FUNCTION lookup_name(k int) RETURNS text LANGUAGE sql STABLE AS 'select name from sqlfunc_t where id = k';
SELECT lookup_name(1), lookup_name(2), lookup_name(99);

-- Argument name vs column name (column wins silently in LANGUAGE sql)
CREATE FUNCTION col_wins(name text) RETURNS text LANGUAGE sql STABLE AS 'select name from sqlfunc_t where id = 1';
SELECT col_wins('ignored');

-- Body with INSERT ... RETURNING (multiple statements, volatile)
CREATE FUNCTION add_row(i int, n text) RETURNS text LANGUAGE sql AS 'insert into sqlfunc_t values (i, n) returning name';
SELECT add_row(3, 'carol');
SELECT id, name FROM sqlfunc_t ORDER BY id;

-- Multi-statement SQL body (returns last statement's first row, first col)
CREATE FUNCTION add_and_count(i int, n text) RETURNS bigint LANGUAGE sql AS 'insert into sqlfunc_t values (i, n); select count(*) from sqlfunc_t';
SELECT add_and_count(4, 'dave');

-- RETURNS void
CREATE FUNCTION touch_row(i int, n text) RETURNS void LANGUAGE sql AS 'update sqlfunc_t set name = n where id = i';
SELECT touch_row(4, 'david');
SELECT id, name FROM sqlfunc_t WHERE id = 4;

-- Overloads
CREATE FUNCTION ov(a int) RETURNS text LANGUAGE sql AS $$select 'int:' || a::text$$;
CREATE FUNCTION ov(a text) RETURNS text LANGUAGE sql AS $$select 'text:' || a$$;
SELECT ov(42), ov('hi');

-- Duplicate function (42723)
CREATE FUNCTION add2(a int, b int) RETURNS int LANGUAGE sql AS 'select a - b';

-- CREATE OR REPLACE changing body
CREATE OR REPLACE FUNCTION add2(a int, b int) RETURNS int LANGUAGE sql AS 'select a * b';
SELECT add2(3, 4);

-- CREATE OR REPLACE changing return type (42P13)
CREATE OR REPLACE FUNCTION add2(a int, b int) RETURNS text LANGUAGE sql AS 'select (a + b)::text';

-- Catalog inspection
SELECT proname, prolang, prosrc, provolatile, proisstrict FROM pg_proc WHERE proname IN ('add2', 'add_pos') ORDER BY proname;

-- Validator catches missing table at CREATE (42P01)
CREATE FUNCTION bad_tbl() RETURNS int LANGUAGE sql AS 'select x from no_such_table_wp6';

-- check_function_bodies = off skips validation at CREATE, fails at call
SET check_function_bodies = off;
CREATE FUNCTION deferred_bad() RETURNS int LANGUAGE sql AS 'select x from no_such_table_wp6';
RESET check_function_bodies;
SELECT deferred_bad();

-- Runtime error with CONTEXT line (inlined and non-inlined)
CREATE FUNCTION div0(a int) RETURNS int LANGUAGE sql AS 'select 10 / a';
SELECT div0(2);
SELECT div0(0);
CREATE FUNCTION div0_stmt(a int) RETURNS int LANGUAGE sql AS 'select 1; select 10 / a';
SELECT div0_stmt(0);

-- SET search_path on function
CREATE SCHEMA sqlfunc_s;
CREATE TABLE sqlfunc_s.cfg (v text);
INSERT INTO sqlfunc_s.cfg VALUES ('from_s');
CREATE FUNCTION read_cfg() RETURNS text LANGUAGE sql SET search_path = sqlfunc_s AS 'select v from cfg limit 1';
SELECT read_cfg();

-- DROP FUNCTION: with args, without args, ambiguous (42725), missing (42883), IF EXISTS
DROP FUNCTION ov;
DROP FUNCTION ov(int);
DROP FUNCTION ov;
DROP FUNCTION no_such_fn();
DROP FUNCTION IF EXISTS no_such_fn();
DROP FUNCTION add2(int, int);
DROP FUNCTION add_pos(int, int);
DROP FUNCTION make_uid();
DROP FUNCTION lookup_name(int);
DROP FUNCTION col_wins(text);
DROP FUNCTION add_row(int, text);
DROP FUNCTION add_and_count(int, text);
DROP FUNCTION touch_row(int, text);
DROP FUNCTION deferred_bad();
DROP FUNCTION div0(int);
DROP FUNCTION div0_stmt(int);
DROP FUNCTION read_cfg();
DROP TABLE sqlfunc_t;
DROP SCHEMA sqlfunc_s CASCADE;
