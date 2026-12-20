-- foreign keys between numeric columns: the child 1.00 references the parent 1.0
CREATE TABLE num_fp (id numeric PRIMARY KEY, note text);
INSERT INTO num_fp VALUES (1.0, 'one'), (2.5, 'two'), (3, 'three'), (4.0, 'four');
CREATE TABLE num_fc (id int, p numeric REFERENCES num_fp (id));
INSERT INTO num_fc VALUES (1, 1.00), (2, 2.50), (3, 3.000), (4, NULL);
SELECT id, p FROM num_fc ORDER BY id;
SELECT conname, contype, confupdtype, confdeltype FROM pg_constraint WHERE conrelid = 'num_fc'::regclass ORDER BY 1;
-- a missing key, on insert and on update of the child
INSERT INTO num_fc VALUES (5, 9);
INSERT INTO num_fc VALUES (6, 1.10);
INSERT INTO num_fc VALUES (7, 'NaN');
UPDATE num_fc SET p = 9 WHERE id = 1;
UPDATE num_fc SET p = 2.5000 WHERE id = 2;
INSERT INTO num_fc VALUES (8, 4), (9, 8.0);
SELECT id, p FROM num_fc ORDER BY id;
-- NO ACTION: delete and update of a referenced parent
DELETE FROM num_fp WHERE id = 1.00;
DELETE FROM num_fp WHERE id = 3;
UPDATE num_fp SET id = 1.5 WHERE id = 1;
UPDATE num_fp SET id = 7 WHERE id = 3.00;
UPDATE num_fp SET id = 1.00 WHERE id = 1;
DELETE FROM num_fp WHERE id = 4.0;
SELECT id, note FROM num_fp ORDER BY id;
-- RESTRICT
CREATE TABLE num_rp (id numeric PRIMARY KEY);
INSERT INTO num_rp VALUES (5.0), (6.0);
CREATE TABLE num_rc (id int, p numeric REFERENCES num_rp (id) ON DELETE RESTRICT ON UPDATE RESTRICT);
INSERT INTO num_rc VALUES (1, 5.00);
SELECT conname, contype, confupdtype, confdeltype FROM pg_constraint WHERE conrelid = 'num_rc'::regclass ORDER BY 1;
DELETE FROM num_rp WHERE id = 5;
UPDATE num_rp SET id = 8 WHERE id = 5.000;
DELETE FROM num_rp WHERE id = 6;
SELECT id FROM num_rp ORDER BY id;
-- ON DELETE CASCADE and ON UPDATE CASCADE: a change of value, then a change of scale only
CREATE TABLE num_cp (id numeric PRIMARY KEY);
INSERT INTO num_cp VALUES (1.0), (2.0), (3.0);
CREATE TABLE num_cc (id int, p numeric REFERENCES num_cp (id) ON DELETE CASCADE ON UPDATE CASCADE);
INSERT INTO num_cc VALUES (1, 1.00), (2, 1.0), (3, 2.000), (4, 3);
SELECT conname, contype, confupdtype, confdeltype FROM pg_constraint WHERE conrelid = 'num_cc'::regclass ORDER BY 1;
DELETE FROM num_cp WHERE id = 2;
SELECT id, p FROM num_cc ORDER BY id;
UPDATE num_cp SET id = 10 WHERE id = 1;
SELECT id, p FROM num_cc ORDER BY id;
-- A parent key update that changes only the scale (10 to 10.00) cascades in PostgreSQL but not in pqlite (docs/differences.md); not replayed here.
-- ON DELETE SET NULL
CREATE TABLE num_np (id numeric PRIMARY KEY);
INSERT INTO num_np VALUES (1.0), (2.0);
CREATE TABLE num_nc (id int, p numeric REFERENCES num_np (id) ON DELETE SET NULL);
INSERT INTO num_nc VALUES (1, 1.00), (2, 2.00), (3, 1);
SELECT conname, contype, confupdtype, confdeltype FROM pg_constraint WHERE conrelid = 'num_nc'::regclass ORDER BY 1;
DELETE FROM num_np WHERE id = 1;
SELECT id, p FROM num_nc ORDER BY id;
-- DEFERRABLE INITIALLY DEFERRED: the check fails at COMMIT, or passes when the parent arrives first
CREATE TABLE num_dp (id numeric PRIMARY KEY);
CREATE TABLE num_dc (p numeric REFERENCES num_dp (id) DEFERRABLE INITIALLY DEFERRED);
BEGIN;
INSERT INTO num_dc VALUES (1.0);
SELECT count(*) FROM num_dc;
COMMIT;
SELECT count(*) FROM num_dc;
BEGIN;
INSERT INTO num_dc VALUES (2.0);
INSERT INTO num_dp VALUES (2.00);
COMMIT;
SELECT p FROM num_dc ORDER BY p;
-- self-reference
CREATE TABLE num_self (id numeric PRIMARY KEY, parent numeric REFERENCES num_self (id));
INSERT INTO num_self VALUES (1.0, NULL), (2.0, 1.00), (3.0, 2);
INSERT INTO num_self VALUES (4.0, 9);
INSERT INTO num_self VALUES (10.0, 11.00), (11.0, NULL);
DELETE FROM num_self WHERE id = 1.00;
SELECT id, parent FROM num_self ORDER BY id;
-- composite key (int, numeric), MATCH SIMPLE
CREATE TABLE num_kp (a int, b numeric, PRIMARY KEY (a, b));
INSERT INTO num_kp VALUES (1, 1.0), (1, 2.0), (2, 1.0);
CREATE TABLE num_kc (id int, a int, b numeric, FOREIGN KEY (a, b) REFERENCES num_kp (a, b));
INSERT INTO num_kc VALUES (1, 1, 1.00), (2, 2, 1.000), (3, NULL, 3.0);
INSERT INTO num_kc VALUES (4, 1, 3.0);
DELETE FROM num_kp WHERE a = 1 AND b = 2;
DELETE FROM num_kp WHERE a = 1 AND b = 1;
SELECT id, a, b FROM num_kc ORDER BY id;
-- the parent key is a UNIQUE numeric(10,2) column and the child column is plain numeric
CREATE TABLE num_up (code numeric(10,2) UNIQUE, note text);
INSERT INTO num_up VALUES (1.5, 'a'), (2, 'b');
CREATE TABLE num_uc (c numeric REFERENCES num_up (code));
INSERT INTO num_uc VALUES (1.500), (2);
INSERT INTO num_uc VALUES (1.505);
INSERT INTO num_uc VALUES (3);
DELETE FROM num_up WHERE code = 2;
SELECT c FROM num_uc ORDER BY c;
-- ALTER TABLE ADD FOREIGN KEY over violating rows, then over repaired rows
CREATE TABLE num_ap (id numeric PRIMARY KEY);
INSERT INTO num_ap VALUES (1.0);
CREATE TABLE num_ac (p numeric);
INSERT INTO num_ac VALUES (1.00), (5.5);
ALTER TABLE num_ac ADD FOREIGN KEY (p) REFERENCES num_ap (id);
DELETE FROM num_ac WHERE p = 5.5;
ALTER TABLE num_ac ADD FOREIGN KEY (p) REFERENCES num_ap (id);
INSERT INTO num_ac VALUES (7);
SELECT conname, contype, confupdtype, confdeltype FROM pg_constraint WHERE conrelid = 'num_ac'::regclass ORDER BY 1;
SELECT p FROM num_ac ORDER BY p;
DROP TABLE num_ac;
DROP TABLE num_ap;
DROP TABLE num_uc;
DROP TABLE num_up;
DROP TABLE num_kc;
DROP TABLE num_kp;
DROP TABLE num_self;
DROP TABLE num_dc;
DROP TABLE num_dp;
DROP TABLE num_nc;
DROP TABLE num_np;
DROP TABLE num_cc;
DROP TABLE num_cp;
DROP TABLE num_rc;
DROP TABLE num_rp;
DROP TABLE num_fc;
DROP TABLE num_fp;
