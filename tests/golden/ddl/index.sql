-- CREATE INDEX: catalog rows, names, options, errors, DROP INDEX
CREATE TABLE ddl_index_t (a integer, b text, c integer, d char(3));
CREATE INDEX ON ddl_index_t (a);
CREATE INDEX ON ddl_index_t (a);
CREATE UNIQUE INDEX ddl_index_u ON ddl_index_t (b, c);
CREATE INDEX ddl_index_e ON ddl_index_t (lower(b));
CREATE INDEX ON ddl_index_t ((a + c));
CREATE INDEX ddl_index_p ON ddl_index_t (c) WHERE c > 0;
CREATE INDEX ddl_index_desc ON ddl_index_t (a DESC NULLS LAST, b);
CREATE INDEX ddl_index_h ON ddl_index_t USING hash (b);
CREATE INDEX ddl_index_i ON ddl_index_t (a) INCLUDE (b);
CREATE UNIQUE INDEX ddl_index_nnd ON ddl_index_t (c) NULLS NOT DISTINCT;
CREATE INDEX ddl_index_bp ON ddl_index_t (d);
CREATE INDEX CONCURRENTLY ddl_index_cc ON ddl_index_t (c);
CREATE INDEX IF NOT EXISTS ddl_index_u ON ddl_index_t (a);
SELECT c.relname, c.relkind, am.amname, c.relnatts, i.indnatts, i.indnkeyatts, i.indisunique, i.indisprimary, i.indimmediate, i.indnullsnotdistinct, i.indexprs IS NOT NULL AS has_exprs, i.indpred IS NOT NULL AS has_pred FROM pg_index i JOIN pg_class c ON c.oid = i.indexrelid JOIN pg_am am ON am.oid = c.relam JOIN pg_class r ON r.oid = i.indrelid WHERE r.relname = 'ddl_index_t' ORDER BY 1;
SELECT c.relname, a.attnum, a.attname, t.typname FROM pg_attribute a JOIN pg_class c ON c.oid = a.attrelid JOIN pg_type t ON t.oid = a.atttypid JOIN pg_index i ON i.indexrelid = c.oid JOIN pg_class r ON r.oid = i.indrelid WHERE r.relname = 'ddl_index_t' ORDER BY 1, 2;
SELECT c.relname, d.deptype, d.refobjsubid FROM pg_depend d JOIN pg_class c ON d.classid = 1259 AND d.objid = c.oid JOIN pg_index i ON i.indexrelid = c.oid JOIN pg_class r ON r.oid = i.indrelid WHERE r.relname = 'ddl_index_t' AND d.refclassid = 1259 ORDER BY 1, 2, 3;
SELECT c.relname, n.nspname, c.relhasindex FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace WHERE c.relname = 'ddl_index_t' ORDER BY 1;
-- an index goes into its table's schema
CREATE SCHEMA ddl_index_s CREATE TABLE t (a integer) CREATE INDEX ON t (a);
CREATE INDEX ddl_index_s_b ON ddl_index_s.t (a);
SELECT c.relname, n.nspname FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace WHERE n.nspname = 'ddl_index_s' ORDER BY 1;
-- errors
CREATE INDEX ON ddl_index_t (nosuch);
CREATE INDEX ON ddl_index_t ((nosuch + 1));
CREATE INDEX ON ddl_index_nosuch (a);
CREATE INDEX ddl_index_u ON ddl_index_t (a);
CREATE INDEX ddl_index_t ON ddl_index_t (a);
CREATE INDEX ddl_index_x ON ddl_index_t ((a + random()::integer));
CREATE INDEX ddl_index_x ON ddl_index_t (a) WHERE random() > 0;
CREATE INDEX ddl_index_x ON ddl_index_t ((sum(a)));
CREATE INDEX ddl_index_x ON ddl_index_t ((a > (SELECT 1)));
CREATE INDEX ddl_index_x ON ddl_index_t (a) WHERE sum(a) > 0;
CREATE INDEX ddl_index_x ON ddl_index_t USING ddl_index_nosuch (a);
CREATE INDEX ddl_index_x ON ddl_index_t (a ddl_index_nosuch_ops);
CREATE INDEX ddl_index_x ON ddl_index_t (a text_ops);
CREATE INDEX ddl_index_x ON ddl_index_t USING hash (a, b);
CREATE UNIQUE INDEX ddl_index_x ON ddl_index_t USING hash (a);
CREATE INDEX ddl_index_x ON ddl_index_t (a) INCLUDE (ddl_index_nosuch);
CREATE INDEX ddl_index_x ON ddl_index_t (ctid);
CREATE INDEX ddl_index_x ON pg_class (relname);
CREATE INDEX ddl_index_x ON ddl_index_nosuch_s.t (a);
BEGIN;
CREATE INDEX CONCURRENTLY ddl_index_x ON ddl_index_t (a);
ROLLBACK;
SELECT count(*) FROM pg_class WHERE relname = 'ddl_index_x';
-- inside a transaction block
BEGIN;
CREATE INDEX ddl_index_tx ON ddl_index_t (b);
SELECT relname FROM pg_class WHERE relname = 'ddl_index_tx' ORDER BY 1;
ROLLBACK;
SELECT relname FROM pg_class WHERE relname = 'ddl_index_tx' ORDER BY 1;
-- DROP INDEX
DROP INDEX ddl_index_e;
DROP INDEX ddl_index_nosuch, ddl_index_p;
DROP INDEX IF EXISTS ddl_index_nosuch, ddl_index_p;
DROP TABLE ddl_index_desc;
DROP INDEX ddl_index_t;
DROP INDEX pg_class_oid_index;
SELECT c.relname FROM pg_index i JOIN pg_class c ON c.oid = i.indexrelid JOIN pg_class r ON r.oid = i.indrelid WHERE r.relname = 'ddl_index_t' ORDER BY 1;
-- clean up: a table takes its indexes with it
DROP TABLE ddl_index_t;
DROP SCHEMA ddl_index_s CASCADE;
SELECT count(*) FROM pg_class WHERE relname LIKE 'ddl_index%';
SELECT count(*) FROM pg_index i LEFT JOIN pg_class c ON c.oid = i.indrelid WHERE c.oid IS NULL;
