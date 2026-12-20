-- COPY inside transactions: commit, rollback, savepoints, failed blocks, read-only mode
CREATE TABLE cpt_t (id int PRIMARY KEY, note text);
-- loaded rows are visible inside the block and vanish with ROLLBACK
BEGIN;
COPY cpt_t FROM STDIN;
1	one
2	two
\.
SELECT id, note FROM cpt_t ORDER BY id;
COPY (SELECT id, note FROM cpt_t ORDER BY id) TO STDOUT;
ROLLBACK;
SELECT count(*) FROM cpt_t;
BEGIN;
COPY cpt_t FROM STDIN;
1	one
2	two
\.
COMMIT;
SELECT id, note FROM cpt_t ORDER BY id;
-- tags inside a block
\set QUIET off
BEGIN;
COPY cpt_t FROM STDIN;
3	three
\.
COPY cpt_t TO STDOUT;
COPY (UPDATE cpt_t SET note = note || '!' WHERE id > 1 RETURNING id) TO STDOUT;
COMMIT;
\set QUIET on
-- ROLLBACK TO undoes the rows loaded after the savepoint and keeps the earlier ones
BEGIN;
COPY cpt_t FROM STDIN;
10	ten
11	eleven
\.
SAVEPOINT a;
COPY cpt_t FROM STDIN;
12	twelve
\.
SAVEPOINT b;
COPY cpt_t FROM STDIN;
13	thirteen
\.
SELECT id FROM cpt_t WHERE id >= 10 ORDER BY id;
ROLLBACK TO a;
SELECT id FROM cpt_t WHERE id >= 10 ORDER BY id;
COPY cpt_t FROM STDIN;
14	fourteen
\.
RELEASE a;
SELECT id FROM cpt_t WHERE id >= 10 ORDER BY id;
COMMIT;
SELECT id FROM cpt_t WHERE id >= 10 ORDER BY id;
-- a savepoint released after a COPY keeps its rows; ROLLBACK TO the outer one drops them
BEGIN;
SAVEPOINT outer_sp;
SAVEPOINT inner_sp;
COPY cpt_t FROM STDIN;
20	twenty
\.
RELEASE inner_sp;
SELECT id FROM cpt_t WHERE id >= 20 ORDER BY id;
ROLLBACK TO outer_sp;
SELECT id FROM cpt_t WHERE id >= 20 ORDER BY id;
COMMIT;
-- a data error in COPY aborts the block: every later statement gives 25P02 until ROLLBACK
BEGIN;
COPY cpt_t FROM STDIN;
30	thirty
\.
COPY cpt_t FROM STDIN;
31	thirty-one
x	bad id
32	thirty-two
\.
SELECT 1 AS one;
COPY cpt_t FROM STDIN;
\.
COPY cpt_t TO STDOUT;
COPY (SELECT 1) TO STDOUT;
COPY (INSERT INTO cpt_t VALUES (33, 'x') RETURNING id) TO STDOUT;
ROLLBACK;
SELECT count(*) FROM cpt_t WHERE id >= 30;
-- ROLLBACK TO a savepoint recovers from a failed COPY; rows loaded before the savepoint stay
BEGIN;
COPY cpt_t FROM STDIN;
40	forty
\.
SAVEPOINT s;
COPY cpt_t FROM STDIN;
41	forty-one
40	duplicate
\.
COPY cpt_t FROM STDIN;
\.
ROLLBACK TO s;
SELECT id FROM cpt_t WHERE id >= 40 ORDER BY id;
COPY cpt_t FROM STDIN;
42	forty-two
\.
COMMIT;
SELECT id FROM cpt_t WHERE id >= 40 ORDER BY id;
-- COMMIT of a failed block rolls back
BEGIN;
COPY cpt_t FROM STDIN;
50	fifty
\.
COPY cpt_t FROM STDIN;
50	duplicate
\.
COMMIT;
SELECT count(*) FROM cpt_t WHERE id >= 50;
-- a failed COPY outside a block leaves nothing, and the next statement runs
COPY cpt_t FROM STDIN;
60	sixty
1	duplicate of a committed row
61	sixty-one
\.
SELECT count(*) FROM cpt_t WHERE id >= 60;
-- ROLLBACK TO a savepoint taken before the failed COPY recovers the block
BEGIN;
SAVEPOINT s1;
COPY cpt_t FROM STDIN;
70	seventy
oops	bad
\.
ROLLBACK TO s1;
COPY cpt_t FROM STDIN;
71	seventy-one
\.
COMMIT;
SELECT id FROM cpt_t WHERE id >= 70 ORDER BY id;
-- a table created and loaded in a block goes with ROLLBACK
BEGIN;
CREATE TABLE cpt_new (a int, b text);
COPY cpt_new FROM STDIN;
1	one
\.
SELECT a, b FROM cpt_new;
ROLLBACK;
SELECT count(*) AS left_over FROM pg_class WHERE relname = 'cpt_new';
-- COPY after DML in the same block sees it, and DML sees the COPY rows
BEGIN;
INSERT INTO cpt_t VALUES (80, 'inserted');
COPY cpt_t FROM STDIN;
81	copied
\.
UPDATE cpt_t SET note = upper(note) WHERE id IN (80, 81);
DELETE FROM cpt_t WHERE id = 80;
SELECT id, note FROM cpt_t WHERE id >= 80 ORDER BY id;
COMMIT;
-- COPY (... RETURNING) in a block that is rolled back
BEGIN;
COPY (INSERT INTO cpt_t VALUES (90, 'ninety') RETURNING id, note) TO STDOUT;
SELECT count(*) FROM cpt_t WHERE id = 90;
ROLLBACK;
SELECT count(*) FROM cpt_t WHERE id = 90;
-- read-only transactions: COPY FROM is refused (25006), COPY TO is allowed
BEGIN READ ONLY;
COPY cpt_t FROM STDIN;
\.
ROLLBACK;
BEGIN READ ONLY;
COPY (SELECT id FROM cpt_t WHERE id < 3 ORDER BY id) TO STDOUT;
COPY (SELECT count(*) FROM cpt_t) TO STDOUT;
COMMIT;
BEGIN READ ONLY;
COPY (INSERT INTO cpt_t VALUES (100, 'x') RETURNING id) TO STDOUT;
ROLLBACK;
BEGIN READ ONLY;
COPY (UPDATE cpt_t SET note = 'x' RETURNING id) TO STDOUT;
ROLLBACK;
BEGIN READ ONLY;
COPY (DELETE FROM cpt_t RETURNING id) TO STDOUT;
ROLLBACK;
BEGIN;
SET TRANSACTION READ ONLY;
COPY cpt_t FROM STDIN;
\.
ROLLBACK;
SET default_transaction_read_only = on;
COPY cpt_t FROM STDIN;
\.
COPY (SELECT count(*) FROM cpt_t) TO STDOUT;
SET default_transaction_read_only = off;
COPY cpt_t FROM STDIN;
101	back to read write
\.
SELECT id, note FROM cpt_t WHERE id >= 100 ORDER BY id;
SELECT count(*) FROM cpt_t;
