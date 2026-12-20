-- pg_get_userbyid: a role's name, "unknown (OID=n)" for an OID that no role has; the pg_tables probe that Zitadel makes before it creates a table.
SELECT pg_get_userbyid(10), pg_typeof(pg_get_userbyid(10));
SELECT pg_get_userbyid(3373), pg_get_userbyid(99999), pg_get_userbyid(0), pg_get_userbyid(-1), pg_get_userbyid(4294967295::oid);
SELECT pg_get_userbyid(NULL) IS NULL;
SELECT pg_get_userbyid(r.oid) FROM pg_authid r WHERE r.rolname = 'postgres';
SELECT pg_get_userbyid(relowner) FROM pg_class WHERE relname = 'pg_class';
CREATE SCHEMA ub_projections;
SELECT EXISTS(SELECT FROM pg_catalog.pg_tables WHERE schemaname = 'ub_projections' and tablename = 'x');
CREATE TABLE ub_projections.x (a int);
SELECT EXISTS(SELECT FROM pg_catalog.pg_tables WHERE schemaname = 'ub_projections' and tablename = 'x');
SELECT schemaname, tablename, tableowner FROM pg_tables WHERE schemaname = 'ub_projections';
SELECT pg_get_userbyid(c.relowner) FROM pg_class c WHERE c.relname = 'x' AND c.relnamespace = 'ub_projections'::regnamespace;
