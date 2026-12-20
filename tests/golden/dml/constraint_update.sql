-- UPDATE constraint errors, with PostgreSQL's DETAIL
CREATE TABLE dml_cu_t (a integer PRIMARY KEY, b text NOT NULL, c integer CHECK (c > 0), d integer, e integer, UNIQUE (d, e));
INSERT INTO dml_cu_t VALUES (1, 'x', 1, 1, 1), (2, 'y', 2, 1, 2), (3, 'z', 3, NULL, NULL);
UPDATE dml_cu_t SET b = NULL WHERE a = 2;
UPDATE dml_cu_t SET c = c - 2 WHERE a >= 2;
UPDATE dml_cu_t SET a = 1 WHERE a = 2;
UPDATE dml_cu_t SET e = 1 WHERE a = 2;
UPDATE dml_cu_t SET a = a WHERE a = 1;
UPDATE dml_cu_t SET d = 1, e = 1 WHERE a = 3;
UPDATE dml_cu_t SET d = 9, e = NULL;
SELECT a, b, c, d, e FROM dml_cu_t ORDER BY a;
-- a key update that collides with a row it does not update
UPDATE dml_cu_t SET a = a + 1 WHERE a = 2;
UPDATE dml_cu_t SET a = 10 WHERE a > 1;
SELECT a, b, c, d, e FROM dml_cu_t ORDER BY a;
-- a NOT VALID check is checked again by any update of the row
CREATE TABLE dml_cu_n (a integer, b integer);
INSERT INTO dml_cu_n VALUES (1, -1), (2, 2);
ALTER TABLE dml_cu_n ADD CONSTRAINT dml_cu_n_b CHECK (b > 0) NOT VALID;
UPDATE dml_cu_n SET a = a + 10 WHERE a = 2;
UPDATE dml_cu_n SET a = a + 10 WHERE a = 1;
UPDATE dml_cu_n SET b = 5 WHERE a = 1;
SELECT a, b FROM dml_cu_n ORDER BY a;
-- clean up
DROP TABLE dml_cu_t, dml_cu_n;
SELECT count(*) FROM pg_class WHERE relname LIKE 'dml_cu%';
