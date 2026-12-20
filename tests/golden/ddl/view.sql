-- CREATE [OR REPLACE] VIEW: catalog rows, querying views, errors, DROP VIEW
CREATE TABLE ddl_view_t (a integer, b text, c bigint);
CREATE VIEW ddl_view_v AS SELECT a, b FROM ddl_view_t WHERE a > 0;
SELECT c.relkind, c.relnatts, c.relhasrules, c.relam = 0 AS no_am FROM pg_class c WHERE c.relname = 'ddl_view_v' ORDER BY 1;
SELECT a.attnum, a.attname, t.typname, a.attnotnull FROM pg_attribute a JOIN pg_class c ON c.oid = a.attrelid JOIN pg_type t ON t.oid = a.atttypid WHERE c.relname = 'ddl_view_v' ORDER BY a.attnum;
SELECT t.typname, t.typtype FROM pg_type t JOIN pg_class c ON c.oid = t.typrelid WHERE c.relname = 'ddl_view_v' ORDER BY 1;
SELECT count(*) FROM pg_type WHERE typname = '_ddl_view_v';
SELECT r.rulename, r.ev_type, r.is_instead, r.ev_enabled FROM pg_rewrite r JOIN pg_class c ON c.oid = r.ev_class WHERE c.relname = 'ddl_view_v' ORDER BY 1;
SELECT d.deptype, c.relname, d.refobjsubid FROM pg_depend d JOIN pg_rewrite r ON d.classid = 2618 AND d.objid = r.oid JOIN pg_class v ON v.oid = r.ev_class JOIN pg_class c ON d.refclassid = 1259 AND c.oid = d.refobjid WHERE v.relname = 'ddl_view_v' ORDER BY 1, 2, 3;
SELECT a, b FROM ddl_view_v ORDER BY a;
-- column names, constants, expressions
CREATE VIEW ddl_view_c (x, y) AS SELECT 1, 'two', 3::bigint AS z;
SELECT * FROM ddl_view_c;
SELECT a.attname, t.typname FROM pg_attribute a JOIN pg_class c ON c.oid = a.attrelid JOIN pg_type t ON t.oid = a.atttypid WHERE c.relname = 'ddl_view_c' ORDER BY a.attnum;
CREATE VIEW ddl_view_e AS SELECT a + 1, upper(b), length(b) FROM ddl_view_t;
SELECT a.attname FROM pg_attribute a JOIN pg_class c ON c.oid = a.attrelid WHERE c.relname = 'ddl_view_e' ORDER BY a.attnum;
CREATE VIEW ddl_view_vals AS SELECT * FROM (VALUES (1, 'a'), (2, 'b'), (3, NULL)) v(n, s);
SELECT n, s FROM ddl_view_vals WHERE n > 1 ORDER BY n;
SELECT v.n, w.n FROM ddl_view_vals v JOIN ddl_view_vals w ON w.n = v.n + 1 ORDER BY 1;
SELECT count(*), max(s) FROM ddl_view_vals;
SELECT n FROM ddl_view_vals WHERE n IN (SELECT n FROM ddl_view_vals WHERE s IS NULL);
-- a view over a view
CREATE VIEW ddl_view_vv AS SELECT n * 10 AS m, s FROM ddl_view_vals WHERE s IS NOT NULL;
SELECT m, s FROM ddl_view_vv ORDER BY m;
SELECT d.deptype, c.relname FROM pg_depend d JOIN pg_rewrite r ON d.classid = 2618 AND d.objid = r.oid JOIN pg_class v ON v.oid = r.ev_class JOIN pg_class c ON d.refclassid = 1259 AND c.oid = d.refobjid WHERE v.relname = 'ddl_view_vv' AND d.refobjsubid = 0 ORDER BY 1, 2;
-- a view in another schema, and search_path at creation
CREATE SCHEMA ddl_view_s;
CREATE VIEW ddl_view_s.v AS SELECT n FROM ddl_view_vals;
SELECT n FROM ddl_view_s.v ORDER BY n;
SET search_path = ddl_view_s;
SELECT n FROM v ORDER BY n;
RESET search_path;
-- OR REPLACE
CREATE OR REPLACE VIEW ddl_view_v AS SELECT a, b, c FROM ddl_view_t;
SELECT a.attname FROM pg_attribute a JOIN pg_class c ON c.oid = a.attrelid WHERE c.relname = 'ddl_view_v' ORDER BY a.attnum;
CREATE OR REPLACE VIEW ddl_view_v AS SELECT a, b FROM ddl_view_t;
CREATE OR REPLACE VIEW ddl_view_v AS SELECT a, c AS b, b AS c FROM ddl_view_t;
CREATE OR REPLACE VIEW ddl_view_v AS SELECT a, b, c::integer FROM ddl_view_t;
CREATE OR REPLACE VIEW ddl_view_v AS SELECT a AS z, b, c FROM ddl_view_t;
CREATE OR REPLACE VIEW ddl_view_t AS SELECT 1;
CREATE OR REPLACE VIEW ddl_view_new AS SELECT 1 AS one;
SELECT one FROM ddl_view_new;
-- errors
CREATE VIEW ddl_view_v AS SELECT 1;
CREATE VIEW ddl_view_x AS SELECT a, a FROM ddl_view_t;
CREATE VIEW ddl_view_x (p, q, r) AS SELECT 1, 2;
CREATE VIEW ddl_view_x AS SELECT nosuch FROM ddl_view_t;
CREATE VIEW ddl_view_x AS SELECT * FROM ddl_view_nosuch;
CREATE VIEW ddl_view_nosuch_s.x AS SELECT 1;
CREATE VIEW ddl_view_x AS SELECT 1 AS a INTO ddl_view_y;
SELECT count(*) FROM pg_class WHERE relname LIKE 'ddl_view_x%';
-- inside a transaction block
BEGIN;
CREATE VIEW ddl_view_tx AS SELECT 1 AS a;
SELECT a FROM ddl_view_tx;
ROLLBACK;
SELECT count(*) FROM pg_class WHERE relname = 'ddl_view_tx';
SELECT count(*) FROM pg_rewrite r LEFT JOIN pg_class c ON c.oid = r.ev_class WHERE c.oid IS NULL;
-- DROP VIEW
DROP TABLE ddl_view_c;
DROP VIEW ddl_view_t;
DROP VIEW ddl_view_c, ddl_view_nosuch;
DROP VIEW IF EXISTS ddl_view_c, ddl_view_nosuch;
DROP VIEW ddl_view_vals;
DROP VIEW ddl_view_new, ddl_view_e;
SELECT relname FROM pg_class WHERE relname LIKE 'ddl_view%' ORDER BY 1;
DROP SCHEMA ddl_view_s CASCADE;
DROP VIEW ddl_view_vv, ddl_view_vals, ddl_view_v;
DROP TABLE ddl_view_t;
SELECT count(*) FROM pg_class WHERE relname LIKE 'ddl_view%';
SELECT count(*) FROM pg_type WHERE typname LIKE 'ddl_view%';
SELECT count(*) FROM pg_rewrite r LEFT JOIN pg_class c ON c.oid = r.ev_class WHERE c.oid IS NULL;
