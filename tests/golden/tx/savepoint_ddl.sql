-- DDL and sequences across savepoints
CREATE SEQUENCE tx_d_seq;
CREATE TABLE tx_d3 (id int, note text);
INSERT INTO tx_d3 VALUES (1, 'one');
-- CREATE TABLE in a savepoint, then ROLLBACK TO: the table is gone
BEGIN;
SAVEPOINT a;
CREATE TABLE tx_d1 (id int, note text);
INSERT INTO tx_d1 VALUES (1, 'one');
SELECT id, note FROM tx_d1 ORDER BY id;
ROLLBACK TO a;
SELECT id, note FROM tx_d1 ORDER BY id;
ROLLBACK TO a;
CREATE TABLE tx_d1 (id int, note text);
INSERT INTO tx_d1 VALUES (2, 'two');
COMMIT;
SELECT id, note FROM tx_d1 ORDER BY id;
DROP TABLE tx_d1;
-- CREATE TABLE in a savepoint, then RELEASE and COMMIT: the table exists
BEGIN;
SAVEPOINT a;
CREATE TABLE tx_d2 (id int, note text);
INSERT INTO tx_d2 VALUES (1, 'one');
RELEASE a;
SELECT id, note FROM tx_d2 ORDER BY id;
COMMIT;
SELECT id, note FROM tx_d2 ORDER BY id;
DROP TABLE tx_d2;
-- CREATE TABLE in a savepoint, then ROLLBACK of the block
BEGIN;
SAVEPOINT a;
CREATE TABLE tx_d2 (id int);
RELEASE a;
ROLLBACK;
SELECT id FROM tx_d2 ORDER BY id;
-- ALTER TABLE and DROP TABLE in a savepoint, then ROLLBACK TO
BEGIN;
SAVEPOINT a;
ALTER TABLE tx_d3 ADD COLUMN extra int;
SELECT id, note, extra FROM tx_d3 ORDER BY id;
ROLLBACK TO a;
SELECT id, note, extra FROM tx_d3 ORDER BY id;
ROLLBACK TO a;
SELECT id, note FROM tx_d3 ORDER BY id;
SAVEPOINT b;
DROP TABLE tx_d3;
SELECT id, note FROM tx_d3 ORDER BY id;
ROLLBACK TO b;
SELECT id, note FROM tx_d3 ORDER BY id;
COMMIT;
SELECT id, note FROM tx_d3 ORDER BY id;
-- a table created before the savepoint stays
BEGIN;
CREATE TABLE tx_d4 (id int);
SAVEPOINT a;
INSERT INTO tx_d4 VALUES (1);
ROLLBACK TO a;
SELECT id FROM tx_d4 ORDER BY id;
COMMIT;
SELECT id FROM tx_d4 ORDER BY id;
DROP TABLE tx_d4;
-- nextval keeps counting across ROLLBACK TO
BEGIN;
SELECT nextval('tx_d_seq');
SAVEPOINT a;
SELECT nextval('tx_d_seq');
SELECT nextval('tx_d_seq');
ROLLBACK TO a;
SELECT nextval('tx_d_seq');
COMMIT;
SELECT nextval('tx_d_seq');
-- and across ROLLBACK of the block
BEGIN;
SELECT nextval('tx_d_seq');
ROLLBACK;
SELECT nextval('tx_d_seq');
BEGIN;
SAVEPOINT a;
SELECT nextval('tx_d_seq');
ROLLBACK TO a;
ROLLBACK;
SELECT nextval('tx_d_seq');
DROP TABLE tx_d3;
DROP SEQUENCE tx_d_seq;
