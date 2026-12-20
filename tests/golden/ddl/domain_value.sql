-- the value of a domain in an aggregate, a window function and a table expression, the type of a column of CREATE TABLE AS
CREATE DOMAIN dv_pos AS integer CHECK (VALUE > 0);
CREATE DOMAIN dv_nn AS integer NOT NULL;
CREATE TABLE dv_t (a integer);
INSERT INTO dv_t VALUES (1), (2), (3);
SELECT count(*)::dv_pos FROM dv_t;
SELECT sum(a)::dv_pos, count(*)::dv_nn FROM dv_t;
SELECT (row_number() OVER ())::dv_pos FROM dv_t;
SELECT (sum(a) - 10)::dv_pos FROM dv_t;
SELECT (sum(a) FILTER (WHERE a > 5))::dv_nn FROM dv_t;
-- table expressions
CREATE TABLE dv_c (a integer, CHECK (a::dv_pos > 0));
INSERT INTO dv_c VALUES (1);
INSERT INTO dv_c VALUES (-1);
CREATE TABLE dv_g (a integer, b integer GENERATED ALWAYS AS (a::dv_pos) STORED);
INSERT INTO dv_g (a) VALUES (2);
INSERT INTO dv_g (a) VALUES (0);
SELECT * FROM dv_g;
CREATE INDEX dv_i ON dv_g ((a::dv_pos));
INSERT INTO dv_g (a) VALUES (-3);
-- the columns of a query keep the domain
CREATE TABLE dv_ctas AS SELECT a::dv_pos AS a FROM dv_t;
SELECT attname, atttypid::regtype FROM pg_attribute WHERE attrelid = 'dv_ctas'::regclass AND attnum > 0;
INSERT INTO dv_ctas VALUES (-1);
SELECT a::dv_nn AS a INTO dv_into FROM dv_t;
SELECT attname, atttypid::regtype FROM pg_attribute WHERE attrelid = 'dv_into'::regclass AND attnum > 0;
INSERT INTO dv_into VALUES (NULL);
-- a variable of a NOT NULL domain keeps the NULL of a column of that domain, and refuses that of an integer
CREATE TABLE dv_n (b dv_nn);
DO $$
DECLARE v dv_nn := 1;
BEGIN
  v := (SELECT b FROM dv_n WHERE false);
  RAISE NOTICE 'v=%', v;
END $$;
DO $$
DECLARE v dv_nn := 1;
BEGIN
  v := (SELECT a FROM dv_t WHERE false);
END $$;
-- the CONTEXT of the error of a domain in an assignment
DO $$
DECLARE v dv_pos := 1;
BEGIN
  v := -1;
END $$;
DO $$
DECLARE v dv_pos := 1;
BEGIN
  v := (SELECT -1);
END $$;
DROP TABLE dv_t, dv_c, dv_g, dv_ctas, dv_into, dv_n;
DROP DOMAIN dv_pos, dv_nn;
