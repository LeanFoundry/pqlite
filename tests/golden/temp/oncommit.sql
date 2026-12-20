-- ON COMMIT DELETE ROWS, DROP and PRESERVE ROWS (regress temp.sql lines 56-70, 84-94, 122, 126-139)
CREATE TEMP TABLE tmp_test(col int) ON COMMIT DELETE ROWS;
BEGIN;
INSERT INTO tmp_test VALUES (1);
INSERT INTO tmp_test VALUES (2);
SELECT * FROM tmp_test;
COMMIT;
SELECT * FROM tmp_test;
DROP TABLE tmp_test;
-- ON COMMIT DROP
BEGIN;
CREATE TEMP TABLE tmp_test(col int) ON COMMIT DROP;
INSERT INTO tmp_test VALUES (1);
INSERT INTO tmp_test VALUES (2);
SELECT * FROM tmp_test;
COMMIT;
SELECT * FROM tmp_test;
-- ON COMMIT is only allowed for TEMP
CREATE TABLE tmp_test(col int) ON COMMIT DELETE ROWS;
-- foreign keys between tables with the same and different ON COMMIT
BEGIN;
CREATE TEMP TABLE tmp_test1(col int PRIMARY KEY);
CREATE TEMP TABLE tmp_test2(col int REFERENCES tmp_test1)
  ON COMMIT DELETE ROWS;
INSERT INTO tmp_test1 VALUES (1);
INSERT INTO tmp_test2 VALUES (1);
COMMIT;
SELECT * FROM tmp_test1;
SELECT * FROM tmp_test2;
BEGIN;
CREATE TEMP TABLE tmp_test3(col int PRIMARY KEY) ON COMMIT DELETE ROWS;
CREATE TEMP TABLE tmp_test4(col int REFERENCES tmp_test3);
COMMIT;
SELECT count(*) FROM pg_class WHERE relname IN ('tmp_test3', 'tmp_test4');
DROP TABLE tmp_test2, tmp_test1;
-- ON COMMIT DROP outside a block drops the table at once
CREATE TEMP TABLE tmp_od(col int) ON COMMIT DROP;
SELECT * FROM tmp_od;
-- PRESERVE ROWS keeps them
CREATE TEMP TABLE tmp_pr(col int) ON COMMIT PRESERVE ROWS;
BEGIN;
INSERT INTO tmp_pr VALUES (1);
COMMIT;
SELECT * FROM tmp_pr;
DROP TABLE tmp_pr;
-- DELETE ROWS: autocommit insert, rolled-back savepoint
CREATE TEMP TABLE tmp_dr(col int) ON COMMIT DELETE ROWS;
INSERT INTO tmp_dr VALUES (5);
SELECT count(*) FROM tmp_dr;
BEGIN;
INSERT INTO tmp_dr VALUES (1);
SAVEPOINT s;
INSERT INTO tmp_dr VALUES (2);
ROLLBACK TO s;
SELECT * FROM tmp_dr;
COMMIT;
SELECT count(*) FROM tmp_dr;
DROP TABLE tmp_dr;
-- an ON COMMIT DROP table created in a rolled-back transaction leaves no action behind
BEGIN;
CREATE TEMP TABLE tmp_rb(col int) ON COMMIT DROP;
ROLLBACK;
SELECT * FROM tmp_rb;
CREATE TEMP TABLE tmp_rb(col int);
INSERT INTO tmp_rb VALUES (1);
BEGIN;
COMMIT;
SELECT * FROM tmp_rb;
DROP TABLE tmp_rb;
