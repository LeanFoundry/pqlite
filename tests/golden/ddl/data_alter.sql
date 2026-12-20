-- ALTER TABLE on tables with rows: backfill, validation, dropped columns, renamed columns under views
CREATE TABLE ddl_dal_t (a integer, b text);
INSERT INTO ddl_dal_t VALUES (1, 'one'), (2, NULL), (3, 'three');
-- ADD COLUMN backfills a constant, a volatile and a serial default
ALTER TABLE ddl_dal_t ADD COLUMN c integer DEFAULT 7;
CREATE SEQUENCE ddl_dal_s;
ALTER TABLE ddl_dal_t ADD COLUMN d bigint DEFAULT nextval('ddl_dal_s');
ALTER TABLE ddl_dal_t ADD COLUMN e serial;
ALTER TABLE ddl_dal_t ADD COLUMN f text;
SELECT * FROM ddl_dal_t ORDER BY a;
SELECT currval('ddl_dal_s');
INSERT INTO ddl_dal_t (a) VALUES (4);
SELECT * FROM ddl_dal_t ORDER BY a;
-- validation of NOT NULL and CHECK on ADD COLUMN
ALTER TABLE ddl_dal_t ADD COLUMN g integer NOT NULL;
ALTER TABLE ddl_dal_t ADD COLUMN g integer NOT NULL DEFAULT 0;
ALTER TABLE ddl_dal_t ADD COLUMN h integer DEFAULT 0 CHECK (h > 0);
ALTER TABLE ddl_dal_t ADD COLUMN h integer CHECK (h > 0);
SELECT a, g, h FROM ddl_dal_t ORDER BY a;
-- SET NOT NULL validates
ALTER TABLE ddl_dal_t ALTER COLUMN b SET NOT NULL;
DELETE FROM ddl_dal_t WHERE b IS NULL;
ALTER TABLE ddl_dal_t ALTER COLUMN b SET NOT NULL;
INSERT INTO ddl_dal_t (a) VALUES (5);
ALTER TABLE ddl_dal_t ALTER COLUMN b DROP NOT NULL;
INSERT INTO ddl_dal_t (a) VALUES (5);
-- SET DEFAULT and DROP DEFAULT affect later rows only
ALTER TABLE ddl_dal_t ALTER COLUMN f SET DEFAULT 'fx';
INSERT INTO ddl_dal_t (a) VALUES (6);
ALTER TABLE ddl_dal_t ALTER COLUMN c DROP DEFAULT;
INSERT INTO ddl_dal_t (a) VALUES (7);
SELECT a, b, c, f FROM ddl_dal_t ORDER BY a;
-- DROP COLUMN keeps the other values; a re-added column starts empty
ALTER TABLE ddl_dal_t DROP COLUMN d;
ALTER TABLE ddl_dal_t DROP COLUMN b;
ALTER TABLE ddl_dal_t ADD COLUMN b text;
SELECT * FROM ddl_dal_t ORDER BY a;
UPDATE ddl_dal_t SET b = 'b' || a WHERE a < 3;
SELECT a, b, c FROM ddl_dal_t ORDER BY a;
-- a view keeps working across a column rename and a table rename
CREATE VIEW ddl_dal_v AS SELECT a, b FROM ddl_dal_t WHERE a < 5;
ALTER TABLE ddl_dal_t RENAME COLUMN b TO bb;
ALTER TABLE ddl_dal_t RENAME TO ddl_dal_r;
SELECT * FROM ddl_dal_v ORDER BY a;
-- SET SCHEMA keeps the rows
CREATE SCHEMA ddl_dal_sch;
ALTER TABLE ddl_dal_r SET SCHEMA ddl_dal_sch;
SELECT count(*) FROM ddl_dal_sch.ddl_dal_r;
SELECT * FROM ddl_dal_v ORDER BY a;
-- rollback restores rows and columns
BEGIN;
ALTER TABLE ddl_dal_sch.ddl_dal_r DROP COLUMN c;
ALTER TABLE ddl_dal_sch.ddl_dal_r ADD COLUMN z integer DEFAULT 9;
SELECT * FROM ddl_dal_sch.ddl_dal_r ORDER BY a;
ROLLBACK;
SELECT * FROM ddl_dal_sch.ddl_dal_r ORDER BY a;
-- clean up
DROP SCHEMA ddl_dal_sch CASCADE;
DROP SEQUENCE ddl_dal_s;
SELECT count(*) FROM pg_class WHERE relname LIKE 'ddl_dal%';
