-- INSERT constraint errors: NOT NULL, CHECK, UNIQUE, with PostgreSQL's DETAIL
CREATE TABLE dml_ci_t (a integer PRIMARY KEY, b text NOT NULL, c integer CHECK (c > 0), d text);
INSERT INTO dml_ci_t VALUES (1, 'x', 1, 'one');
INSERT INTO dml_ci_t VALUES (2, NULL, 1, 'two');
INSERT INTO dml_ci_t (b) VALUES ('y');
INSERT INTO dml_ci_t VALUES (3, 'z', 0, NULL);
INSERT INTO dml_ci_t VALUES (4, 'z', NULL, NULL);
INSERT INTO dml_ci_t VALUES (1, 'dup', 1, NULL);
INSERT INTO dml_ci_t VALUES (NULL, NULL, 0, NULL);
INSERT INTO dml_ci_t VALUES (5, 'w', 0, 'zero'), (1, 'w', 1, NULL);
INSERT INTO dml_ci_t VALUES (6, 'v', 1, NULL), (7, 'v', 1, NULL), (6, 'v', 1, NULL);
SELECT a, b, c, d FROM dml_ci_t ORDER BY a;
-- CHECK constraints are tested in name order
CREATE TABLE dml_ci_k (a integer, CONSTRAINT zz CHECK (a < 10), CONSTRAINT aa CHECK (a > 20));
INSERT INTO dml_ci_k VALUES (15);
INSERT INTO dml_ci_k VALUES (5);
INSERT INTO dml_ci_k VALUES (NULL);
-- unique keys: composite, NULLS NOT DISTINCT, char(n), partial index
CREATE TABLE dml_ci_u (a integer, b integer, c char(4), d integer, UNIQUE (a, b), UNIQUE NULLS NOT DISTINCT (d));
CREATE UNIQUE INDEX dml_ci_u_c ON dml_ci_u (c);
CREATE UNIQUE INDEX dml_ci_u_p ON dml_ci_u (b) WHERE a > 100;
INSERT INTO dml_ci_u VALUES (1, 1, 'a', NULL);
INSERT INTO dml_ci_u VALUES (1, 1, 'b', 1);
INSERT INTO dml_ci_u VALUES (1, NULL, 'c', 2), (1, NULL, 'd', 3);
INSERT INTO dml_ci_u VALUES (2, 2, 'e', NULL);
INSERT INTO dml_ci_u VALUES (3, 3, 'a  ', 4);
INSERT INTO dml_ci_u VALUES (101, 7, 'f', 5), (102, 7, 'g', 6);
INSERT INTO dml_ci_u VALUES (5, 7, 'h', 7);
SELECT a, b, c, d FROM dml_ci_u ORDER BY a, b;
-- the failing row's DETAIL clips long values
CREATE TABLE dml_ci_l (a text, b integer NOT NULL);
INSERT INTO dml_ci_l VALUES (repeat('x', 70), NULL);
INSERT INTO dml_ci_l VALUES (repeat('é', 40), NULL);
-- dropped columns are left out of the failing row
CREATE TABLE dml_ci_dr (a integer, gone text, b integer CHECK (b > 0));
ALTER TABLE dml_ci_dr DROP COLUMN gone;
INSERT INTO dml_ci_dr VALUES (1, -1);
-- an INSERT ... SELECT that fails inserts nothing
INSERT INTO dml_ci_t SELECT a + 10, b, c - 1, d FROM dml_ci_t;
SELECT count(*) FROM dml_ci_t;
-- serial ids after a failed statement follow PostgreSQL
CREATE TABLE dml_ci_s (id serial PRIMARY KEY, n integer CHECK (n > 0));
INSERT INTO dml_ci_s (n) VALUES (1), (2), (-3);
SELECT currval('dml_ci_s_id_seq');
INSERT INTO dml_ci_s (n) VALUES (4);
SELECT id, n FROM dml_ci_s ORDER BY id;
INSERT INTO dml_ci_s (id, n) VALUES (4, 5);
-- in a transaction block the error aborts the block
BEGIN;
INSERT INTO dml_ci_s (n) VALUES (6);
INSERT INTO dml_ci_s (n) VALUES (0);
INSERT INTO dml_ci_s (n) VALUES (7);
ROLLBACK;
SELECT id, n FROM dml_ci_s ORDER BY id;
-- clean up
DROP TABLE dml_ci_t, dml_ci_k, dml_ci_u, dml_ci_l, dml_ci_dr, dml_ci_s;
SELECT count(*) FROM pg_class WHERE relname LIKE 'dml_ci%';
