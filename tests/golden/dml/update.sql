-- UPDATE: SET forms, WHERE, FROM and command tags
CREATE TABLE dml_upd_t (a integer, b text DEFAULT 'dflt', c bigint);
INSERT INTO dml_upd_t VALUES (1, 'one', 10), (2, 'two', 20), (3, 'three', 30), (4, 'four', 40);
UPDATE dml_upd_t SET c = 11 WHERE a = 1;
UPDATE dml_upd_t SET b = upper(b), c = c + a WHERE a >= 2;
UPDATE dml_upd_t SET (b, c) = ('pair', -1) WHERE a = 4;
UPDATE dml_upd_t SET b = DEFAULT WHERE a = 3;
UPDATE dml_upd_t SET a = a + 100 WHERE a = 999;
SELECT a, b, c FROM dml_upd_t ORDER BY a;
-- the SET list reads old values
UPDATE dml_upd_t SET a = c, c = a WHERE a = 2;
SELECT a, b, c FROM dml_upd_t ORDER BY a;
-- subqueries in WHERE and SET
CREATE TABLE dml_upd_u (k integer, v text);
INSERT INTO dml_upd_u VALUES (1, 'uno'), (3, 'tres'), (3, 'drei');
UPDATE dml_upd_t SET b = 'in u' WHERE a IN (SELECT k FROM dml_upd_u);
UPDATE dml_upd_t SET b = (SELECT v FROM dml_upd_u WHERE k = dml_upd_t.a) WHERE a = 1;
SELECT a, b, c FROM dml_upd_t ORDER BY a;
UPDATE dml_upd_t SET b = (SELECT v FROM dml_upd_u WHERE k = dml_upd_t.a) WHERE a = 3;
-- UPDATE ... FROM
UPDATE dml_upd_t t SET c = t.c * 2 FROM dml_upd_u u WHERE u.k = t.a AND u.v = 'uno';
UPDATE dml_upd_t AS t SET b = u.v || '!' FROM dml_upd_u AS u WHERE u.k = t.a AND u.k = 1;
SELECT a, b, c FROM dml_upd_t ORDER BY a;
-- no WHERE
UPDATE dml_upd_t SET c = 0;
SELECT a, b, c FROM dml_upd_t ORDER BY a;
-- inside a transaction block
BEGIN;
UPDATE dml_upd_t SET b = 'gone';
ROLLBACK;
SELECT count(*) FROM dml_upd_t WHERE b = 'gone';
-- errors
UPDATE dml_upd_t SET nosuch = 1;
UPDATE dml_upd_t SET a = 'x';
UPDATE dml_upd_t SET a = true;
UPDATE dml_upd_t SET a = 1, a = 2;
UPDATE dml_upd_t SET (a, b) = (1);
UPDATE dml_upd_nosuch SET a = 1;
UPDATE dml_upd_t SET c = 1 WHERE nosuch = 1;
-- clean up
DROP TABLE dml_upd_t, dml_upd_u;
SELECT count(*) FROM pg_class WHERE relname LIKE 'dml_upd%';
