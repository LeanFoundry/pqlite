-- the aborted state: which statements are refused and which leave it
CREATE TABLE tx_ab (id int PRIMARY KEY, note text);
INSERT INTO tx_ab VALUES (1, 'one');
-- every statement but ROLLBACK, COMMIT and ROLLBACK TO gives 25P02
BEGIN;
INSERT INTO tx_ab VALUES (1, 'duplicate');
SELECT 1 AS one;
INSERT INTO tx_ab VALUES (2, 'two');
SAVEPOINT x;
RELEASE x;
BEGIN;
SET work_mem = '8MB';
SHOW work_mem;
ROLLBACK;
SELECT id, note FROM tx_ab ORDER BY id;
-- BEGIN inside a healthy block only warns
BEGIN;
BEGIN;
INSERT INTO tx_ab VALUES (2, 'two');
COMMIT;
SELECT id, note FROM tx_ab ORDER BY id;
DELETE FROM tx_ab WHERE id = 2;
-- ROLLBACK TO an unknown name in the aborted state: 3B001, still aborted
BEGIN;
INSERT INTO tx_ab VALUES (1, 'duplicate');
ROLLBACK TO nope;
SELECT 1 AS one;
ROLLBACK;
-- recovery with ROLLBACK TO: earlier rows stay
BEGIN;
INSERT INTO tx_ab VALUES (2, 'two');
SAVEPOINT a;
INSERT INTO tx_ab VALUES (3, 'three');
INSERT INTO tx_ab VALUES (1, 'duplicate');
SELECT id, note FROM tx_ab ORDER BY id;
ROLLBACK TO a;
SELECT id, note FROM tx_ab ORDER BY id;
INSERT INTO tx_ab VALUES (4, 'four');
COMMIT;
SELECT id, note FROM tx_ab ORDER BY id;
DELETE FROM tx_ab WHERE id > 1;
-- two errors and two recoveries in one block
BEGIN;
SAVEPOINT a;
INSERT INTO tx_ab VALUES (2, 'two');
INSERT INTO tx_ab VALUES (1, 'duplicate');
ROLLBACK TO a;
SELECT id, note FROM tx_ab ORDER BY id;
INSERT INTO tx_ab VALUES (3, 'three');
INSERT INTO tx_ab VALUES (3, 'duplicate');
ROLLBACK TO a;
SELECT id, note FROM tx_ab ORDER BY id;
INSERT INTO tx_ab VALUES (4, 'four');
COMMIT;
SELECT id, note FROM tx_ab ORDER BY id;
DELETE FROM tx_ab WHERE id > 1;
-- the same savepoint after two failures, then a second savepoint
BEGIN;
SAVEPOINT a;
SELECT 1 / 0;
ROLLBACK TO a;
SAVEPOINT b;
INSERT INTO tx_ab VALUES (2, 'two');
INSERT INTO tx_ab VALUES (2, 'duplicate');
ROLLBACK TO b;
SELECT id, note FROM tx_ab ORDER BY id;
COMMIT;
-- COMMIT of a failed block rolls back, and its tag says ROLLBACK
\set QUIET off
BEGIN;
INSERT INTO tx_ab VALUES (5, 'five');
INSERT INTO tx_ab VALUES (1, 'duplicate');
COMMIT;
\set QUIET on
SELECT id, note FROM tx_ab ORDER BY id;
-- COMMIT of a block whose current savepoint failed also rolls back everything
\set QUIET off
BEGIN;
INSERT INTO tx_ab VALUES (6, 'six');
SAVEPOINT a;
INSERT INTO tx_ab VALUES (1, 'duplicate');
COMMIT;
\set QUIET on
SELECT id, note FROM tx_ab ORDER BY id;
-- ROLLBACK of a failed block
BEGIN;
INSERT INTO tx_ab VALUES (7, 'seven');
SAVEPOINT a;
INSERT INTO tx_ab VALUES (1, 'duplicate');
ROLLBACK;
SELECT id, note FROM tx_ab ORDER BY id;
-- an error at depth 2, rolled back to depth 1
BEGIN;
INSERT INTO tx_ab VALUES (2, 'two');
SAVEPOINT a;
INSERT INTO tx_ab VALUES (3, 'three');
SAVEPOINT b;
INSERT INTO tx_ab VALUES (4, 'four');
INSERT INTO tx_ab VALUES (1, 'duplicate');
ROLLBACK TO a;
SELECT id, note FROM tx_ab ORDER BY id;
INSERT INTO tx_ab VALUES (5, 'five');
COMMIT;
SELECT id, note FROM tx_ab ORDER BY id;
DELETE FROM tx_ab WHERE id > 1;
-- an error at depth 2, rolled back to depth 2
BEGIN;
SAVEPOINT a;
SAVEPOINT b;
INSERT INTO tx_ab VALUES (2, 'two');
INSERT INTO tx_ab VALUES (1, 'duplicate');
ROLLBACK TO b;
SELECT id, note FROM tx_ab ORDER BY id;
RELEASE b;
RELEASE a;
COMMIT;
-- a failed statement outside a block changes nothing
INSERT INTO tx_ab VALUES (1, 'duplicate');
SELECT id, note FROM tx_ab ORDER BY id;
DROP TABLE tx_ab;
