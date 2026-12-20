-- UNIQUE, PRIMARY KEY and FOREIGN KEY in CREATE TABLE, and dropping what they depend on
CREATE TABLE ddl_con_p (a integer PRIMARY KEY, b text UNIQUE, c integer, d integer, UNIQUE (c, d));
SELECT con.conname, con.contype, con.condeferrable, con.condeferred, con.convalidated, ci.relname AS index FROM pg_constraint con JOIN pg_class c ON c.oid = con.conrelid LEFT JOIN pg_class ci ON ci.oid = con.conindid WHERE c.relname = 'ddl_con_p' ORDER BY 1;
SELECT a.attname, a.attnotnull FROM pg_attribute a JOIN pg_class c ON c.oid = a.attrelid WHERE c.relname = 'ddl_con_p' AND a.attnum > 0 ORDER BY a.attnum;
SELECT ci.relname, i.indnatts, i.indisunique, i.indisprimary, i.indimmediate FROM pg_index i JOIN pg_class ci ON ci.oid = i.indexrelid JOIN pg_class c ON c.oid = i.indrelid WHERE c.relname = 'ddl_con_p' ORDER BY 1;
SELECT ci.relname, con.conname, d.deptype FROM pg_depend d JOIN pg_class ci ON d.classid = 1259 AND d.objid = ci.oid JOIN pg_constraint con ON d.refclassid = 2606 AND d.refobjid = con.oid JOIN pg_class c ON c.oid = con.conrelid WHERE c.relname = 'ddl_con_p' ORDER BY 1, 2;
SELECT c.relname, c.relhasindex FROM pg_class c WHERE c.relname = 'ddl_con_p' ORDER BY 1;
CREATE TABLE ddl_con_p2 (a integer, b integer, CONSTRAINT ddl_con_p2_pk PRIMARY KEY (a, b) DEFERRABLE INITIALLY DEFERRED);
CREATE TABLE ddl_con_u (a integer UNIQUE NULLS NOT DISTINCT, b integer UNIQUE DEFERRABLE, c integer CONSTRAINT ddl_con_u_named UNIQUE);
SELECT con.conname, con.contype, con.condeferrable, con.condeferred, ci.relname AS index, i.indimmediate, i.indnullsnotdistinct FROM pg_constraint con JOIN pg_class c ON c.oid = con.conrelid LEFT JOIN pg_class ci ON ci.oid = con.conindid LEFT JOIN pg_index i ON i.indexrelid = con.conindid WHERE c.relname IN ('ddl_con_p2', 'ddl_con_u') ORDER BY 1;
-- foreign keys
CREATE TABLE ddl_con_f (x integer REFERENCES ddl_con_p, y text REFERENCES ddl_con_p (b) ON DELETE CASCADE ON UPDATE SET NULL, z integer, w integer, v bigint CONSTRAINT ddl_con_f_v REFERENCES ddl_con_p (a) ON DELETE RESTRICT, FOREIGN KEY (z, w) REFERENCES ddl_con_p (c, d) DEFERRABLE INITIALLY DEFERRED);
SELECT con.conname, con.contype, con.confupdtype, con.confdeltype, con.confmatchtype, con.condeferrable, con.condeferred, con.convalidated, r.relname AS ref, ci.relname AS index FROM pg_constraint con JOIN pg_class c ON c.oid = con.conrelid LEFT JOIN pg_class r ON r.oid = con.confrelid LEFT JOIN pg_class ci ON ci.oid = con.conindid WHERE c.relname = 'ddl_con_f' ORDER BY 1;
SELECT con.conname, d.deptype, r.relname, ri.relname AS index FROM pg_depend d JOIN pg_constraint con ON d.classid = 2606 AND d.objid = con.oid JOIN pg_class c ON c.oid = con.conrelid LEFT JOIN pg_class r ON d.refclassid = 1259 AND r.oid = d.refobjid AND r.relkind = 'r' LEFT JOIN pg_class ri ON d.refclassid = 1259 AND ri.oid = d.refobjid AND ri.relkind = 'i' WHERE c.relname = 'ddl_con_f' ORDER BY 1, 2, 3, 4;
CREATE TABLE ddl_con_self (id integer PRIMARY KEY, parent integer REFERENCES ddl_con_self);
CREATE TABLE ddl_con_ne (a integer REFERENCES ddl_con_p NOT ENFORCED, b integer, CONSTRAINT ddl_con_ne_b FOREIGN KEY (b) REFERENCES ddl_con_p ENFORCED);
SELECT con.conname, con.conenforced, con.convalidated FROM pg_constraint con JOIN pg_class c ON c.oid = con.conrelid WHERE c.relname = 'ddl_con_ne' ORDER BY 1;
SELECT con.conname, r.relname AS ref FROM pg_constraint con JOIN pg_class c ON c.oid = con.conrelid JOIN pg_class r ON r.oid = con.confrelid WHERE c.relname = 'ddl_con_self' ORDER BY 1;
-- errors
CREATE TABLE ddl_con_e (a integer PRIMARY KEY, b integer PRIMARY KEY);
CREATE TABLE ddl_con_e (a integer PRIMARY KEY, PRIMARY KEY (a));
CREATE TABLE ddl_con_e (a integer, PRIMARY KEY (ddl_con_nosuch));
CREATE TABLE ddl_con_e (a integer, UNIQUE (a, a));
CREATE TABLE ddl_con_e (a integer CONSTRAINT ddl_con_k PRIMARY KEY, b integer CONSTRAINT ddl_con_k UNIQUE);
CREATE TABLE ddl_con_e (a integer CONSTRAINT ddl_con_p UNIQUE);
CREATE TABLE ddl_con_e (a integer REFERENCES ddl_con_nosuch);
CREATE TABLE ddl_con_e (a integer REFERENCES ddl_con_p (c));
CREATE TABLE ddl_con_e (a integer REFERENCES ddl_con_p (ddl_con_nosuch));
CREATE TABLE ddl_con_e (a integer, FOREIGN KEY (ddl_con_nosuch) REFERENCES ddl_con_p);
CREATE TABLE ddl_con_e (a text REFERENCES ddl_con_p (a));
CREATE TABLE ddl_con_e (a integer, b integer, FOREIGN KEY (a, b) REFERENCES ddl_con_p (a));
CREATE TABLE ddl_con_e (a integer REFERENCES ddl_con_p2);
CREATE TABLE ddl_con_e (a integer REFERENCES ddl_con_u (b));
CREATE TABLE ddl_con_e (a integer REFERENCES pg_class);
SELECT relname FROM pg_class WHERE relname LIKE 'ddl_con_e%' ORDER BY 1;
-- inside a transaction block
BEGIN;
CREATE TABLE ddl_con_tx (a integer PRIMARY KEY REFERENCES ddl_con_p);
ROLLBACK;
SELECT count(*) FROM pg_class WHERE relname LIKE 'ddl_con_tx%';
SELECT count(*) FROM pg_constraint WHERE conname LIKE 'ddl_con_tx%';
-- dropping what constraints depend on
DROP INDEX ddl_con_p_pkey;
DROP TABLE ddl_con_p;
DROP TABLE ddl_con_p CASCADE;
SELECT con.conname, con.contype FROM pg_constraint con JOIN pg_class c ON c.oid = con.conrelid WHERE c.relname = 'ddl_con_f' ORDER BY 1;
SELECT count(*) FROM pg_class WHERE relname LIKE 'ddl_con_p\_%' OR relname = 'ddl_con_p';
DROP TABLE ddl_con_self;
-- clean up
DROP TABLE ddl_con_f, ddl_con_p2, ddl_con_u, ddl_con_ne;
SELECT count(*) FROM pg_class WHERE relname LIKE 'ddl_con%';
SELECT count(*) FROM pg_constraint WHERE conname LIKE 'ddl_con%';
