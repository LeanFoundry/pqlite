-- objects around temp tables: sequences, constraints, foreign keys, ALTER, DML, comments
CREATE TEMP TABLE tmp_s (id serial PRIMARY KEY, note text);
SELECT relname, relkind, relpersistence FROM pg_class WHERE relname IN ('tmp_s', 'tmp_s_id_seq', 'tmp_s_pkey') ORDER BY relname;
INSERT INTO tmp_s (note) VALUES ('one'), ('two');
SELECT id, note FROM tmp_s ORDER BY id;
SELECT nextval('tmp_s_id_seq');
CREATE TEMP SEQUENCE tmp_q START 10 INCREMENT 5;
SELECT relname, relkind, relpersistence FROM pg_class WHERE relname = 'tmp_q';
SELECT nextval('tmp_q'), nextval('tmp_q');
-- unique and primary key violations
CREATE TEMP TABLE tmp_u (id int PRIMARY KEY, code text UNIQUE);
INSERT INTO tmp_u VALUES (1, 'a');
INSERT INTO tmp_u VALUES (1, 'b');
INSERT INTO tmp_u VALUES (2, 'a');
SELECT id, code FROM tmp_u ORDER BY id;
-- foreign keys: temp to temp works, across persistence is refused
CREATE TEMP TABLE tmp_p (id int PRIMARY KEY);
CREATE TEMP TABLE tmp_c (id int, pid int REFERENCES tmp_p);
INSERT INTO tmp_p VALUES (1), (2);
INSERT INTO tmp_c VALUES (10, 1);
INSERT INTO tmp_c VALUES (11, 9);
DELETE FROM tmp_p WHERE id = 1;
CREATE TABLE tmp_perm (id int PRIMARY KEY);
CREATE TEMP TABLE tmp_tc (pid int REFERENCES tmp_perm);
CREATE TABLE tmp_pc (pid int REFERENCES tmp_p);
SELECT relname FROM pg_class WHERE relname IN ('tmp_tc', 'tmp_pc') ORDER BY 1;
DROP TABLE tmp_perm;
-- ALTER, UPDATE, DELETE
ALTER TABLE tmp_c ADD COLUMN note text DEFAULT 'x';
UPDATE tmp_c SET note = 'y' WHERE id = 10;
INSERT INTO tmp_c (id, pid) VALUES (12, 2);
SELECT id, pid, note FROM tmp_c ORDER BY id;
DELETE FROM tmp_c WHERE id = 10;
DELETE FROM tmp_p WHERE id = 1;
SELECT id, pid, note FROM tmp_c ORDER BY id;
-- DEFAULT, CHECK, COMMENT
CREATE TEMP TABLE tmp_ck (id int, qty int DEFAULT 5 CHECK (qty > 0));
INSERT INTO tmp_ck (id) VALUES (1);
INSERT INTO tmp_ck VALUES (2, -1);
SELECT id, qty FROM tmp_ck ORDER BY id;
COMMENT ON TABLE tmp_ck IS 'a temp table';
SELECT d.description FROM pg_description d WHERE d.objoid = 'tmp_ck'::regclass AND d.objsubid = 0;
DROP TABLE tmp_c, tmp_p, tmp_u, tmp_s, tmp_ck;
DROP SEQUENCE tmp_q;
