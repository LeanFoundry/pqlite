-- VACUUM and ANALYZE
CREATE TABLE ddl_vac_t (a integer, b text);
CREATE VIEW ddl_vac_v AS SELECT a FROM ddl_vac_t;
CREATE SEQUENCE ddl_vac_s;
VACUUM;
ANALYZE;
VACUUM ddl_vac_t;
VACUUM FULL ddl_vac_t;
VACUUM FREEZE ANALYZE ddl_vac_t;
VACUUM (ANALYZE, SKIP_LOCKED) ddl_vac_t (a, b);
VACUUM (DISABLE_PAGE_SKIPPING false, INDEX_CLEANUP auto, TRUNCATE on, PROCESS_TOAST, PROCESS_MAIN) ddl_vac_t;
ANALYZE ddl_vac_t (b);
ANALYZE (SKIP_LOCKED) ddl_vac_t, ddl_vac_t;
VACUUM ddl_vac_v;
ANALYZE ddl_vac_v;
VACUUM ddl_vac_s;
-- errors
VACUUM ddl_vac_nosuch;
ANALYZE ddl_vac_nosuch;
ANALYZE ddl_vac_t (nosuch);
VACUUM ddl_vac_t (a);
VACUUM (ANALYZE) ddl_vac_t (a, a);
VACUUM (NOSUCH) ddl_vac_t;
ANALYZE (FULL) ddl_vac_t;
VACUUM (FULL, PARALLEL 2) ddl_vac_t;
VACUUM (PARALLEL -1) ddl_vac_t;
VACUUM (INDEX_CLEANUP maybe) ddl_vac_t;
VACUUM (TRUNCATE 2) ddl_vac_t;
VACUUM (FULL, DISABLE_PAGE_SKIPPING) ddl_vac_t;
VACUUM (ONLY_DATABASE_STATS, ANALYZE);
VACUUM (BUFFER_USAGE_LIMIT '1MB', FULL) ddl_vac_t;
-- inside a transaction block and a multi-statement string
BEGIN;
VACUUM ddl_vac_t;
ROLLBACK;
BEGIN;
ANALYZE ddl_vac_t;
ROLLBACK;
SELECT 1 \; VACUUM ddl_vac_t;
-- clean up
DROP VIEW ddl_vac_v;
DROP TABLE ddl_vac_t;
DROP SEQUENCE ddl_vac_s;
SELECT count(*) FROM pg_class WHERE relname LIKE 'ddl_vac%';
