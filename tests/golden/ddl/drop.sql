-- DROP TABLE and DROP SCHEMA: catalog cleanup, RESTRICT and CASCADE, IF EXISTS, wrong kinds
CREATE TABLE ddl_drop_a (a integer NOT NULL DEFAULT 1 CHECK (a > 0), b text DEFAULT 'x', CONSTRAINT ddl_drop_a_ab CHECK (b <> ''));
SELECT oid AS a_oid, reltype AS a_type FROM pg_class WHERE relname = 'ddl_drop_a' \gset
SELECT typarray AS a_array FROM pg_type WHERE oid = :a_type \gset
DROP TABLE ddl_drop_a;
SELECT relname FROM pg_class WHERE relname = 'ddl_drop_a' ORDER BY 1;
SELECT count(*) FROM pg_attribute WHERE attrelid = :a_oid;
SELECT count(*) FROM pg_attrdef WHERE adrelid = :a_oid;
SELECT count(*) FROM pg_constraint WHERE conrelid = :a_oid;
SELECT count(*) FROM pg_type WHERE oid IN (:a_type, :a_array) OR typrelid = :a_oid;
SELECT count(*) FROM pg_depend WHERE objid IN (:a_oid, :a_type, :a_array) OR refobjid IN (:a_oid, :a_type, :a_array);
SELECT count(*) FROM pg_type WHERE typname IN ('ddl_drop_a', '_ddl_drop_a');
-- the name can be used again
CREATE TABLE ddl_drop_a (z text);
SELECT a.attname FROM pg_attribute a JOIN pg_class c ON c.oid = a.attrelid WHERE c.relname = 'ddl_drop_a' AND a.attnum > 0 ORDER BY a.attnum;
-- several names, IF EXISTS
CREATE TABLE ddl_drop_b (a integer);
CREATE TABLE ddl_drop_c (a integer);
DROP TABLE ddl_drop_a, ddl_drop_nosuch;
SELECT relname FROM pg_class WHERE relname IN ('ddl_drop_a', 'ddl_drop_b', 'ddl_drop_c') ORDER BY 1;
DROP TABLE IF EXISTS ddl_drop_a, ddl_drop_nosuch, ddl_drop_b;
DROP TABLE IF EXISTS ddl_drop_nosuch_s.t;
DROP TABLE IF EXISTS ddl_drop_nosuch_s.t, ddl_drop_c CASCADE;
SELECT relname FROM pg_class WHERE relname IN ('ddl_drop_a', 'ddl_drop_b', 'ddl_drop_c') ORDER BY 1;
DROP TABLE ddl_drop_nosuch;
DROP TABLE ddl_drop_nosuch_s.t;
DROP TABLE ddl_drop_a;
-- schemas: RESTRICT lists the dependents, CASCADE drops them
CREATE SCHEMA ddl_drop_s CREATE TABLE t2 (a integer CHECK (a > 0)) CREATE TABLE t1 (b text DEFAULT 'y');
DROP SCHEMA ddl_drop_s;
DROP SCHEMA ddl_drop_s RESTRICT;
DROP SCHEMA ddl_drop_s CASCADE;
SELECT nspname FROM pg_namespace WHERE nspname = 'ddl_drop_s' ORDER BY 1;
SELECT relname FROM pg_class WHERE relname IN ('t1', 't2') ORDER BY 1;
CREATE SCHEMA ddl_drop_s1 CREATE TABLE t (a integer);
DROP SCHEMA ddl_drop_s1 CASCADE;
CREATE SCHEMA ddl_drop_e;
DROP SCHEMA ddl_drop_e;
DROP SCHEMA ddl_drop_e;
DROP SCHEMA IF EXISTS ddl_drop_e;
CREATE SCHEMA ddl_drop_s2;
CREATE SCHEMA ddl_drop_s3 CREATE TABLE t (a integer);
DROP SCHEMA ddl_drop_s2, ddl_drop_s3;
DROP SCHEMA ddl_drop_s2, ddl_drop_s3 CASCADE;
SELECT nspname FROM pg_namespace WHERE nspname LIKE 'ddl_drop_s%' ORDER BY 1;
-- many dependents
CREATE SCHEMA ddl_drop_m CREATE TABLE t1 (a integer) CREATE TABLE t2 (a integer) CREATE TABLE t3 (a integer) CREATE TABLE t4 (a integer) CREATE TABLE t5 (a integer) CREATE TABLE t6 (a integer) CREATE TABLE t7 (a integer) CREATE TABLE t8 (a integer) CREATE TABLE t9 (a integer) CREATE TABLE t10 (a integer) CREATE TABLE t11 (a integer) CREATE TABLE t12 (a integer);
DROP SCHEMA ddl_drop_m;
DROP SCHEMA ddl_drop_m CASCADE;
-- notices follow client_min_messages
CREATE SCHEMA ddl_drop_q CREATE TABLE t (a integer);
SET client_min_messages = warning;
DROP SCHEMA ddl_drop_q CASCADE;
DROP TABLE IF EXISTS ddl_drop_nosuch;
RESET client_min_messages;
-- system objects
DROP SCHEMA pg_catalog;
DROP TABLE pg_class;
DROP TABLE pg_catalog.pg_class;
-- wrong kinds
CREATE TABLE ddl_drop_k (a integer);
DROP INDEX ddl_drop_k;
DROP SEQUENCE ddl_drop_k;
DROP VIEW ddl_drop_k;
DROP MATERIALIZED VIEW ddl_drop_k;
DROP FOREIGN TABLE ddl_drop_k;
DROP INDEX IF EXISTS ddl_drop_k;
DROP INDEX IF EXISTS ddl_drop_nosuch;
DROP SEQUENCE IF EXISTS ddl_drop_nosuch;
DROP VIEW IF EXISTS ddl_drop_nosuch;
DROP INDEX ddl_drop_nosuch;
DROP SEQUENCE ddl_drop_nosuch;
DROP VIEW ddl_drop_nosuch;
DROP TABLE pg_namespace_oid_index;
DROP TABLE ddl_drop_k;
-- inside a transaction block
CREATE TABLE ddl_drop_tx (a integer CHECK (a > 0));
BEGIN;
DROP TABLE ddl_drop_tx;
SELECT relname FROM pg_class WHERE relname = 'ddl_drop_tx' ORDER BY 1;
ROLLBACK;
SELECT relname FROM pg_class WHERE relname = 'ddl_drop_tx' ORDER BY 1;
SELECT con.conname FROM pg_constraint con JOIN pg_class c ON c.oid = con.conrelid WHERE c.relname = 'ddl_drop_tx' ORDER BY 1;
BEGIN;
DROP TABLE ddl_drop_tx;
CREATE TABLE ddl_drop_tx (b text);
COMMIT;
SELECT a.attname FROM pg_attribute a JOIN pg_class c ON c.oid = a.attrelid WHERE c.relname = 'ddl_drop_tx' AND a.attnum > 0 ORDER BY a.attnum;
DROP TABLE ddl_drop_tx;
