-- serial, bigserial, smallserial columns: sequence, default, dependencies
CREATE TABLE ddl_serial_t (a serial, b bigserial PRIMARY KEY, c smallserial, d integer);
SELECT c.relname, c.relkind FROM pg_class c WHERE c.relname LIKE 'ddl_serial_t%' ORDER BY 1;
SELECT c.relname, t.typname, s.seqstart, s.seqmax, s.seqmin FROM pg_sequence s JOIN pg_class c ON c.oid = s.seqrelid JOIN pg_type t ON t.oid = s.seqtypid WHERE c.relname LIKE 'ddl_serial_t%' ORDER BY 1;
SELECT a.attname, t.typname, a.attnotnull, a.atthasdef FROM pg_attribute a JOIN pg_class c ON c.oid = a.attrelid JOIN pg_type t ON t.oid = a.atttypid WHERE c.relname = 'ddl_serial_t' AND a.attnum > 0 ORDER BY a.attnum;
SELECT s.relname, d.deptype, a.attname FROM pg_depend d JOIN pg_class s ON d.classid = 1259 AND d.objid = s.oid JOIN pg_class t ON d.refclassid = 1259 AND t.oid = d.refobjid JOIN pg_attribute a ON a.attrelid = t.oid AND a.attnum = d.refobjsubid WHERE t.relname = 'ddl_serial_t' AND s.relkind = 'S' ORDER BY 1, 2, 3;
SELECT a.attname, s.relname, d.deptype FROM pg_depend d JOIN pg_attrdef ad ON d.classid = 2604 AND d.objid = ad.oid JOIN pg_class t ON t.oid = ad.adrelid JOIN pg_attribute a ON a.attrelid = t.oid AND a.attnum = ad.adnum JOIN pg_class s ON d.refclassid = 1259 AND s.oid = d.refobjid AND s.relkind = 'S' WHERE t.relname = 'ddl_serial_t' ORDER BY 1, 2, 3;
SELECT con.conname, con.contype FROM pg_constraint con JOIN pg_class c ON c.oid = con.conrelid WHERE c.relname = 'ddl_serial_t' ORDER BY 1;
-- the sequence name avoids a taken name
CREATE SEQUENCE ddl_serial_u_a_seq;
CREATE TABLE ddl_serial_u (a serial);
SELECT c.relname FROM pg_class c WHERE c.relname LIKE 'ddl_serial_u%' ORDER BY 1;
-- in another schema
CREATE SCHEMA ddl_serial_s CREATE TABLE t (id serial);
SELECT c.relname, n.nspname FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace WHERE n.nspname = 'ddl_serial_s' ORDER BY 1;
-- errors
CREATE TABLE ddl_serial_e (a serial[]);
CREATE TABLE ddl_serial_e (a serial DEFAULT 1);
CREATE TABLE ddl_serial_e (a serial NULL);
SELECT count(*) FROM pg_class WHERE relname LIKE 'ddl_serial_e%';
-- dropping
DROP SEQUENCE ddl_serial_t_a_seq;
DROP SEQUENCE ddl_serial_t_a_seq CASCADE;
SELECT a.attname, a.atthasdef FROM pg_attribute a JOIN pg_class c ON c.oid = a.attrelid WHERE c.relname = 'ddl_serial_t' AND a.attnum > 0 ORDER BY a.attnum;
BEGIN;
CREATE TABLE ddl_serial_tx (a serial);
ROLLBACK;
SELECT count(*) FROM pg_class WHERE relname LIKE 'ddl_serial_tx%';
DROP TABLE ddl_serial_t;
SELECT count(*) FROM pg_class WHERE relname LIKE 'ddl_serial_t%';
DROP TABLE ddl_serial_u;
DROP SEQUENCE ddl_serial_u_a_seq;
DROP SCHEMA ddl_serial_s CASCADE;
SELECT count(*) FROM pg_class WHERE relname LIKE 'ddl_serial%';
SELECT count(*) FROM pg_sequence s LEFT JOIN pg_class c ON c.oid = s.seqrelid WHERE c.oid IS NULL;
