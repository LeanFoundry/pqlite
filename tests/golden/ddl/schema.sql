-- CREATE SCHEMA and ALTER SCHEMA ... RENAME
CREATE SCHEMA ddl_schema_a;
CREATE SCHEMA ddl_schema_a;
CREATE SCHEMA IF NOT EXISTS ddl_schema_a;
CREATE SCHEMA pg_ddl_schema;
CREATE SCHEMA IF NOT EXISTS pg_ddl_schema;
CREATE SCHEMA ddl_schema_b AUTHORIZATION CURRENT_USER;
CREATE SCHEMA ddl_schema_c AUTHORIZATION ddl_no_such_role;
SELECT nspname FROM pg_namespace WHERE nspname LIKE 'ddl_schema%' ORDER BY 1;
-- inside a transaction block
BEGIN;
CREATE SCHEMA ddl_schema_tx;
SELECT nspname FROM pg_namespace WHERE nspname = 'ddl_schema_tx';
ROLLBACK;
SELECT nspname FROM pg_namespace WHERE nspname = 'ddl_schema_tx';
BEGIN;
CREATE SCHEMA ddl_schema_tx;
COMMIT;
SELECT nspname FROM pg_namespace WHERE nspname = 'ddl_schema_tx';
BEGIN;
CREATE SCHEMA ddl_schema_a;
SELECT 1;
ROLLBACK;
-- an element of another schema fails and creates nothing
CREATE SCHEMA ddl_schema_el CREATE TABLE other.t (a int);
SELECT nspname FROM pg_namespace WHERE nspname = 'ddl_schema_el';
-- rename
ALTER SCHEMA ddl_schema_a RENAME TO ddl_schema_a2;
ALTER SCHEMA ddl_schema_a RENAME TO ddl_schema_a3;
ALTER SCHEMA ddl_schema_a2 RENAME TO ddl_schema_b;
ALTER SCHEMA ddl_schema_a2 RENAME TO pg_ddl_schema;
BEGIN;
ALTER SCHEMA ddl_schema_b RENAME TO ddl_schema_b2;
SELECT nspname FROM pg_namespace WHERE nspname LIKE 'ddl_schema_b%' ORDER BY 1;
ROLLBACK;
SELECT nspname FROM pg_namespace WHERE nspname LIKE 'ddl_schema_b%' ORDER BY 1;
SELECT nspname FROM pg_namespace WHERE nspname LIKE 'ddl_schema%' ORDER BY 1;
-- clean up
DROP SCHEMA ddl_schema_a2, ddl_schema_b, ddl_schema_tx;
SELECT nspname FROM pg_namespace WHERE nspname LIKE '%ddl_schema%' ORDER BY 1;
