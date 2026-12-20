-- ADD CONSTRAINT validation and ALTER COLUMN TYPE on tables with rows
CREATE TABLE ddl_dac_p (id integer, name text, n text);
INSERT INTO ddl_dac_p VALUES (1, 'a', '10'), (2, 'b', '20'), (3, 'b', NULL);
CREATE TABLE ddl_dac_c (pid integer, q integer);
INSERT INTO ddl_dac_c VALUES (1, 5), (4, -1);
-- validation failures
ALTER TABLE ddl_dac_p ADD UNIQUE (name);
ALTER TABLE ddl_dac_p ADD CONSTRAINT ddl_dac_n_nn NOT NULL n;
ALTER TABLE ddl_dac_p ADD PRIMARY KEY (id);
ALTER TABLE ddl_dac_c ADD CHECK (q > 0);
ALTER TABLE ddl_dac_c ADD FOREIGN KEY (pid) REFERENCES ddl_dac_p;
ALTER TABLE ddl_dac_c ADD CONSTRAINT ddl_dac_nv CHECK (q > 0) NOT VALID;
INSERT INTO ddl_dac_c VALUES (1, 0);
ALTER TABLE ddl_dac_c VALIDATE CONSTRAINT ddl_dac_nv;
DELETE FROM ddl_dac_c WHERE q <= 0;
ALTER TABLE ddl_dac_c VALIDATE CONSTRAINT ddl_dac_nv;
SELECT con.conname, con.convalidated FROM pg_constraint con JOIN pg_class c ON c.oid = con.conrelid WHERE c.relname = 'ddl_dac_c' ORDER BY 1;
ALTER TABLE ddl_dac_c ADD FOREIGN KEY (pid) REFERENCES ddl_dac_p;
INSERT INTO ddl_dac_c VALUES (9, 1);
-- ALTER COLUMN TYPE converts the rows
ALTER TABLE ddl_dac_p ALTER COLUMN n TYPE integer;
ALTER TABLE ddl_dac_p ALTER COLUMN n TYPE integer USING n::integer;
SELECT id, n, n + 1 AS m FROM ddl_dac_p ORDER BY id;
ALTER TABLE ddl_dac_p ALTER COLUMN name TYPE varchar(1);
UPDATE ddl_dac_p SET name = 'cc' WHERE id = 3;
ALTER TABLE ddl_dac_p ALTER COLUMN name TYPE varchar(1) USING substr(name, 1, 1);
SELECT id, name FROM ddl_dac_p ORDER BY id;
-- a referenced key changes type only without the foreign key (pqlite: D9)
ALTER TABLE ddl_dac_c DROP CONSTRAINT ddl_dac_c_pid_fkey;
ALTER TABLE ddl_dac_p ALTER COLUMN id TYPE bigint;
INSERT INTO ddl_dac_p VALUES (1, 'z', 0);
INSERT INTO ddl_dac_p VALUES (4, 'd', 4);
INSERT INTO ddl_dac_c VALUES (4, 2);
SELECT pid, q FROM ddl_dac_c ORDER BY pid;
-- clean up
DROP TABLE ddl_dac_c, ddl_dac_p;
SELECT count(*) FROM pg_class WHERE relname LIKE 'ddl_dac%';
