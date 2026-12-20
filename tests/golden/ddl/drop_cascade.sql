-- cascading drops across tables, views, sequences, indexes and constraints
CREATE SCHEMA ddl_dc;
CREATE TABLE ddl_dc.p (id serial PRIMARY KEY, name text UNIQUE);
CREATE TABLE ddl_dc.c (id integer REFERENCES ddl_dc.p, note text CHECK (note <> ''));
CREATE INDEX ddl_dc_c_note ON ddl_dc.c (lower(note));
CREATE SEQUENCE ddl_dc.s OWNED BY ddl_dc.c.id;
CREATE VIEW ddl_dc.v1 AS SELECT p.id, p.name, c.note FROM ddl_dc.p p JOIN ddl_dc.c c ON c.id = p.id;
CREATE VIEW ddl_dc.v2 AS SELECT id FROM ddl_dc.v1 WHERE note IS NOT NULL;
CREATE VIEW ddl_dc.v3 AS SELECT count(*) AS n FROM ddl_dc.v2;
CREATE TABLE ddl_dc.d (x bigint DEFAULT nextval('ddl_dc.s'));
-- RESTRICT lists every dependent
DROP TABLE ddl_dc.p;
DROP TABLE ddl_dc.c;
DROP VIEW ddl_dc.v1;
DROP VIEW ddl_dc.v2;
DROP SEQUENCE ddl_dc.s;
DROP INDEX ddl_dc.p_pkey;
-- CASCADE takes them with it
DROP VIEW ddl_dc.v1 CASCADE;
SELECT relname, relkind FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace WHERE n.nspname = 'ddl_dc' ORDER BY 1;
CREATE VIEW ddl_dc.v1 AS SELECT p.id, p.name, c.note FROM ddl_dc.p p JOIN ddl_dc.c c ON c.id = p.id;
CREATE VIEW ddl_dc.v2 AS SELECT id FROM ddl_dc.v1;
DROP TABLE ddl_dc.c CASCADE;
SELECT relname, relkind FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace WHERE n.nspname = 'ddl_dc' ORDER BY 1;
SELECT a.attname, a.atthasdef FROM pg_attribute a JOIN pg_class c ON c.oid = a.attrelid WHERE c.relname = 'd' AND a.attnum > 0 ORDER BY 1;
-- views in another schema that use this one
CREATE SCHEMA ddl_dc_o;
CREATE VIEW ddl_dc_o.w AS SELECT id, name FROM ddl_dc.p;
CREATE VIEW ddl_dc.pv AS SELECT name FROM ddl_dc_o.w;
DROP SCHEMA ddl_dc;
DROP SCHEMA ddl_dc_o;
DROP SCHEMA ddl_dc, ddl_dc_o CASCADE;
SELECT count(*) FROM pg_namespace WHERE nspname LIKE 'ddl_dc%';
SELECT count(*) FROM pg_rewrite r LEFT JOIN pg_class c ON c.oid = r.ev_class WHERE c.oid IS NULL;
SELECT count(*) FROM pg_depend d WHERE d.classid = 2618 AND NOT EXISTS (SELECT 1 FROM pg_rewrite r WHERE r.oid = d.objid);
