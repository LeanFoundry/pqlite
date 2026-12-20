-- PREPARE TRANSACTION is refused when max_prepared_transactions is 0
SHOW max_prepared_transactions;
CREATE TABLE tx_pr (id int PRIMARY KEY, note text);
INSERT INTO tx_pr VALUES (1, 'one');
-- in a block: 55000 with a HINT, the transaction is rolled back and the session idle
BEGIN;
INSERT INTO tx_pr VALUES (2, 'two');
PREPARE TRANSACTION 'x';
SELECT id, note FROM tx_pr ORDER BY id;
ROLLBACK;
INSERT INTO tx_pr VALUES (2, 'two');
SELECT id, note FROM tx_pr ORDER BY id;
DELETE FROM tx_pr WHERE id = 2;
-- with a savepoint open
BEGIN;
INSERT INTO tx_pr VALUES (2, 'two');
SAVEPOINT a;
INSERT INTO tx_pr VALUES (3, 'three');
PREPARE TRANSACTION 'x';
SELECT id, note FROM tx_pr ORDER BY id;
ROLLBACK;
-- outside a block
PREPARE TRANSACTION 'x';
SELECT id, note FROM tx_pr ORDER BY id;
-- in a failed block: the tag is ROLLBACK
\set QUIET off
BEGIN;
INSERT INTO tx_pr VALUES (1, 'duplicate');
PREPARE TRANSACTION 'x';
\set QUIET on
SELECT id, note FROM tx_pr ORDER BY id;
ROLLBACK;
-- COMMIT PREPARED and ROLLBACK PREPARED outside a block: 42704
COMMIT PREPARED 'x';
ROLLBACK PREPARED 'x';
SELECT id, note FROM tx_pr ORDER BY id;
-- inside a block: 25001
BEGIN;
COMMIT PREPARED 'x';
ROLLBACK;
BEGIN;
ROLLBACK PREPARED 'x';
ROLLBACK;
BEGIN;
INSERT INTO tx_pr VALUES (2, 'two');
SAVEPOINT a;
COMMIT PREPARED 'x';
ROLLBACK TO a;
COMMIT;
SELECT id, note FROM tx_pr ORDER BY id;
DROP TABLE tx_pr;
