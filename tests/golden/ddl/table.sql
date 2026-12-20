-- CREATE TABLE: plain tables, their catalog rows, names and errors
CREATE TABLE ddl_table_a (a integer NOT NULL, b text DEFAULT 'x', c varchar(5) CHECK (length(c) > 1), d char(3), e integer[], CONSTRAINT ddl_table_a_pos CHECK (a > 0 AND d <> 'x'));
CREATE TABLE ddl_table_a (a integer);
CREATE TABLE IF NOT EXISTS ddl_table_a (a integer);
-- pg_class, pg_attribute
SELECT c.relname, c.relkind, c.relpersistence, c.relnatts, c.relchecks, c.relhasindex, c.relispopulated FROM pg_class c WHERE c.relname = 'ddl_table_a' ORDER BY 1;
SELECT a.attnum, a.attname, t.typname, a.atttypmod, a.attnotnull, a.atthasdef, a.attndims, a.attislocal, a.attisdropped FROM pg_attribute a JOIN pg_class c ON c.oid = a.attrelid JOIN pg_type t ON t.oid = a.atttypid WHERE c.relname = 'ddl_table_a' AND a.attnum > 0 ORDER BY a.attnum;
SELECT a.attnum, a.attname, t.typname, a.attlen, a.attbyval, a.attalign, a.attstorage, a.attnotnull, a.attislocal FROM pg_attribute a JOIN pg_class c ON c.oid = a.attrelid JOIN pg_type t ON t.oid = a.atttypid WHERE c.relname = 'ddl_table_a' AND a.attnum < 0 ORDER BY a.attnum DESC;
-- pg_type: the row type and the array type
SELECT t.typname, t.typtype, t.typcategory, t.typlen, t.typbyval, t.typisdefined, t.typdelim, t.typalign, t.typstorage, n.nspname FROM pg_type t JOIN pg_namespace n ON n.oid = t.typnamespace WHERE t.typname IN ('ddl_table_a', '_ddl_table_a') ORDER BY t.typtype;
SELECT t.typname, c.relname FROM pg_type t JOIN pg_class c ON c.oid = t.typrelid WHERE t.typname = 'ddl_table_a' ORDER BY 1;
SELECT c.relname, t.typname FROM pg_class c JOIN pg_type t ON t.oid = c.reltype WHERE c.relname = 'ddl_table_a' ORDER BY 1;
SELECT t.typname, e.typname AS elem, e.typarray = t.oid AS is_array_of FROM pg_type t JOIN pg_type e ON e.oid = t.typelem WHERE t.typname = '_ddl_table_a' ORDER BY 1;
-- pg_attrdef, pg_constraint
SELECT a.attname, ad.adnum FROM pg_attrdef ad JOIN pg_class c ON c.oid = ad.adrelid JOIN pg_attribute a ON a.attrelid = c.oid AND a.attnum = ad.adnum WHERE c.relname = 'ddl_table_a' ORDER BY ad.adnum;
SELECT con.conname, con.contype, con.condeferrable, con.convalidated, con.conislocal, con.connoinherit, con.coninhcount FROM pg_constraint con JOIN pg_class c ON c.oid = con.conrelid WHERE c.relname = 'ddl_table_a' ORDER BY con.conname;
-- pg_depend, without the OIDs
SELECT d.deptype, d.refobjsubid, n.nspname FROM pg_depend d JOIN pg_class c ON d.classid = 1259 AND d.objid = c.oid JOIN pg_namespace n ON d.refclassid = 2615 AND n.oid = d.refobjid WHERE c.relname = 'ddl_table_a' ORDER BY 1, 2, 3;
SELECT t.typname, d.deptype, c.relname, e.typname AS ref_type FROM pg_depend d JOIN pg_type t ON d.classid = 1247 AND d.objid = t.oid LEFT JOIN pg_class c ON d.refclassid = 1259 AND c.oid = d.refobjid LEFT JOIN pg_type e ON d.refclassid = 1247 AND e.oid = d.refobjid WHERE t.typname IN ('ddl_table_a', '_ddl_table_a') ORDER BY 1, 2, 3, 4;
SELECT con.conname, d.deptype, d.refobjsubid FROM pg_depend d JOIN pg_constraint con ON d.classid = 2606 AND d.objid = con.oid JOIN pg_class c ON c.oid = con.conrelid WHERE c.relname = 'ddl_table_a' AND d.refclassid = 1259 ORDER BY 1, 2, 3;
SELECT a.attname, d.deptype FROM pg_depend d JOIN pg_attrdef ad ON d.classid = 2604 AND d.objid = ad.oid JOIN pg_class c ON c.oid = ad.adrelid JOIN pg_attribute a ON a.attrelid = c.oid AND a.attnum = ad.adnum WHERE c.relname = 'ddl_table_a' AND d.refclassid = 1259 ORDER BY 1, 2;
-- a NULL default is no default
CREATE TABLE ddl_table_dflt (a integer DEFAULT NULL, b integer DEFAULT 1 + 1, c text DEFAULT 'x'::text, d integer);
SELECT a.attname, a.atthasdef FROM pg_attribute a JOIN pg_class c ON c.oid = a.attrelid WHERE c.relname = 'ddl_table_dflt' AND a.attnum > 0 ORDER BY a.attnum;
SELECT ad.adnum FROM pg_attrdef ad JOIN pg_class c ON c.oid = ad.adrelid WHERE c.relname = 'ddl_table_dflt' ORDER BY 1;
-- constraint names
CREATE TABLE ddl_table_names (a integer CHECK (a > 0), b integer CHECK (a > b), c integer CHECK (c > 0) CHECK (c < 9), d integer CHECK (true) NOT NULL, e integer CONSTRAINT ddl_table_names_e_nn NOT NULL);
SELECT con.conname, con.contype FROM pg_constraint con JOIN pg_class c ON c.oid = con.conrelid WHERE c.relname = 'ddl_table_names' ORDER BY 1;
CREATE TABLE ddl_table_other (a integer, CONSTRAINT ddl_table_names2_a_check CHECK (a > 0));
CREATE TABLE ddl_table_names2 (a integer CHECK (a > 0));
SELECT con.conname FROM pg_constraint con JOIN pg_class c ON c.oid = con.conrelid WHERE c.relname IN ('ddl_table_names2', 'ddl_table_other') ORDER BY 1;
CREATE TABLE ddl_table_lllllllllllllllllllllllllllllllllllllllllllllllll (a integer CHECK (a > 0), b integer NOT NULL);
SELECT con.conname, length(con.conname) AS len FROM pg_constraint con JOIN pg_class c ON c.oid = con.conrelid WHERE c.relname = 'ddl_table_lllllllllllllllllllllllllllllllllllllllllllllllll' ORDER BY 1;
-- a check on several columns
CREATE TABLE ddl_table_chk (a integer, b integer, c integer, CHECK (c > b AND b > a));
SELECT con.conname, con.contype FROM pg_constraint con JOIN pg_class c ON c.oid = con.conrelid WHERE c.relname = 'ddl_table_chk' ORDER BY 1;
-- UNLOGGED, USING heap, TABLESPACE pg_default
CREATE UNLOGGED TABLE ddl_table_u (a integer);
CREATE TABLE ddl_table_am (a integer) USING heap TABLESPACE pg_default;
SELECT c.relname, c.relpersistence, c.reltablespace FROM pg_class c WHERE c.relname IN ('ddl_table_u', 'ddl_table_am') ORDER BY 1;
-- in a schema, and as an element of CREATE SCHEMA
CREATE SCHEMA ddl_table_s CREATE TABLE t2 (b integer) CREATE TABLE t1 (a integer CHECK (a > 0), b text);
CREATE TABLE ddl_table_s.t3 (a integer);
SELECT n.nspname, c.relname, c.relnatts FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace WHERE n.nspname = 'ddl_table_s' ORDER BY 2;
SELECT con.conname, n.nspname FROM pg_constraint con JOIN pg_namespace n ON n.oid = con.connamespace WHERE n.nspname = 'ddl_table_s' ORDER BY 1;
-- inside a transaction block
BEGIN;
CREATE TABLE ddl_table_tx (a integer NOT NULL CHECK (a > 0));
SELECT relname FROM pg_class WHERE relname = 'ddl_table_tx';
ROLLBACK;
SELECT relname FROM pg_class WHERE relname = 'ddl_table_tx';
SELECT typname FROM pg_type WHERE typname IN ('ddl_table_tx', '_ddl_table_tx') ORDER BY 1;
SELECT conname FROM pg_constraint WHERE conname LIKE 'ddl_table_tx%' ORDER BY 1;
BEGIN;
CREATE TABLE ddl_table_tx (a integer);
CREATE TABLE ddl_table_tx (b integer);
SELECT 1;
ROLLBACK;
BEGIN;
CREATE TABLE ddl_table_tx2 (a integer);
COMMIT;
SELECT relname FROM pg_class WHERE relname = 'ddl_table_tx2';
-- an array type name that a new table takes
CREATE TABLE ddl_table_mv (a integer);
CREATE TABLE _ddl_table_mv (a integer);
SELECT t.typname, t.typtype, t.typcategory FROM pg_type t WHERE t.typname LIKE '%ddl_table_mv' ORDER BY 1;
-- not-null names, table-level NOT NULL, NOT ENFORCED, tableoid, storage options, collations
CREATE TABLE ddl_table_nn (a int NOT NULL CONSTRAINT ddl_table_nn_foo NOT NULL, b int, c int, NOT NULL b, CONSTRAINT ddl_table_nn_c NOT NULL c, NOT NULL a);
SELECT con.conname, con.contype, a.attname FROM pg_constraint con JOIN pg_class c ON c.oid = con.conrelid JOIN pg_attribute a ON a.attrelid = c.oid AND a.attnum = ANY (con.conkey) WHERE c.relname = 'ddl_table_nn' ORDER BY 1;
SELECT a.attname, a.attnotnull FROM pg_attribute a JOIN pg_class c ON c.oid = a.attrelid WHERE c.relname = 'ddl_table_nn' AND a.attnum > 0 ORDER BY a.attnum;
CREATE TABLE ddl_table_ne (a int CHECK (a > 0) NOT ENFORCED, b int CONSTRAINT ddl_table_ne_b CHECK (b > 0) ENFORCED, c int CHECK (tableoid > 0));
SELECT con.conname, con.conenforced, con.convalidated FROM pg_constraint con JOIN pg_class c ON c.oid = con.conrelid WHERE c.relname = 'ddl_table_ne' ORDER BY 1;
CREATE TABLE ddl_table_ro (a int) WITH (fillfactor = 70, autovacuum_enabled = false);
SELECT c.relname, c.reloptions, c.relreplident, c.relfilenode = c.oid AS own_file FROM pg_class c WHERE c.relname IN ('ddl_table_ro', 'ddl_table_a') ORDER BY 1;
CREATE TABLE ddl_table_co (a text COLLATE "C", b text COLLATE "default", c varchar(3) COLLATE "POSIX", d int);
SELECT a.attname, co.collname FROM pg_attribute a JOIN pg_class c ON c.oid = a.attrelid LEFT JOIN pg_collation co ON co.oid = a.attcollation WHERE c.relname = 'ddl_table_co' AND a.attnum > 0 ORDER BY a.attnum;
-- errors
CREATE TABLE ddl_table_e (a int, a text);
CREATE TABLE ddl_table_e (ctid int);
CREATE TABLE ddl_table_e (a int, b nosuchtype);
CREATE TABLE ddl_table_nosuch.t (a int);
CREATE TABLE pg_catalog.ddl_table_e (a int);
CREATE TABLE ddl_table_e (a anyelement);
CREATE TABLE ddl_table_e (a int DEFAULT 1 DEFAULT 2);
CREATE TABLE ddl_table_e (a int NULL NOT NULL);
CREATE TABLE ddl_table_e (a int NOT NULL NULL);
CREATE TABLE ddl_table_e (a int, CONSTRAINT c CHECK (a > 0), CONSTRAINT c CHECK (a < 9));
CREATE TABLE ddl_table_e (a int, CHECK (b > 0));
CREATE TABLE ddl_table_e (a int, CHECK (a));
CREATE TABLE ddl_table_e (a int DEFAULT now());
CREATE TABLE ddl_table_e (a int, b int DEFAULT a);
CREATE TABLE ddl_table_e (a int DEFAULT (SELECT 1));
CREATE TABLE ddl_table_e (a int CHECK (a > (SELECT 1)));
CREATE TABLE ddl_table_e (a int DEFAULT sum(1));
CREATE TABLE ddl_table_e (a int CHECK (sum(a) > 0));
CREATE TABLE ddl_table_e (a int CHECK (ctid IS NOT NULL));
CREATE TABLE ddl_table_e (a int CHECK (xmin IS NOT NULL));
CREATE TABLE ddl_table_e (a int CHECK (other.a > 0));
CREATE TABLE ddl_table_e (a int DEFAULT 'x');
CREATE TABLE ddl_table_e (a int) TABLESPACE ddl_table_nosuch;
CREATE TABLE ddl_table_e (a int) TABLESPACE pg_global;
CREATE TABLE ddl_table_e (a int) ON COMMIT DROP;
CREATE TABLE otherdb.public.ddl_table_e (a int);
CREATE TABLE ddl_table_e (a int CONSTRAINT x NOT NULL CONSTRAINT y NOT NULL);
CREATE TABLE ddl_table_e (a int, NOT NULL b);
CREATE TABLE ddl_table_e (a int CHECK (a > 0) DEFERRABLE);
CREATE TABLE ddl_table_e (a int DEFERRABLE);
CREATE TABLE ddl_table_e (a int NOT NULL ENFORCED);
CREATE TABLE ddl_table_e (a int NOT NULL NOT ENFORCED);
CREATE TABLE ddl_table_e (a int CHECK (a IN (SELECT 1)));
CREATE TABLE ddl_table_e (a int) USING btree;
CREATE TABLE ddl_table_e (a int) USING ddl_table_nosuch;
CREATE TABLE ddl_table_e (a int) WITH (ddl_table_nosuch = 1);
CREATE TABLE ddl_table_e (a int) WITH (fillfactor = 5);
CREATE TABLE ddl_table_e (a int) WITH (fillfactor = 'x');
CREATE TABLE ddl_table_e (a int COLLATE "C");
CREATE TABLE ddl_table_e (a text COLLATE ddl_table_nosuch);
SELECT relname FROM pg_class WHERE relname LIKE 'ddl_table_e%' ORDER BY 1;
SELECT relname FROM pg_class WHERE relname LIKE 'ddl_table_nosuch%' ORDER BY 1;
-- clean up
DROP TABLE ddl_table_a, ddl_table_am, ddl_table_chk, ddl_table_co, ddl_table_dflt, ddl_table_lllllllllllllllllllllllllllllllllllllllllllllllll, ddl_table_mv, _ddl_table_mv, ddl_table_names, ddl_table_names2, ddl_table_ne, ddl_table_nn, ddl_table_other, ddl_table_ro, ddl_table_tx2, ddl_table_u;
DROP SCHEMA ddl_table_s CASCADE;
SELECT count(*) FROM pg_class WHERE relname LIKE '%ddl_table%';
SELECT count(*) FROM pg_type WHERE typname LIKE '%ddl_table%';
