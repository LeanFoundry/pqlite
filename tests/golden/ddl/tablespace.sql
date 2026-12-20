-- tablespace DDL: catalog rows only
SET allow_in_place_tablespaces = on;
CREATE TABLESPACE ddl_tsp_a LOCATION '';
CREATE TABLESPACE ddl_tsp_b OWNER postgres LOCATION '' WITH (random_page_cost = 2);
SELECT spcname, spcoptions FROM pg_tablespace WHERE spcname LIKE 'ddl_tsp%' ORDER BY 1;
ALTER TABLESPACE ddl_tsp_b RENAME TO ddl_tsp_c;
ALTER TABLESPACE ddl_tsp_c SET (seq_page_cost = 3);
ALTER TABLESPACE ddl_tsp_c RESET (random_page_cost);
SELECT spcname, spcoptions FROM pg_tablespace WHERE spcname LIKE 'ddl_tsp%' ORDER BY 1;
-- tables and indexes record their tablespace
CREATE TABLE ddl_tsp_t (a integer PRIMARY KEY USING INDEX TABLESPACE ddl_tsp_c) TABLESPACE ddl_tsp_a;
CREATE INDEX ddl_tsp_i ON ddl_tsp_t (a) TABLESPACE ddl_tsp_a;
CREATE TABLE ddl_tsp_d (a integer) TABLESPACE pg_default;
SELECT c.relname, t.spcname FROM pg_class c LEFT JOIN pg_tablespace t ON t.oid = c.reltablespace WHERE c.relname LIKE 'ddl_tsp%' ORDER BY 1;
DROP TABLESPACE ddl_tsp_a;
DROP TABLE ddl_tsp_t, ddl_tsp_d;
DROP TABLESPACE ddl_tsp_a;
-- errors
CREATE TABLESPACE ddl_tsp_c LOCATION '';
CREATE TABLESPACE pg_ddl_tsp LOCATION '';
CREATE TABLESPACE ddl_tsp_x LOCATION 'relative/dir';
CREATE TABLESPACE ddl_tsp_x LOCATION '/a''b';
CREATE TABLESPACE ddl_tsp_x LOCATION '' WITH (nosuch = 1);
CREATE TABLESPACE ddl_tsp_x LOCATION '' WITH (random_page_cost = -1);
CREATE TABLE ddl_tsp_e (a integer) TABLESPACE ddl_tsp_nosuch;
CREATE TABLE ddl_tsp_e (a integer) TABLESPACE pg_global;
ALTER TABLESPACE ddl_tsp_nosuch RENAME TO ddl_tsp_y;
ALTER TABLESPACE ddl_tsp_c RENAME TO pg_ddl_tsp;
ALTER TABLESPACE ddl_tsp_c RENAME TO pg_default;
ALTER TABLESPACE ddl_tsp_nosuch SET (seq_page_cost = 1);
ALTER TABLESPACE ddl_tsp_c SET (nosuch = 1);
DROP TABLESPACE ddl_tsp_nosuch;
DROP TABLESPACE IF EXISTS ddl_tsp_nosuch;
DROP TABLESPACE pg_default;
DROP TABLESPACE pg_global;
-- inside a transaction block
BEGIN;
CREATE TABLESPACE ddl_tsp_x LOCATION '';
ROLLBACK;
BEGIN;
DROP TABLESPACE ddl_tsp_c;
ROLLBACK;
BEGIN;
ALTER TABLESPACE ddl_tsp_c RENAME TO ddl_tsp_r;
ROLLBACK;
SELECT spcname FROM pg_tablespace ORDER BY 1;
SET allow_in_place_tablespaces = off;
CREATE TABLESPACE ddl_tsp_x LOCATION '';
-- clean up
DROP TABLESPACE ddl_tsp_c;
RESET allow_in_place_tablespaces;
SELECT spcname FROM pg_tablespace ORDER BY 1;
