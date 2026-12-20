-- RETURNING on INSERT, UPDATE and DELETE
CREATE TABLE dml_ret_t (id serial, a integer, b text DEFAULT 'd');
INSERT INTO dml_ret_t (a, b) VALUES (1, 'one') RETURNING *;
INSERT INTO dml_ret_t (a) VALUES (2), (3) RETURNING id, a, b;
INSERT INTO dml_ret_t (a, b) VALUES (4, 'four') RETURNING a * 10 AS ten, upper(b), id > 0 AS has_id;
INSERT INTO dml_ret_t (a, b) SELECT a + 10, b || '+' FROM dml_ret_t WHERE a <= 2 RETURNING id, a, b;
INSERT INTO dml_ret_t (a) SELECT 99 WHERE false RETURNING *;
INSERT INTO dml_ret_t (a) VALUES (5) RETURNING (SELECT count(*) FROM dml_ret_t) AS before_count;
-- UPDATE ... RETURNING
UPDATE dml_ret_t SET b = 'upd' WHERE a = 1 RETURNING id, a, b;
UPDATE dml_ret_t SET a = a + 100 WHERE a BETWEEN 2 AND 4 RETURNING a, b;
UPDATE dml_ret_t SET a = a WHERE false RETURNING *;
CREATE TABLE dml_ret_u (k integer, v text);
INSERT INTO dml_ret_u VALUES (11, 'eleven'), (12, 'twelve'), (12, 'douze');
UPDATE dml_ret_t t SET b = 'from u' FROM dml_ret_u u WHERE u.k = t.a AND u.v <> 'douze' RETURNING t.a, t.b, u.v;
-- DELETE ... RETURNING
DELETE FROM dml_ret_t WHERE a = 5 RETURNING *;
DELETE FROM dml_ret_t t USING dml_ret_u u WHERE u.k = t.a AND u.k = 11 RETURNING t.id, t.a, u.v;
DELETE FROM dml_ret_t WHERE a > 100 RETURNING a, b;
DELETE FROM dml_ret_t WHERE false RETURNING *;
SELECT id, a, b FROM dml_ret_t ORDER BY id;
-- errors
INSERT INTO dml_ret_t (a) VALUES (1) RETURNING nosuch;
UPDATE dml_ret_t SET a = 1 RETURNING sum(a);
DELETE FROM dml_ret_t RETURNING dml_ret_u.k;
-- clean up
DROP TABLE dml_ret_t, dml_ret_u;
SELECT count(*) FROM pg_class WHERE relname LIKE 'dml_ret%';
