-- temp tables in transactions: rollback, savepoints, aborted blocks
\c
BEGIN;
CREATE TEMP TABLE tmp_t1 (id int);
INSERT INTO tmp_t1 VALUES (1);
ROLLBACK;
SELECT * FROM tmp_t1;
SELECT pg_my_temp_schema() = 0 AS no_temp_schema;
-- ROLLBACK TO removes a table created after the savepoint, COMMIT keeps one created later
BEGIN;
SAVEPOINT s1;
CREATE TEMP TABLE tmp_t2 (id int);
INSERT INTO tmp_t2 VALUES (1);
SELECT count(*) FROM tmp_t2;
ROLLBACK TO s1;
SELECT count(*) FROM pg_class WHERE relname = 'tmp_t2';
SAVEPOINT s2;
SELECT * FROM tmp_t2;
ROLLBACK TO s2;
CREATE TEMP TABLE tmp_t3 (id int);
INSERT INTO tmp_t3 VALUES (3);
COMMIT;
SELECT * FROM tmp_t3;
SELECT count(*) FROM pg_class WHERE relname = 'tmp_t2';
-- rows survive a rolled-back DROP
CREATE TEMP TABLE tmp_t4 (id int);
INSERT INTO tmp_t4 VALUES (1), (2), (3);
BEGIN;
DROP TABLE tmp_t4;
SELECT count(*) FROM pg_class WHERE relname = 'tmp_t4';
ROLLBACK;
SELECT count(*) FROM tmp_t4;
-- an error inside the block: everything created in it goes with ROLLBACK
BEGIN;
CREATE TEMP TABLE tmp_t5 (id int);
INSERT INTO tmp_t5 VALUES (1);
SELECT * FROM tmp_nope;
SELECT * FROM tmp_t5;
ROLLBACK;
SELECT * FROM tmp_t5;
DROP TABLE tmp_t3;
DROP TABLE tmp_t4;
