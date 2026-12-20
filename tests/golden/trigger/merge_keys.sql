-- MERGE with foreign keys and AFTER ROW triggers: the test of a key is an event of its row, in the order of the events that the rows queued
CREATE TABLE mtk_p (a integer PRIMARY KEY);
CREATE TABLE mtk_c (id integer PRIMARY KEY, a integer REFERENCES mtk_p);
INSERT INTO mtk_p VALUES (1), (2), (3);
INSERT INTO mtk_c VALUES (1, 1), (2, 2), (3, 3);
CREATE FUNCTION mtk_log() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
	RAISE NOTICE '% % % %', TG_NAME, TG_WHEN, TG_OP, coalesce(NEW.id::text, OLD.id::text);
	RETURN NULL;
END;
$$;
CREATE TRIGGER mtk_a_ar AFTER INSERT OR UPDATE OR DELETE ON mtk_c FOR EACH ROW EXECUTE FUNCTION mtk_log();
CREATE TRIGGER mtk_z_ar AFTER INSERT OR UPDATE OR DELETE ON mtk_c FOR EACH ROW EXECUTE FUNCTION mtk_log();

-- the three kinds of action, each on a row of its own, with the triggers of each queued in the order of the rows
BEGIN;
MERGE INTO mtk_c t USING (VALUES (1, 1), (2, 2), (4, 3)) AS s (id, a) ON t.id = s.id
  WHEN MATCHED AND s.id = 1 THEN UPDATE SET a = 2
  WHEN MATCHED THEN DELETE
  WHEN NOT MATCHED THEN INSERT VALUES (s.id, s.a);
SELECT * FROM mtk_c ORDER BY id;
ROLLBACK;

-- an insert that breaks the key
BEGIN;
MERGE INTO mtk_c t USING (VALUES (4, 9)) AS s (id, a) ON t.id = s.id
  WHEN NOT MATCHED THEN INSERT VALUES (s.id, s.a);
ROLLBACK;

-- an update that breaks the key
BEGIN;
MERGE INTO mtk_c t USING (VALUES (1, 9)) AS s (id, a) ON t.id = s.id
  WHEN MATCHED THEN UPDATE SET a = s.a;
ROLLBACK;

-- the target as the referenced table
CREATE FUNCTION mtk_plog() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
	RAISE NOTICE 'p % % %', TG_WHEN, TG_OP, coalesce(NEW.a::text, OLD.a::text);
	RETURN NULL;
END;
$$;
CREATE TRIGGER "A_p_ar" AFTER INSERT OR UPDATE OR DELETE ON mtk_p FOR EACH ROW EXECUTE FUNCTION mtk_plog();
BEGIN;
MERGE INTO mtk_p t USING (VALUES (3), (4)) AS s (a) ON t.a = s.a
  WHEN MATCHED THEN DELETE
  WHEN NOT MATCHED THEN INSERT VALUES (s.a);
ROLLBACK;
BEGIN;
MERGE INTO mtk_p t USING (SELECT 4 AS a WHERE false) AS s (a) ON t.a = s.a
  WHEN NOT MATCHED THEN INSERT VALUES (s.a)
  WHEN NOT MATCHED BY SOURCE AND t.a = 3 THEN DELETE;
ROLLBACK;
-- a referenced key that is changed
BEGIN;
MERGE INTO mtk_p t USING (VALUES (3)) AS s (a) ON t.a = s.a
  WHEN MATCHED THEN UPDATE SET a = 33;
ROLLBACK;
