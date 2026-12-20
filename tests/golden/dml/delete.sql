-- DELETE: WHERE, USING, subqueries and command tags
CREATE TABLE dml_del_t (a integer, b text);
CREATE TABLE dml_del_u (k integer, v text);
INSERT INTO dml_del_t VALUES (1, 'one'), (2, 'two'), (3, 'three'), (4, 'four'), (5, 'five'), (6, 'six');
INSERT INTO dml_del_u VALUES (2, 'x'), (4, 'y'), (4, 'z');
DELETE FROM dml_del_t WHERE a = 1;
DELETE FROM dml_del_t WHERE a = 999;
SELECT a, b FROM dml_del_t ORDER BY a;
DELETE FROM dml_del_t WHERE a IN (SELECT k FROM dml_del_u WHERE v = 'x');
SELECT a, b FROM dml_del_t ORDER BY a;
-- DELETE ... USING; a target row matched twice is deleted once
DELETE FROM dml_del_t t USING dml_del_u u WHERE u.k = t.a;
SELECT a, b FROM dml_del_t ORDER BY a;
DELETE FROM dml_del_t AS t WHERE EXISTS (SELECT 1 FROM dml_del_u u WHERE u.k + 1 = t.a);
SELECT a, b FROM dml_del_t ORDER BY a;
DELETE FROM dml_del_t WHERE a = (SELECT k FROM dml_del_u WHERE k = 4);
-- inside a transaction block
BEGIN;
DELETE FROM dml_del_t;
SELECT count(*) FROM dml_del_t;
ROLLBACK;
SELECT a, b FROM dml_del_t ORDER BY a;
-- no WHERE
DELETE FROM dml_del_t;
SELECT count(*) FROM dml_del_t;
-- errors
DELETE FROM dml_del_nosuch;
DELETE FROM dml_del_t WHERE nosuch = 1;
DELETE FROM dml_del_t WHERE a = 'x';
DELETE FROM dml_del_t WHERE 1;
-- clean up
DROP TABLE dml_del_t, dml_del_u;
SELECT count(*) FROM pg_class WHERE relname LIKE 'dml_del%';
