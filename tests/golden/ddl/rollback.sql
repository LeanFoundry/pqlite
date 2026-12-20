-- DDL in transaction blocks: commit, rollback and aborted transactions
BEGIN;
CREATE SCHEMA ddl_rb_s;
CREATE TABLE ddl_rb_s.t (a integer PRIMARY KEY, b text CHECK (b <> ''));
CREATE INDEX ddl_rb_i ON ddl_rb_s.t (b);
CREATE SEQUENCE ddl_rb_s.q;
CREATE VIEW ddl_rb_s.v AS SELECT a FROM ddl_rb_s.t;
COMMENT ON TABLE ddl_rb_s.t IS 'kept?';
SELECT c.relname, c.relkind FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace WHERE n.nspname = 'ddl_rb_s' ORDER BY 1;
ROLLBACK;
SELECT count(*) FROM pg_namespace WHERE nspname = 'ddl_rb_s';
SELECT count(*) FROM pg_class WHERE relname IN ('t', 'ddl_rb_i', 'q', 'v', 't_pkey') AND relnamespace NOT IN (SELECT oid FROM pg_namespace WHERE nspname LIKE 'pg_%' OR nspname = 'information_schema');
SELECT count(*) FROM pg_description d WHERE d.description = 'kept?';
-- committed DDL stays; a later rollback restores it
CREATE TABLE ddl_rb_t (a integer, b text);
BEGIN;
ALTER TABLE ddl_rb_t ADD COLUMN c integer, DROP COLUMN b;
ALTER TABLE ddl_rb_t RENAME TO ddl_rb_u;
CREATE INDEX ddl_rb_ti ON ddl_rb_u (a);
SELECT a.attname FROM pg_attribute a JOIN pg_class c ON c.oid = a.attrelid WHERE c.relname = 'ddl_rb_u' AND a.attnum > 0 AND NOT a.attisdropped ORDER BY a.attnum;
ROLLBACK;
SELECT c.relname, a.attname FROM pg_attribute a JOIN pg_class c ON c.oid = a.attrelid WHERE c.relname LIKE 'ddl_rb_%' AND a.attnum > 0 AND NOT a.attisdropped ORDER BY 1, a.attnum;
BEGIN;
DROP TABLE ddl_rb_t;
ROLLBACK;
SELECT count(*) FROM pg_class WHERE relname = 'ddl_rb_t';
-- an error aborts the block until ROLLBACK
BEGIN;
CREATE TABLE ddl_rb_x (a integer);
CREATE TABLE ddl_rb_x (a integer);
CREATE TABLE ddl_rb_y (a integer);
SELECT 1;
COMMIT;
SELECT count(*) FROM pg_class WHERE relname IN ('ddl_rb_x', 'ddl_rb_y');
BEGIN;
ALTER TABLE ddl_rb_t ADD COLUMN c integer;
ALTER TABLE ddl_rb_t ADD COLUMN c integer;
ROLLBACK;
SELECT a.attname FROM pg_attribute a JOIN pg_class c ON c.oid = a.attrelid WHERE c.relname = 'ddl_rb_t' AND a.attnum > 0 AND NOT a.attisdropped ORDER BY a.attnum;
-- a failed statement in a multi-statement string undoes the whole string
CREATE TABLE ddl_rb_m (a integer) \; CREATE TABLE ddl_rb_m (a integer);
SELECT count(*) FROM pg_class WHERE relname = 'ddl_rb_m';
-- clean up
DROP TABLE ddl_rb_t;
SELECT count(*) FROM pg_class WHERE relname LIKE 'ddl_rb%';
