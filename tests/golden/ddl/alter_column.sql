-- ALTER TABLE ADD COLUMN, DROP COLUMN, SET/DROP NOT NULL on empty tables; dependents of dropped columns
CREATE TABLE ddl_alc_t (a integer PRIMARY KEY, b text);
-- ADD COLUMN
ALTER TABLE ddl_alc_t ADD COLUMN c integer;
ALTER TABLE ddl_alc_t ADD d text DEFAULT 'x' NOT NULL;
ALTER TABLE ddl_alc_t ADD COLUMN e bigint CONSTRAINT ddl_alc_e_check CHECK (e > 0), ADD COLUMN f serial;
SELECT a.attnum, a.attname, t.typname, a.attnotnull, a.atthasdef FROM pg_attribute a JOIN pg_class c ON c.oid = a.attrelid JOIN pg_type t ON t.oid = a.atttypid WHERE c.relname = 'ddl_alc_t' AND a.attnum > 0 ORDER BY a.attnum;
SELECT c.relnatts, c.relchecks FROM pg_class c WHERE c.relname = 'ddl_alc_t' ORDER BY 1;
SELECT con.conname, con.contype FROM pg_constraint con JOIN pg_class c ON c.oid = con.conrelid WHERE c.relname = 'ddl_alc_t' ORDER BY 1;
SELECT relname, relkind FROM pg_class WHERE relname LIKE 'ddl_alc%' ORDER BY 1;
SELECT * FROM ddl_alc_t;
ALTER TABLE ddl_alc_t ADD COLUMN IF NOT EXISTS c integer;
ALTER TABLE ddl_alc_t ADD COLUMN IF NOT EXISTS g text, ADD COLUMN IF NOT EXISTS b integer;
ALTER TABLE IF EXISTS ddl_alc_nosuch ADD COLUMN x integer;
-- ADD COLUMN errors
ALTER TABLE ddl_alc_t ADD COLUMN c integer;
ALTER TABLE ddl_alc_t ADD COLUMN xmin integer;
ALTER TABLE ddl_alc_t ADD COLUMN h ddl_alc_nosuch_type;
ALTER TABLE ddl_alc_t ADD COLUMN h integer DEFAULT a;
ALTER TABLE ddl_alc_t ADD COLUMN h integer DEFAULT 'abc';
ALTER TABLE ddl_alc_t ADD COLUMN h integer CHECK (h > nosuch);
ALTER TABLE ddl_alc_t ADD COLUMN h integer, ADD COLUMN h text;
ALTER TABLE ddl_alc_nosuch ADD COLUMN x integer;
SELECT count(*) FROM pg_attribute a JOIN pg_class c ON c.oid = a.attrelid WHERE c.relname = 'ddl_alc_t' AND a.attname = 'h';
-- SET NOT NULL, DROP NOT NULL
ALTER TABLE ddl_alc_t ALTER COLUMN b SET NOT NULL;
ALTER TABLE ddl_alc_t ALTER COLUMN b SET NOT NULL;
ALTER TABLE ddl_alc_t ALTER c SET NOT NULL, ALTER d DROP NOT NULL;
SELECT a.attname, a.attnotnull FROM pg_attribute a JOIN pg_class c ON c.oid = a.attrelid WHERE c.relname = 'ddl_alc_t' AND a.attnum > 0 ORDER BY a.attnum;
SELECT con.conname, con.contype FROM pg_constraint con JOIN pg_class c ON c.oid = con.conrelid WHERE c.relname = 'ddl_alc_t' AND con.contype = 'n' ORDER BY 1;
ALTER TABLE ddl_alc_t ALTER COLUMN c DROP NOT NULL;
ALTER TABLE ddl_alc_t ALTER COLUMN c DROP NOT NULL;
ALTER TABLE ddl_alc_t ALTER COLUMN a DROP NOT NULL;
ALTER TABLE ddl_alc_t ALTER COLUMN nosuch SET NOT NULL;
ALTER TABLE ddl_alc_t ALTER COLUMN ctid DROP NOT NULL;
SELECT a.attname, a.attnotnull FROM pg_attribute a JOIN pg_class c ON c.oid = a.attrelid WHERE c.relname = 'ddl_alc_t' AND a.attnum > 0 ORDER BY a.attnum;
-- DROP COLUMN
ALTER TABLE ddl_alc_t DROP COLUMN g;
SELECT a.attnum, a.attname, a.attisdropped, a.atttypid = 0 AS no_type, a.attnotnull, a.atthasdef FROM pg_attribute a JOIN pg_class c ON c.oid = a.attrelid WHERE c.relname = 'ddl_alc_t' AND a.attnum > 0 ORDER BY a.attnum;
ALTER TABLE ddl_alc_t ADD COLUMN g integer;
SELECT a.attnum, a.attname FROM pg_attribute a JOIN pg_class c ON c.oid = a.attrelid WHERE c.relname = 'ddl_alc_t' AND a.attnum > 0 AND NOT a.attisdropped ORDER BY a.attnum;
SELECT c.relnatts FROM pg_class c WHERE c.relname = 'ddl_alc_t' ORDER BY 1;
SELECT * FROM ddl_alc_t;
-- dropping a column takes its index, CHECK, NOT NULL constraint, default and owned sequence along
ALTER TABLE ddl_alc_t DROP COLUMN e, DROP COLUMN f;
SELECT con.conname, con.contype FROM pg_constraint con JOIN pg_class c ON c.oid = con.conrelid WHERE c.relname = 'ddl_alc_t' ORDER BY 1;
SELECT c.relchecks FROM pg_class c WHERE c.relname = 'ddl_alc_t' ORDER BY 1;
SELECT relname, relkind FROM pg_class WHERE relname LIKE 'ddl_alc%' ORDER BY 1;
SELECT count(*) FROM pg_attrdef ad JOIN pg_class c ON c.oid = ad.adrelid WHERE c.relname = 'ddl_alc_t';
CREATE INDEX ddl_alc_bc ON ddl_alc_t (b, c);
ALTER TABLE ddl_alc_t DROP COLUMN c;
SELECT relname FROM pg_class WHERE relname = 'ddl_alc_bc' ORDER BY 1;
ALTER TABLE ddl_alc_t DROP COLUMN a;
SELECT relname FROM pg_class WHERE relname LIKE 'ddl_alc%' ORDER BY 1;
-- DROP COLUMN errors and IF EXISTS
ALTER TABLE ddl_alc_t DROP COLUMN nosuch;
ALTER TABLE ddl_alc_t DROP COLUMN IF EXISTS nosuch;
ALTER TABLE ddl_alc_t DROP COLUMN ctid;
ALTER TABLE ddl_alc_t DROP COLUMN c;
ALTER TABLE ddl_alc_t DROP COLUMN b, DROP COLUMN b;
SELECT a.attname FROM pg_attribute a JOIN pg_class c ON c.oid = a.attrelid WHERE c.relname = 'ddl_alc_t' AND a.attnum > 0 AND NOT a.attisdropped ORDER BY a.attnum;
-- views and foreign keys on a column
CREATE TABLE ddl_alc_p (id integer PRIMARY KEY, x text, y text, w text);
CREATE TABLE ddl_alc_f (pid integer REFERENCES ddl_alc_p, z text);
CREATE VIEW ddl_alc_v AS SELECT id, x FROM ddl_alc_p;
ALTER TABLE ddl_alc_p DROP COLUMN x;
ALTER TABLE ddl_alc_p DROP COLUMN id;
ALTER TABLE ddl_alc_p DROP COLUMN y;
SELECT id, x FROM ddl_alc_v;
ALTER VIEW ddl_alc_v DROP COLUMN id;
ALTER TABLE ddl_alc_v ADD COLUMN q integer;
ALTER TABLE ddl_alc_v ALTER COLUMN id SET NOT NULL;
ALTER TABLE ddl_alc_p DROP COLUMN x CASCADE;
SELECT relname FROM pg_class WHERE relname = 'ddl_alc_v' ORDER BY 1;
ALTER TABLE ddl_alc_p DROP COLUMN id CASCADE;
SELECT con.conname FROM pg_constraint con JOIN pg_class c ON c.oid = con.conrelid WHERE c.relname IN ('ddl_alc_p', 'ddl_alc_f') ORDER BY 1;
SELECT a.attname FROM pg_attribute a JOIN pg_class c ON c.oid = a.attrelid WHERE c.relname = 'ddl_alc_f' AND a.attnum > 0 AND NOT a.attisdropped ORDER BY a.attnum;
-- a column of a dropped table's row type
CREATE TABLE ddl_alc_r (n integer);
CREATE TABLE ddl_alc_u (r ddl_alc_r, k integer);
CREATE TABLE ddl_alc_w (r ddl_alc_r, k integer);
DROP TABLE ddl_alc_r;
DROP TABLE ddl_alc_r CASCADE;
SELECT a.attname, a.attisdropped FROM pg_attribute a JOIN pg_class c ON c.oid = a.attrelid WHERE c.relname = 'ddl_alc_u' AND a.attnum > 0 ORDER BY a.attnum;
CREATE TABLE ddl_alc_r (n integer);
ALTER TABLE ddl_alc_u ADD COLUMN r2 ddl_alc_r;
DROP TABLE ddl_alc_r, ddl_alc_u;
CREATE TABLE ddl_alc_r (n integer);
CREATE TABLE ddl_alc_u (r ddl_alc_r, k integer);
DROP TABLE ddl_alc_u, ddl_alc_r;
SELECT relname FROM pg_class WHERE relname IN ('ddl_alc_r', 'ddl_alc_u') ORDER BY 1;
-- inside a transaction block
BEGIN;
ALTER TABLE ddl_alc_w ADD COLUMN tx integer DEFAULT 1;
ALTER TABLE ddl_alc_w DROP COLUMN k;
ALTER TABLE ddl_alc_w ALTER tx SET NOT NULL;
ROLLBACK;
SELECT a.attname, a.attisdropped, a.attnotnull FROM pg_attribute a JOIN pg_class c ON c.oid = a.attrelid WHERE c.relname = 'ddl_alc_w' AND a.attnum > 0 ORDER BY a.attnum;
SELECT * FROM ddl_alc_w;
-- clean up
DROP TABLE ddl_alc_t, ddl_alc_p, ddl_alc_f, ddl_alc_w;
SELECT count(*) FROM pg_class WHERE relname LIKE 'ddl_alc%';
SELECT count(*) FROM pg_attrdef ad WHERE NOT EXISTS (SELECT 1 FROM pg_class c WHERE c.oid = ad.adrelid);
SELECT count(*) FROM pg_depend d WHERE d.classid = 2604 AND NOT EXISTS (SELECT 1 FROM pg_attrdef ad WHERE ad.oid = d.objid);
