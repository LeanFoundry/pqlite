-- A WITH statement with an item that fires triggers: the main statement and the later items read every table as the statement
-- found it, also the tables that the code of a trigger writes
CREATE TABLE ws_t (k integer PRIMARY KEY, v integer);
CREATE TABLE ws_u (k integer PRIMARY KEY, v integer);
CREATE TABLE ws_lg (k integer);
CREATE TABLE ws_o (n integer);
INSERT INTO ws_t VALUES (1, 10), (2, 20);
INSERT INTO ws_u VALUES (1, 100), (2, 200);
CREATE FUNCTION ws_log() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
	INSERT INTO ws_lg VALUES (coalesce(NEW.k, OLD.k));
	IF TG_OP = 'DELETE' THEN
		RETURN OLD;
	END IF;
	RETURN NEW;
END;
$$;
CREATE TRIGGER ws_bur BEFORE UPDATE ON ws_t FOR EACH ROW EXECUTE FUNCTION ws_log();

-- an item that nothing reads, and an item without triggers that the main statement reads
WITH b AS (UPDATE ws_t SET v = v + 1 RETURNING k), a AS (UPDATE ws_u SET v = v + 1 RETURNING k, v)
SELECT (SELECT sum(v) FROM ws_u) AS u, (SELECT sum(v) FROM ws_t) AS t, (SELECT count(*) FROM ws_lg) AS lg FROM a LIMIT 1;
SELECT (SELECT sum(v) FROM ws_u) AS u, (SELECT sum(v) FROM ws_t) AS t, (SELECT count(*) FROM ws_lg) AS lg;

-- the item that fires the triggers is the one that the main statement reads
WITH b AS (UPDATE ws_t SET v = v + 1 RETURNING k)
SELECT (SELECT sum(v) FROM ws_u) AS u, (SELECT sum(v) FROM ws_t) AS t, (SELECT count(*) FROM ws_lg) AS lg FROM b LIMIT 1;
SELECT (SELECT sum(v) FROM ws_t) AS t, (SELECT count(*) FROM ws_lg) AS lg;

-- the main statement joins the table that the item changes and the table that its trigger writes
WITH b AS (UPDATE ws_t SET v = v + 1 RETURNING k)
SELECT b.k, (SELECT count(*) FROM ws_lg WHERE ws_lg.k = b.k) AS logged, (SELECT v FROM ws_t WHERE ws_t.k = b.k) AS v FROM b ORDER BY b.k;

-- a later item and the main statement INSERT
WITH b AS (UPDATE ws_t SET v = v + 1 RETURNING k), c AS (INSERT INTO ws_o SELECT count(*) FROM ws_lg RETURNING n)
INSERT INTO ws_o SELECT (SELECT count(*) FROM ws_lg) FROM b;
SELECT n FROM ws_o ORDER BY n;

-- a DELETE item
CREATE TRIGGER ws_bdr BEFORE DELETE ON ws_u FOR EACH ROW EXECUTE FUNCTION ws_log();
WITH d AS (DELETE FROM ws_u WHERE k = 1 RETURNING k)
SELECT (SELECT count(*) FROM ws_u) AS u, (SELECT count(*) FROM ws_lg) AS lg FROM d;
SELECT (SELECT count(*) FROM ws_u) AS u, (SELECT count(*) FROM ws_lg) AS lg;

-- a MERGE item whose table has a trigger
CREATE TRIGGER ws_bur2 BEFORE UPDATE ON ws_u FOR EACH ROW EXECUTE FUNCTION ws_log();
WITH m AS (MERGE INTO ws_u x USING ws_t s ON x.k = s.k WHEN MATCHED THEN UPDATE SET v = x.v + 1 RETURNING x.k)
SELECT (SELECT sum(v) FROM ws_u) AS u, (SELECT count(*) FROM ws_lg) AS lg, (SELECT sum(v) FROM ws_t) AS t FROM m LIMIT 1;
SELECT (SELECT sum(v) FROM ws_u) AS u, (SELECT count(*) FROM ws_lg) AS lg;
