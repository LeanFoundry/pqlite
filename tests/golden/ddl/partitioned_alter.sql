-- ALTER TABLE on partitioned tables and partitions: the subcommands that change the catalog only
CREATE TABLE pal (id int, c1 text, c2 int DEFAULT 5, c3 text) PARTITION BY LIST (c1);
CREATE TABLE pal_a PARTITION OF pal FOR VALUES IN ('a') PARTITION BY RANGE (c2);
CREATE TABLE pal_a1 PARTITION OF pal_a FOR VALUES FROM (0) TO (10);
CREATE TABLE pal_b PARTITION OF pal FOR VALUES IN ('b');
-- SET and DROP DEFAULT go to every partition, at every depth, unless the statement says ONLY
SELECT c.relname, a.attname, pg_get_expr(d.adbin, d.adrelid) AS def FROM pg_class c JOIN pg_attrdef d ON d.adrelid = c.oid JOIN pg_attribute a ON a.attrelid = c.oid AND a.attnum = d.adnum WHERE c.relname LIKE 'pal%' ORDER BY 1, 2;
ALTER TABLE pal ALTER COLUMN id SET DEFAULT 7;
SELECT c.relname, a.attname, pg_get_expr(d.adbin, d.adrelid) AS def FROM pg_class c JOIN pg_attrdef d ON d.adrelid = c.oid JOIN pg_attribute a ON a.attrelid = c.oid AND a.attnum = d.adnum WHERE c.relname LIKE 'pal%' ORDER BY 1, 2;
ALTER TABLE ONLY pal ALTER COLUMN c2 SET DEFAULT 9;
ALTER TABLE ONLY pal_a ALTER COLUMN c3 SET DEFAULT 'x' || 'y';
ALTER TABLE pal_b ALTER COLUMN c2 DROP DEFAULT;
SELECT c.relname, a.attname, pg_get_expr(d.adbin, d.adrelid) AS def, a.atthasdef FROM pg_class c JOIN pg_attrdef d ON d.adrelid = c.oid JOIN pg_attribute a ON a.attrelid = c.oid AND a.attnum = d.adnum WHERE c.relname LIKE 'pal%' ORDER BY 1, 2;
SELECT c.relname, a.attname, a.atthasdef FROM pg_class c JOIN pg_attribute a ON a.attrelid = c.oid WHERE c.relname LIKE 'pal%' AND a.attnum > 0 AND a.atthasdef ORDER BY 1, 2;
ALTER TABLE pal ALTER COLUMN c3 DROP DEFAULT, ALTER COLUMN c2 DROP DEFAULT, ALTER COLUMN c2 SET DEFAULT 6;
SELECT c.relname, a.attname, pg_get_expr(d.adbin, d.adrelid) AS def FROM pg_class c JOIN pg_attrdef d ON d.adrelid = c.oid JOIN pg_attribute a ON a.attrelid = c.oid AND a.attnum = d.adnum WHERE c.relname LIKE 'pal%' ORDER BY 1, 2;
-- a row put in through the partitioned table gets its defaults, not those of the partition
INSERT INTO pal (id, c1) VALUES (1, 'b'), (2, 'a');
SELECT tableoid::regclass, * FROM pal ORDER BY id;
ALTER TABLE pal ALTER COLUMN nope SET DEFAULT 1;
ALTER TABLE pal ALTER COLUMN xmin SET DEFAULT 1;
ALTER TABLE pal_a1 ALTER COLUMN nope DROP DEFAULT;
ALTER TABLE ONLY pal ALTER COLUMN nope DROP DEFAULT;
-- SET STATISTICS and SET STORAGE
ALTER TABLE pal ALTER COLUMN c3 SET STATISTICS 100;
ALTER TABLE ONLY pal_a ALTER COLUMN c1 SET STATISTICS 50;
ALTER TABLE pal_b ALTER COLUMN c1 SET STATISTICS 20000;
ALTER TABLE pal ALTER COLUMN c2 SET STATISTICS 20000;
SELECT c.relname, a.attname, a.attstattarget FROM pg_class c JOIN pg_attribute a ON a.attrelid = c.oid WHERE c.relname LIKE 'pal%' AND a.attnum > 0 AND a.attstattarget IS NOT NULL ORDER BY 1, 2;
ALTER TABLE pal ALTER COLUMN c3 SET STATISTICS -1;
ALTER TABLE pal ALTER COLUMN c3 SET STATISTICS -2;
ALTER TABLE pal ALTER COLUMN c3 SET STORAGE external;
ALTER TABLE ONLY pal_a ALTER COLUMN c1 SET STORAGE main;
ALTER TABLE pal_b ALTER COLUMN c2 SET STORAGE extended;
ALTER TABLE pal_b ALTER COLUMN c1 SET STORAGE nothing;
SELECT c.relname, a.attname, a.attstorage FROM pg_class c JOIN pg_attribute a ON a.attrelid = c.oid WHERE c.relname LIKE 'pal%' AND a.attnum > 0 AND a.attname IN ('c1', 'c2', 'c3') ORDER BY 1, 2;
-- column options never go to the partitions
ALTER TABLE pal ALTER COLUMN c1 SET (n_distinct = 5);
ALTER TABLE pal_b ALTER COLUMN c3 SET (n_distinct_inherited = -0.5);
SELECT c.relname, a.attname, o FROM pg_class c JOIN pg_attribute a ON a.attrelid = c.oid, unnest(a.attoptions) o WHERE c.relname LIKE 'pal%' AND a.attnum > 0 AND o NOT LIKE 'pg_attver=%' ORDER BY 1, 2;
ALTER TABLE pal ALTER COLUMN c1 RESET (n_distinct);
SELECT c.relname, a.attname, o FROM pg_class c JOIN pg_attribute a ON a.attrelid = c.oid, unnest(a.attoptions) o WHERE c.relname LIKE 'pal%' AND a.attnum > 0 AND o NOT LIKE 'pg_attver=%' ORDER BY 1, 2;
ALTER TABLE pal ALTER COLUMN c1 SET (fillfactor = 5);
-- storage parameters: a partitioned table has none, a partition has those of a table
ALTER TABLE pal SET (fillfactor = 70);
ALTER TABLE ONLY pal SET (autovacuum_enabled = false);
ALTER TABLE pal SET (nope = 1);
ALTER TABLE pal SET (toast.autovacuum_enabled = false);
ALTER TABLE pal SET (nope.nope = 1);
ALTER TABLE pal RESET (fillfactor = 1);
ALTER TABLE pal RESET (fillfactor);
ALTER TABLE pal_b SET (fillfactor = 70);
ALTER TABLE pal_a SET (fillfactor = 60);
SELECT relname, reloptions FROM pg_class WHERE relname LIKE 'pal%' AND reloptions IS NOT NULL ORDER BY 1;
ALTER TABLE pal_b RESET (fillfactor);
SELECT relname, reloptions FROM pg_class WHERE relname LIKE 'pal%' AND reloptions IS NOT NULL ORDER BY 1;
-- SET LOGGED and SET UNLOGGED are for the tables that hold rows
ALTER TABLE pal SET LOGGED;
ALTER TABLE pal SET UNLOGGED;
ALTER TABLE pal_a SET UNLOGGED;
ALTER TABLE pal_b SET UNLOGGED;
SELECT relname, relpersistence FROM pg_class WHERE relname LIKE 'pal%' AND relkind IN ('r', 'p') ORDER BY 1;
ALTER TABLE pal_b SET LOGGED;
-- triggers: the own triggers of a partition
CREATE FUNCTION pal_trig() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RETURN NEW; END $$;
CREATE TRIGGER pal_t1 BEFORE INSERT ON pal_b FOR EACH ROW EXECUTE FUNCTION pal_trig();
CREATE TRIGGER pal_t2 AFTER DELETE ON pal_b FOR EACH ROW EXECUTE FUNCTION pal_trig();
SELECT tgrelid::regclass, tgname, tgenabled FROM pg_trigger WHERE tgfoid = 'pal_trig'::regproc ORDER BY 2;
ALTER TABLE pal_b DISABLE TRIGGER pal_t1;
ALTER TABLE pal_b ENABLE REPLICA TRIGGER pal_t2;
SELECT tgrelid::regclass, tgname, tgenabled FROM pg_trigger WHERE tgfoid = 'pal_trig'::regproc ORDER BY 2;
ALTER TABLE pal_b DISABLE TRIGGER USER;
SELECT tgrelid::regclass, tgname, tgenabled FROM pg_trigger WHERE tgfoid = 'pal_trig'::regproc ORDER BY 2;
ALTER TABLE pal_b ENABLE ALWAYS TRIGGER pal_t1;
ALTER TABLE pal_b ENABLE TRIGGER ALL;
SELECT tgrelid::regclass, tgname, tgenabled FROM pg_trigger WHERE tgfoid = 'pal_trig'::regproc ORDER BY 2;
ALTER TABLE pal_b DISABLE TRIGGER nope;
ALTER TABLE pal DISABLE TRIGGER nope;
ALTER TABLE pal DISABLE TRIGGER ALL;
ALTER TABLE pal_a ENABLE TRIGGER USER;
SELECT tgrelid::regclass, tgname, tgenabled FROM pg_trigger WHERE tgfoid = 'pal_trig'::regproc ORDER BY 2;
-- the owner
ALTER TABLE pal OWNER TO CURRENT_USER;
ALTER TABLE pal_a1 OWNER TO CURRENT_USER;
-- a statement with a subcommand that a relation does not take changes nothing
ALTER TABLE pal ALTER COLUMN c2 SET DEFAULT 1, SET UNLOGGED;
SELECT pg_get_expr(adbin, adrelid) FROM pg_attrdef WHERE adrelid = 'pal'::regclass AND adnum = 3;
-- CREATE TABLE of a partitioned table takes no storage parameter either
CREATE TABLE pal_w (a int) PARTITION BY LIST (a) WITH (fillfactor = 70);
CREATE TABLE pal_w (a int) PARTITION BY LIST (a) WITH (nope = 1);
CREATE TABLE pal_w (a int) PARTITION BY LIST (a) WITH (nope.nope = 1);
CREATE TABLE pal_w (a int) PARTITION BY LIST (a) WITH (toast.autovacuum_enabled = false);
SELECT relname, reloptions FROM pg_class WHERE relname = 'pal_w';
DROP TABLE pal_w;
DROP TABLE pal;
DROP FUNCTION pal_trig();
