-- foreign keys under INSERT, UPDATE and DELETE
CREATE TABLE dml_fk_p (a integer PRIMARY KEY, b integer, c integer, UNIQUE (b, c));
CREATE TABLE dml_fk_c (x integer REFERENCES dml_fk_p, y integer, z integer, FOREIGN KEY (y, z) REFERENCES dml_fk_p (b, c));
INSERT INTO dml_fk_p VALUES (1, 10, 100), (2, 20, 200), (3, 30, 300);
INSERT INTO dml_fk_c VALUES (1, 10, 100), (NULL, NULL, NULL), (2, NULL, 999);
INSERT INTO dml_fk_c VALUES (9, NULL, NULL);
INSERT INTO dml_fk_c VALUES (1, 10, 999);
-- one row violating two foreign keys
INSERT INTO dml_fk_c VALUES (9, 10, 999);
INSERT INTO dml_fk_c VALUES (1, NULL, NULL), (8, NULL, NULL);
UPDATE dml_fk_c SET x = 7 WHERE x = 1;
UPDATE dml_fk_c SET y = 20, z = 200 WHERE x = 1;
SELECT x, y, z FROM dml_fk_c ORDER BY x NULLS FIRST, y;
-- the parent side: NO ACTION and RESTRICT
DELETE FROM dml_fk_p WHERE a = 1;
UPDATE dml_fk_p SET a = 5 WHERE a = 2;
DELETE FROM dml_fk_p WHERE a = 3;
UPDATE dml_fk_p SET b = 21 WHERE a = 2;
CREATE TABLE dml_fk_r (a integer PRIMARY KEY);
CREATE TABLE dml_fk_rc (a integer REFERENCES dml_fk_r ON DELETE RESTRICT ON UPDATE RESTRICT);
INSERT INTO dml_fk_r VALUES (1), (2);
INSERT INTO dml_fk_rc VALUES (1);
DELETE FROM dml_fk_r WHERE a = 1;
UPDATE dml_fk_r SET a = 3 WHERE a = 1;
DELETE FROM dml_fk_r WHERE a = 2;
-- actions: CASCADE and SET NULL
CREATE TABLE dml_fk_a (a integer PRIMARY KEY);
CREATE TABLE dml_fk_ac (a integer REFERENCES dml_fk_a ON DELETE CASCADE ON UPDATE CASCADE, n text);
CREATE TABLE dml_fk_an (a integer REFERENCES dml_fk_a ON DELETE SET NULL, n text);
INSERT INTO dml_fk_a VALUES (1), (2), (3);
INSERT INTO dml_fk_ac VALUES (1, 'c1'), (2, 'c2'), (2, 'c2b');
INSERT INTO dml_fk_an VALUES (1, 'n1'), (3, 'n3');
UPDATE dml_fk_a SET a = 20 WHERE a = 2;
DELETE FROM dml_fk_a WHERE a = 1;
SELECT a, n FROM dml_fk_ac ORDER BY n;
SELECT a, n FROM dml_fk_an ORDER BY n;
-- a self-reference satisfied within one statement
CREATE TABLE dml_fk_s (id integer PRIMARY KEY, parent integer REFERENCES dml_fk_s);
INSERT INTO dml_fk_s VALUES (2, 1), (1, NULL);
INSERT INTO dml_fk_s VALUES (3, 4);
-- one row breaking the parent side and the child side
UPDATE dml_fk_s SET id = 50, parent = 99 WHERE id = 1;
-- a row whose own key is unchanged loses its parent
UPDATE dml_fk_s SET id = id + 10;
DELETE FROM dml_fk_s;
SELECT count(*) FROM dml_fk_s;
-- deferred: checked at COMMIT
CREATE TABLE dml_fk_d (a integer REFERENCES dml_fk_p DEFERRABLE INITIALLY DEFERRED);
BEGIN;
INSERT INTO dml_fk_d VALUES (42);
INSERT INTO dml_fk_p (a) VALUES (42);
COMMIT;
BEGIN;
INSERT INTO dml_fk_d VALUES (43);
COMMIT;
SELECT a FROM dml_fk_d ORDER BY a;
-- clean up
DROP TABLE dml_fk_c, dml_fk_d, dml_fk_p, dml_fk_rc, dml_fk_r, dml_fk_ac, dml_fk_an, dml_fk_a, dml_fk_s;
SELECT count(*) FROM pg_class WHERE relname LIKE 'dml_fk%';
