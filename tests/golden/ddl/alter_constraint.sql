-- ALTER TABLE ADD/DROP CONSTRAINT and ALTER COLUMN TYPE on empty tables
CREATE TABLE ddl_acn_p (id integer, name text, code varchar(10));
CREATE TABLE ddl_acn_c (pid integer, note text, qty smallint);
-- ADD CONSTRAINT
ALTER TABLE ddl_acn_p ADD PRIMARY KEY (id);
ALTER TABLE ddl_acn_p ADD CONSTRAINT ddl_acn_name_uq UNIQUE (name);
ALTER TABLE ddl_acn_p ADD CHECK (length(code) > 1);
ALTER TABLE ddl_acn_c ADD CONSTRAINT ddl_acn_fk FOREIGN KEY (pid) REFERENCES ddl_acn_p ON DELETE CASCADE;
ALTER TABLE ddl_acn_c ADD CONSTRAINT ddl_acn_qty CHECK (qty >= 0), ADD UNIQUE (pid, note);
SELECT con.conname, con.contype, c.relname, ci.relname AS index, con.conkey, con.confkey, con.confdeltype FROM pg_constraint con JOIN pg_class c ON c.oid = con.conrelid LEFT JOIN pg_class ci ON ci.oid = con.conindid WHERE c.relname LIKE 'ddl_acn%' ORDER BY 1;
SELECT a.attname, a.attnotnull FROM pg_attribute a JOIN pg_class c ON c.oid = a.attrelid WHERE c.relname = 'ddl_acn_p' AND a.attnum > 0 ORDER BY a.attnum;
SELECT c.relname, c.relchecks, c.relhasindex FROM pg_class c WHERE c.relname IN ('ddl_acn_p', 'ddl_acn_c') ORDER BY 1;
-- ADD CONSTRAINT errors
ALTER TABLE ddl_acn_p ADD PRIMARY KEY (name);
ALTER TABLE ddl_acn_p ADD CONSTRAINT ddl_acn_name_uq UNIQUE (code);
ALTER TABLE ddl_acn_p ADD CONSTRAINT ddl_acn_p_pkey CHECK (id > 0);
ALTER TABLE ddl_acn_p ADD UNIQUE (nosuch);
ALTER TABLE ddl_acn_p ADD CHECK (nosuch > 0);
ALTER TABLE ddl_acn_p ADD CHECK (id > (SELECT 1));
ALTER TABLE ddl_acn_c ADD FOREIGN KEY (note) REFERENCES ddl_acn_p;
ALTER TABLE ddl_acn_c ADD FOREIGN KEY (pid) REFERENCES ddl_acn_p (code);
ALTER TABLE ddl_acn_c ADD FOREIGN KEY (pid) REFERENCES ddl_acn_nosuch;
ALTER TABLE ddl_acn_c ADD CONSTRAINT ddl_acn_nv CHECK (qty < 100) NOT VALID;
ALTER TABLE ddl_acn_c VALIDATE CONSTRAINT ddl_acn_qty;
SELECT count(*) FROM pg_constraint con JOIN pg_class c ON c.oid = con.conrelid WHERE c.relname LIKE 'ddl_acn%';
-- DROP CONSTRAINT
ALTER TABLE ddl_acn_p DROP CONSTRAINT ddl_acn_p_pkey;
ALTER TABLE ddl_acn_p DROP CONSTRAINT ddl_acn_p_pkey CASCADE;
SELECT con.conname FROM pg_constraint con JOIN pg_class c ON c.oid = con.conrelid WHERE c.relname LIKE 'ddl_acn%' ORDER BY 1;
SELECT relname FROM pg_class WHERE relname LIKE 'ddl_acn%' ORDER BY 1;
ALTER TABLE ddl_acn_c DROP CONSTRAINT ddl_acn_qty, DROP CONSTRAINT ddl_acn_c_pid_note_key;
ALTER TABLE ddl_acn_c DROP CONSTRAINT nosuch;
ALTER TABLE ddl_acn_c DROP CONSTRAINT IF EXISTS nosuch;
ALTER TABLE ddl_acn_p DROP CONSTRAINT ddl_acn_p_code_check;
SELECT c.relname, c.relchecks FROM pg_class c WHERE c.relname IN ('ddl_acn_p', 'ddl_acn_c') ORDER BY 1;
SELECT a.attname, a.attnotnull FROM pg_attribute a JOIN pg_class c ON c.oid = a.attrelid WHERE c.relname = 'ddl_acn_p' AND a.attnum > 0 ORDER BY a.attnum;
-- NOT NULL constraints by name
ALTER TABLE ddl_acn_p ADD CONSTRAINT ddl_acn_nn NOT NULL name;
SELECT con.conname, con.contype FROM pg_constraint con JOIN pg_class c ON c.oid = con.conrelid WHERE c.relname = 'ddl_acn_p' AND con.contype = 'n' ORDER BY 1;
ALTER TABLE ddl_acn_p DROP CONSTRAINT ddl_acn_nn;
SELECT a.attname, a.attnotnull FROM pg_attribute a JOIN pg_class c ON c.oid = a.attrelid WHERE c.relname = 'ddl_acn_p' AND a.attnum = 2 ORDER BY 1;
-- ALTER COLUMN TYPE
ALTER TABLE ddl_acn_p ADD PRIMARY KEY (id);
CREATE INDEX ddl_acn_p_lower ON ddl_acn_p (lower(name));
ALTER TABLE ddl_acn_p ALTER COLUMN id TYPE bigint;
ALTER TABLE ddl_acn_p ALTER code TYPE varchar(20), ALTER name SET DATA TYPE varchar(50);
ALTER TABLE ddl_acn_c ALTER COLUMN qty TYPE integer USING qty::integer;
ALTER TABLE ddl_acn_c ALTER COLUMN note TYPE integer USING length(note);
SELECT c.relname, a.attname, t.typname, a.atttypmod FROM pg_attribute a JOIN pg_class c ON c.oid = a.attrelid JOIN pg_type t ON t.oid = a.atttypid WHERE c.relname IN ('ddl_acn_p', 'ddl_acn_c') AND a.attnum > 0 AND NOT a.attisdropped ORDER BY 1, a.attnum;
SELECT ci.relname, i.indisprimary, i.indisunique FROM pg_index i JOIN pg_class ci ON ci.oid = i.indexrelid JOIN pg_class c ON c.oid = i.indrelid WHERE c.relname = 'ddl_acn_p' ORDER BY 1;
SELECT con.conname, con.conkey FROM pg_constraint con JOIN pg_class c ON c.oid = con.conrelid WHERE c.relname = 'ddl_acn_p' AND con.contype IN ('p', 'u', 'c') ORDER BY 1;
-- ALTER COLUMN TYPE errors
ALTER TABLE ddl_acn_p ALTER COLUMN name TYPE integer;
ALTER TABLE ddl_acn_p ALTER COLUMN name TYPE ddl_acn_nosuch_type;
ALTER TABLE ddl_acn_p ALTER COLUMN nosuch TYPE integer;
ALTER TABLE ddl_acn_p ALTER COLUMN ctid TYPE integer;
ALTER TABLE ddl_acn_c ALTER COLUMN qty TYPE integer USING nosuch;
CREATE VIEW ddl_acn_v AS SELECT id, name FROM ddl_acn_p;
ALTER TABLE ddl_acn_p ALTER COLUMN name TYPE text;
DROP VIEW ddl_acn_v;
ALTER TABLE ddl_acn_p ALTER COLUMN name TYPE text;
-- a default is converted with the column
ALTER TABLE ddl_acn_c ALTER COLUMN qty SET DEFAULT 5;
ALTER TABLE ddl_acn_c ALTER COLUMN qty TYPE bigint;
SELECT a.attname, a.atthasdef FROM pg_attribute a JOIN pg_class c ON c.oid = a.attrelid WHERE c.relname = 'ddl_acn_c' AND a.attname = 'qty' ORDER BY 1;
-- PRIMARY KEY with NOT NULL NO INHERIT
CREATE TABLE ddl_acn_x (a integer PRIMARY KEY NOT NULL NO INHERIT);
-- inside a transaction block
BEGIN;
ALTER TABLE ddl_acn_c ADD CONSTRAINT ddl_acn_tx CHECK (qty > 0);
ALTER TABLE ddl_acn_c ALTER COLUMN qty TYPE integer;
ALTER TABLE ddl_acn_p DROP CONSTRAINT ddl_acn_p_pkey CASCADE;
ROLLBACK;
SELECT con.conname, con.contype FROM pg_constraint con JOIN pg_class c ON c.oid = con.conrelid WHERE c.relname LIKE 'ddl_acn%' ORDER BY 1;
SELECT t.typname FROM pg_attribute a JOIN pg_class c ON c.oid = a.attrelid JOIN pg_type t ON t.oid = a.atttypid WHERE c.relname = 'ddl_acn_c' AND a.attname = 'qty' ORDER BY 1;
-- clean up
DROP TABLE ddl_acn_c, ddl_acn_p;
SELECT count(*) FROM pg_class WHERE relname LIKE 'ddl_acn%';
SELECT count(*) FROM pg_constraint con WHERE NOT EXISTS (SELECT 1 FROM pg_class c WHERE c.oid = con.conrelid) AND con.conrelid <> 0;
