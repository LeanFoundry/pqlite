-- settings across savepoints
CREATE TABLE tx_sg (id int, note text);
SET application_name = 'tx_base';
-- SET in a savepoint, then ROLLBACK TO restores the value
BEGIN;
SAVEPOINT a;
SET application_name = 'tx_inner';
SHOW application_name;
ROLLBACK TO a;
SHOW application_name;
COMMIT;
SHOW application_name;
-- nested savepoints restore the value of each level
BEGIN;
SET application_name = 'tx_one';
SAVEPOINT a;
SET application_name = 'tx_two';
SAVEPOINT b;
SET application_name = 'tx_three';
SHOW application_name;
ROLLBACK TO b;
SHOW application_name;
ROLLBACK TO a;
SHOW application_name;
COMMIT;
SHOW application_name;
-- SET in a savepoint, then RELEASE and COMMIT keeps the value
BEGIN;
SAVEPOINT a;
SET application_name = 'tx_kept';
RELEASE a;
SHOW application_name;
COMMIT;
SHOW application_name;
-- RELEASE and then ROLLBACK of the block restores the value
BEGIN;
SAVEPOINT a;
SET application_name = 'tx_gone';
RELEASE a;
SHOW application_name;
ROLLBACK;
SHOW application_name;
-- a failed statement and ROLLBACK TO restore the value too
BEGIN;
SAVEPOINT a;
SET application_name = 'tx_failed';
SELECT 1 / 0;
ROLLBACK TO a;
SHOW application_name;
COMMIT;
-- SET LOCAL in a savepoint
BEGIN;
SAVEPOINT a;
SET LOCAL application_name = 'tx_local';
SHOW application_name;
RELEASE a;
SHOW application_name;
COMMIT;
SHOW application_name;
BEGIN;
SAVEPOINT a;
SET LOCAL application_name = 'tx_local';
SHOW application_name;
ROLLBACK TO a;
SHOW application_name;
COMMIT;
SHOW application_name;
-- SET and SET LOCAL of one variable in different savepoints
BEGIN;
SET application_name = 'tx_set';
SAVEPOINT a;
SET LOCAL application_name = 'tx_local';
SAVEPOINT b;
SET application_name = 'tx_set_b';
RELEASE b;
SHOW application_name;
ROLLBACK TO a;
SHOW application_name;
COMMIT;
SHOW application_name;
-- an integer setting
SHOW work_mem;
BEGIN;
SAVEPOINT a;
SET work_mem = '8MB';
SHOW work_mem;
ROLLBACK TO a;
SHOW work_mem;
SET work_mem = '16MB';
RELEASE a;
COMMIT;
SHOW work_mem;
RESET work_mem;
-- SET TRANSACTION READ ONLY in a savepoint, then ROLLBACK TO and an INSERT
BEGIN;
SAVEPOINT a;
SET TRANSACTION READ ONLY;
SHOW transaction_read_only;
ROLLBACK TO a;
SHOW transaction_read_only;
INSERT INTO tx_sg VALUES (1, 'one');
COMMIT;
SELECT id, note FROM tx_sg ORDER BY id;
-- RELEASE also restores the mode of the level below
BEGIN;
SAVEPOINT a;
SET TRANSACTION READ ONLY;
RELEASE a;
SHOW transaction_read_only;
INSERT INTO tx_sg VALUES (2, 'two');
ROLLBACK;
SELECT id, note FROM tx_sg ORDER BY id;
RESET application_name;
DROP TABLE tx_sg;
