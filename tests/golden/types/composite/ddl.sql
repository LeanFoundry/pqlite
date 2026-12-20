CREATE SCHEMA cs;
CREATE TYPE cs.cmd AS (instance_id text, aggregate_type text, revision int2, payload jsonb, enforce_owner boolean);
CREATE TYPE cs.cmd AS (a int);
CREATE TABLE cs.tbl (id int);
CREATE TYPE cs.tbl AS (a int);
CREATE INDEX tbl_id_idx ON cs.tbl (id);
CREATE TYPE cs.tbl_id_idx AS (a int);
CREATE TYPE cs.empty AS ();
CREATE TYPE cs.nested AS (c cs.cmd, n numeric(10,2), v varchar(5), arr int[]);
CREATE TYPE cs.collated AS (t text COLLATE "C");
SELECT t.typname, t.typtype, t.typcategory, t.typlen, t.typbyval, t.typalign, t.typstorage, t.typdelim,
       t.typinput::text, t.typoutput::text, t.typreceive::text, t.typsend::text, t.typtypmod, t.typcollation,
       c.relname, c.relkind, c.relnatts, c.relpersistence, c.relreplident, c.relam, c.relfilenode <> 0 AS has_file, c.relhasindex,
       a.typname AS array_name, a.typelem = t.oid AS elem_ok, a.typcategory AS array_cat
  FROM pg_type t JOIN pg_namespace n ON n.oid = t.typnamespace
  JOIN pg_class c ON c.oid = t.typrelid JOIN pg_type a ON a.oid = t.typarray
 WHERE n.nspname = 'cs' AND t.typtype = 'c' ORDER BY t.typname;
SELECT c.relname, a.attnum, a.attname, a.atttypid::regtype, a.atttypmod, a.attndims, a.attnotnull, a.attislocal, a.attcollation <> 0 AS has_coll
  FROM pg_attribute a JOIN pg_class c ON c.oid = a.attrelid JOIN pg_namespace n ON n.oid = c.relnamespace
 WHERE n.nspname = 'cs' AND c.relkind = 'c' ORDER BY 1, 2;
SELECT d.classid::regclass, d.objsubid, d.refclassid::regclass, d.refobjsubid, d.deptype
  FROM pg_depend d JOIN pg_type t ON d.objid = t.oid OR d.refobjid = t.oid
 WHERE t.typname = 'cmd' ORDER BY 1, 2, 3, 5;
SELECT typname, typarray <> 0 FROM pg_type WHERE typname = 'cmd'
   AND typnamespace = (SELECT oid FROM pg_namespace WHERE nspname = 'cs');
SELECT * FROM cs.cmd;
CREATE TABLE cs.uses (id int, c cs.cmd);
CREATE FUNCTION cs.f(x cs.cmd) RETURNS int LANGUAGE sql AS 'select 1';
DROP TYPE cs.cmd;
DROP TYPE cs.cmd CASCADE;
SELECT attname, attisdropped FROM pg_attribute WHERE attrelid = 'cs.uses'::regclass AND attnum > 0 ORDER BY attnum;
SELECT count(*) FROM pg_class WHERE relname = 'cmd';
SELECT count(*) FROM pg_type WHERE typname IN ('cmd', '_cmd');
DROP TYPE cs.tbl;
DROP TABLE cs.empty;
DROP TYPE IF EXISTS cs.nope;
DROP TYPE cs.nope;
DROP TYPE cs.empty, cs.collated;
ALTER TYPE cs.nested RENAME TO nested2;
SELECT relname FROM pg_class WHERE relname IN ('nested', 'nested2');
SELECT typname FROM pg_type WHERE typname IN ('nested', 'nested2', '_nested', '_nested2') ORDER BY 1;
CREATE TEMP TABLE keep (x int);
CREATE TYPE pg_temp.tt AS (a int);
SELECT c.relpersistence FROM pg_class c WHERE c.relname = 'tt';
DROP SCHEMA cs CASCADE;
CREATE TYPE ks AS (a serial);
CREATE TYPE ks AS (a bigserial);
CREATE TYPE ks_q AS (a int);
ALTER TABLE ks_q RENAME TO ks_r;
ALTER INDEX ks_q RENAME TO ks_r;
ALTER TABLE ks_q SET SCHEMA public;
