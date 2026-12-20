-- temp tables and indexes masking permanent ones of the same name (regress temp.sql lines 8-52)
CREATE TABLE tmp_test(col int);
CREATE INDEX tmp_i_test ON tmp_test(col);
CREATE TEMP TABLE tmp_test(tcol int);
CREATE INDEX tmp_i_test ON tmp_test(tcol);
SELECT * FROM tmp_test;
DROP INDEX tmp_i_test;
DROP TABLE tmp_test;
SELECT * FROM tmp_test;
DROP INDEX tmp_i_test;
DROP TABLE tmp_test;
-- selects
CREATE TABLE tmp_test(col int);
INSERT INTO tmp_test VALUES (1);
CREATE TEMP TABLE tmp_test(tcol float);
INSERT INTO tmp_test VALUES (2.1);
SELECT * FROM tmp_test;
DROP TABLE tmp_test;
SELECT * FROM tmp_test;
DROP TABLE tmp_test;
-- a temp table is gone in the next session
CREATE TEMP TABLE tmp_test(col int);
\c
SELECT * FROM tmp_test;
