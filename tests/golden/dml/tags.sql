-- row counts from INSERT, UPDATE and DELETE command tags (psql's ROW_COUNT)
CREATE TABLE dml_tag_t (a integer PRIMARY KEY, b text);
INSERT INTO dml_tag_t SELECT 1, 'x' WHERE false;
\echo insert none :ROW_COUNT
INSERT INTO dml_tag_t VALUES (1, 'one');
\echo insert one :ROW_COUNT
INSERT INTO dml_tag_t VALUES (2, 'g'), (3, 'g'), (4, 'g'), (5, 'g'), (6, 'g'), (7, 'g'), (8, 'g'), (9, 'g'), (10, 'g');
\echo insert many :ROW_COUNT
UPDATE dml_tag_t SET b = 'none' WHERE a > 100;
\echo update none :ROW_COUNT
UPDATE dml_tag_t SET b = 'one' WHERE a = 1;
\echo update one :ROW_COUNT
UPDATE dml_tag_t SET b = 'even' WHERE a % 2 = 0;
\echo update many :ROW_COUNT
UPDATE dml_tag_t SET b = b WHERE a = 1 RETURNING a;
\echo update returning :ROW_COUNT
DELETE FROM dml_tag_t WHERE a > 100;
\echo delete none :ROW_COUNT
DELETE FROM dml_tag_t WHERE a = 10;
\echo delete one :ROW_COUNT
DELETE FROM dml_tag_t WHERE a > 6 RETURNING a;
\echo delete returning :ROW_COUNT
-- inside a transaction block
BEGIN;
INSERT INTO dml_tag_t VALUES (20, 'tx'), (21, 'tx');
\echo tx insert :ROW_COUNT
UPDATE dml_tag_t SET b = 'tx2' WHERE b = 'tx';
\echo tx update :ROW_COUNT
DELETE FROM dml_tag_t WHERE b = 'tx2';
\echo tx delete :ROW_COUNT
COMMIT;
-- a failed statement aborts the block
BEGIN;
DELETE FROM dml_tag_t WHERE a = 1;
\echo tx delete before :ROW_COUNT
INSERT INTO dml_tag_t VALUES (2, 'dup');
UPDATE dml_tag_t SET b = 'after';
DELETE FROM dml_tag_t;
ROLLBACK;
SELECT count(*) FROM dml_tag_t;
-- clean up
DROP TABLE dml_tag_t;
SELECT count(*) FROM pg_class WHERE relname LIKE 'dml_tag%';
