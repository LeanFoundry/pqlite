-- CREATE/ALTER/DROP SEQUENCE, nextval, currval, lastval, setval, regclass
CREATE SEQUENCE ddl_seq_a;
SELECT nextval('ddl_seq_a'), nextval('ddl_seq_a'), currval('ddl_seq_a'), lastval();
SELECT last_value, is_called FROM ddl_seq_a;
SELECT c.relkind, c.relnatts, c.relpersistence, c.relhasindex FROM pg_class c WHERE c.relname = 'ddl_seq_a' ORDER BY 1;
SELECT a.attnum, a.attname, t.typname, a.attnotnull FROM pg_attribute a JOIN pg_class c ON c.oid = a.attrelid JOIN pg_type t ON t.oid = a.atttypid WHERE c.relname = 'ddl_seq_a' AND a.attnum > 0 ORDER BY a.attnum;
SELECT t.typname, s.seqstart, s.seqincrement, s.seqmax, s.seqmin, s.seqcache, s.seqcycle FROM pg_sequence s JOIN pg_class c ON c.oid = s.seqrelid JOIN pg_type t ON t.oid = s.seqtypid WHERE c.relname = 'ddl_seq_a' ORDER BY 1;
SELECT count(*) FROM pg_type WHERE typname IN ('ddl_seq_a', '_ddl_seq_a');
SELECT d.deptype, n.nspname FROM pg_depend d JOIN pg_class c ON d.classid = 1259 AND d.objid = c.oid JOIN pg_namespace n ON d.refclassid = 2615 AND n.oid = d.refobjid WHERE c.relname = 'ddl_seq_a' ORDER BY 1, 2;
-- options
CREATE SEQUENCE ddl_seq_b AS smallint INCREMENT BY -2 MINVALUE -10 MAXVALUE 10 START WITH 5 CACHE 1 CYCLE;
SELECT nextval('ddl_seq_b') FROM (VALUES (1), (2), (3), (4), (5), (6), (7), (8), (9), (10), (11), (12)) v(x);
SELECT t.typname, s.seqstart, s.seqincrement, s.seqmax, s.seqmin, s.seqcache, s.seqcycle FROM pg_sequence s JOIN pg_class c ON c.oid = s.seqrelid JOIN pg_type t ON t.oid = s.seqtypid WHERE c.relname = 'ddl_seq_b' ORDER BY 1;
CREATE SEQUENCE ddl_seq_c MAXVALUE 2;
SELECT nextval('ddl_seq_c');
SELECT nextval('ddl_seq_c');
SELECT nextval('ddl_seq_c');
CREATE SEQUENCE ddl_seq_d AS integer INCREMENT -1;
SELECT t.typname, s.seqstart, s.seqmax, s.seqmin FROM pg_sequence s JOIN pg_class c ON c.oid = s.seqrelid JOIN pg_type t ON t.oid = s.seqtypid WHERE c.relname = 'ddl_seq_d' ORDER BY 1;
SELECT currval('ddl_seq_d');
SELECT nextval('ddl_seq_d'), currval('ddl_seq_d'), lastval();
-- setval
SELECT setval('ddl_seq_a', 100);
SELECT nextval('ddl_seq_a');
SELECT setval('ddl_seq_a', 100, false);
SELECT nextval('ddl_seq_a');
SELECT last_value, is_called FROM ddl_seq_a;
SELECT setval('ddl_seq_c', 0);
SELECT setval('ddl_seq_c', 3);
-- ALTER SEQUENCE
ALTER SEQUENCE ddl_seq_a INCREMENT BY 10 RESTART WITH 1000;
SELECT nextval('ddl_seq_a'), nextval('ddl_seq_a');
ALTER SEQUENCE ddl_seq_a RESTART;
SELECT nextval('ddl_seq_a');
ALTER SEQUENCE ddl_seq_a MAXVALUE 50 NO CYCLE START 7;
SELECT s.seqstart, s.seqincrement, s.seqmax, s.seqcycle FROM pg_sequence s JOIN pg_class c ON c.oid = s.seqrelid WHERE c.relname = 'ddl_seq_a' ORDER BY 1;
ALTER SEQUENCE ddl_seq_a AS smallint;
ALTER SEQUENCE ddl_seq_a MINVALUE 60;
ALTER SEQUENCE ddl_seq_nosuch RESTART;
ALTER SEQUENCE IF EXISTS ddl_seq_nosuch RESTART;
-- not transactional
BEGIN;
SELECT nextval('ddl_seq_a');
ROLLBACK;
SELECT nextval('ddl_seq_a'), currval('ddl_seq_a');
BEGIN;
CREATE SEQUENCE ddl_seq_tx;
SELECT nextval('ddl_seq_tx');
ROLLBACK;
SELECT count(*) FROM pg_class WHERE relname = 'ddl_seq_tx';
SELECT nextval('ddl_seq_tx');
-- errors
CREATE SEQUENCE ddl_seq_a;
CREATE SEQUENCE IF NOT EXISTS ddl_seq_a;
CREATE SEQUENCE ddl_seq_e INCREMENT 0;
CREATE SEQUENCE ddl_seq_e MINVALUE 10 MAXVALUE 5;
CREATE SEQUENCE ddl_seq_e START 0;
CREATE SEQUENCE ddl_seq_e START 20 MAXVALUE 10;
CREATE SEQUENCE ddl_seq_e AS text;
CREATE SEQUENCE ddl_seq_e AS smallint MAXVALUE 100000;
CREATE SEQUENCE ddl_seq_e CACHE 0;
CREATE SEQUENCE ddl_seq_e INCREMENT 1 INCREMENT 2;
SELECT nextval('ddl_seq_nosuch');
SELECT nextval('pg_class');
SELECT currval('ddl_seq_nosuch');
SELECT setval('ddl_seq_nosuch', 1);
SELECT count(*) FROM pg_class WHERE relname LIKE 'ddl_seq_e%';
-- regclass
SELECT 'ddl_seq_a'::regclass, 'pg_class'::regclass, 'pg_catalog.pg_class'::regclass, '"ddl_seq_a"'::regclass;
SELECT 'ddl_seq_nosuch'::regclass;
SELECT 'ddl_seq_nosuch_s.x'::regclass;
CREATE SCHEMA ddl_seq_s;
CREATE SEQUENCE ddl_seq_s.q;
SELECT 'ddl_seq_s.q'::regclass, nextval('ddl_seq_s.q');
SELECT c.relname FROM pg_class c WHERE c.oid = 'ddl_seq_s.q'::regclass ORDER BY 1;
-- OWNED BY
CREATE TABLE ddl_seq_t (a integer, b text);
ALTER SEQUENCE ddl_seq_a OWNED BY ddl_seq_t.a;
SELECT d.deptype, d.refobjsubid FROM pg_depend d JOIN pg_class c ON d.classid = 1259 AND d.objid = c.oid JOIN pg_class r ON d.refclassid = 1259 AND r.oid = d.refobjid WHERE c.relname = 'ddl_seq_a' ORDER BY 1, 2;
ALTER SEQUENCE ddl_seq_a OWNED BY ddl_seq_t.nosuch;
ALTER SEQUENCE ddl_seq_s.q OWNED BY ddl_seq_t.a;
ALTER SEQUENCE ddl_seq_a OWNED BY ddl_seq_a.last_value;
CREATE SEQUENCE ddl_seq_o OWNED BY ddl_seq_t.b;
DROP TABLE ddl_seq_t;
SELECT relname FROM pg_class WHERE relname IN ('ddl_seq_a', 'ddl_seq_o') ORDER BY 1;
CREATE SEQUENCE ddl_seq_n OWNED BY NONE;
-- DROP SEQUENCE
DROP TABLE ddl_seq_b;
DROP SEQUENCE ddl_seq_b, ddl_seq_c;
DROP SEQUENCE IF EXISTS ddl_seq_b, ddl_seq_d;
DROP SEQUENCE ddl_seq_b;
DROP SCHEMA ddl_seq_s CASCADE;
DROP SEQUENCE ddl_seq_n;
SELECT count(*) FROM pg_class WHERE relname LIKE 'ddl_seq%';
SELECT count(*) FROM pg_sequence s LEFT JOIN pg_class c ON c.oid = s.seqrelid WHERE c.oid IS NULL;
