-- savepoint statements outside a block and with unknown names
-- outside a transaction block: 25P01
SAVEPOINT a;
RELEASE a;
RELEASE SAVEPOINT a;
ROLLBACK TO a;
ROLLBACK TO SAVEPOINT a;
-- the session is still idle
SELECT 1 AS one;
-- unknown names: 3B001, and the block is then aborted
BEGIN;
RELEASE nope;
ROLLBACK;
BEGIN;
ROLLBACK TO nope;
ROLLBACK;
BEGIN;
SAVEPOINT a;
RELEASE a;
RELEASE a;
ROLLBACK;
BEGIN;
SAVEPOINT a;
RELEASE a;
ROLLBACK TO a;
ROLLBACK;
-- names fold to lower case unless quoted
BEGIN;
SAVEPOINT Fold;
ROLLBACK TO fold;
RELEASE FOLD;
COMMIT;
BEGIN;
SAVEPOINT "Quoted";
ROLLBACK TO quoted;
ROLLBACK TO "Quoted";
RELEASE "Quoted";
COMMIT;
-- an implicit block of a multi-statement query is a block with an error
SELECT 1 AS one\; SAVEPOINT a;
SELECT 2 AS two;
SELECT 1 AS one\; RELEASE a;
SELECT 2 AS two;
SELECT 1 AS one\; ROLLBACK TO a;
SELECT 2 AS two;
