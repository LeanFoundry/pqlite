-- MERGE: a target row that a BEFORE trigger of the statement has changed or deleted is not changed again (27000), and one that the statement changed is 21000
CREATE TABLE mm_t (id integer PRIMARY KEY, v integer);
CREATE TABLE mm_s (id integer, v integer);
INSERT INTO mm_t VALUES (1, 1), (2, 2), (3, 3);
INSERT INTO mm_s VALUES (3, 30);
CREATE TABLE mm_guard (n integer);
INSERT INTO mm_guard VALUES (0);

-- a BEFORE UPDATE trigger that updates its own row
CREATE FUNCTION mm_self() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
	IF (SELECT n FROM mm_guard) = 0 THEN
		UPDATE mm_guard SET n = 1;
		UPDATE mm_t SET v = v + 100 WHERE id = OLD.id;
		UPDATE mm_guard SET n = 0;
	END IF;
	RETURN NEW;
END;
$$;
CREATE TRIGGER mm_bu BEFORE UPDATE ON mm_t FOR EACH ROW EXECUTE FUNCTION mm_self();
MERGE INTO mm_t t USING mm_s s ON t.id = s.id WHEN MATCHED THEN UPDATE SET v = s.v;
SELECT * FROM mm_t ORDER BY id;
DROP TRIGGER mm_bu ON mm_t;

-- a BEFORE DELETE trigger that deletes its own row
CREATE FUNCTION mm_gone() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
	IF (SELECT n FROM mm_guard) = 0 THEN
		UPDATE mm_guard SET n = 1;
		DELETE FROM mm_t WHERE id = OLD.id;
		UPDATE mm_guard SET n = 0;
	END IF;
	RETURN OLD;
END;
$$;
CREATE TRIGGER mm_bd BEFORE DELETE ON mm_t FOR EACH ROW EXECUTE FUNCTION mm_gone();
MERGE INTO mm_t t USING mm_s s ON t.id = s.id WHEN MATCHED THEN DELETE;
SELECT * FROM mm_t ORDER BY id;
DROP TRIGGER mm_bd ON mm_t;

-- a BEFORE INSERT trigger that updates the row that the UPDATE action takes next, with and without a BEFORE UPDATE trigger
CREATE FUNCTION mm_other() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
	UPDATE mm_t SET v = v + 100 WHERE id = 3;
	RETURN NEW;
END;
$$;
CREATE TRIGGER mm_bi BEFORE INSERT ON mm_t FOR EACH ROW EXECUTE FUNCTION mm_other();
CREATE TABLE mm_s2 (id integer, v integer);
INSERT INTO mm_s2 VALUES (10, 1);
CREATE TABLE mm_s3 (id integer, v integer);
INSERT INTO mm_s3 VALUES (3, 30);
-- the insert is the only row before the update: the source rows are read in the order of this list
MERGE INTO mm_t t USING (SELECT * FROM mm_s2 UNION ALL SELECT * FROM mm_s3) s ON t.id = s.id
  WHEN MATCHED THEN UPDATE SET v = s.v
  WHEN NOT MATCHED THEN INSERT VALUES (s.id, s.v);
SELECT * FROM mm_t ORDER BY id;
CREATE FUNCTION mm_plain() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
	RETURN NEW;
END;
$$;
CREATE TRIGGER mm_bu BEFORE UPDATE ON mm_t FOR EACH ROW EXECUTE FUNCTION mm_plain();
MERGE INTO mm_t t USING (SELECT * FROM mm_s2 UNION ALL SELECT * FROM mm_s3) s ON t.id = s.id
  WHEN MATCHED THEN UPDATE SET v = s.v
  WHEN NOT MATCHED THEN INSERT VALUES (s.id + 1, s.v);
SELECT * FROM mm_t ORDER BY id;
DROP TRIGGER mm_bu ON mm_t;
DROP TRIGGER mm_bi ON mm_t;

-- a second source row for a target row that the statement changed
CREATE TRIGGER mm_bu BEFORE UPDATE ON mm_t FOR EACH ROW EXECUTE FUNCTION mm_plain();
MERGE INTO mm_t t USING (VALUES (1, 5), (1, 6)) AS s (id, v) ON t.id = s.id
  WHEN MATCHED THEN UPDATE SET v = s.v;
MERGE INTO mm_t t USING (VALUES (1, 5), (1, 6)) AS s (id, v) ON t.id = s.id
  WHEN MATCHED AND s.v = 5 THEN DELETE
  WHEN MATCHED THEN UPDATE SET v = s.v;
SELECT * FROM mm_t ORDER BY id;
DROP TRIGGER mm_bu ON mm_t;

-- a BEFORE INSERT trigger that deletes the row that the DELETE action takes next, with and without a BEFORE DELETE trigger
CREATE FUNCTION mm_drop() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
	DELETE FROM mm_t WHERE id = 3;
	RETURN NEW;
END;
$$;
CREATE TRIGGER mm_bi BEFORE INSERT ON mm_t FOR EACH ROW EXECUTE FUNCTION mm_drop();
BEGIN;
MERGE INTO mm_t t USING (SELECT * FROM mm_s2 UNION ALL SELECT * FROM mm_s3) s ON t.id = s.id
  WHEN MATCHED THEN DELETE
  WHEN NOT MATCHED THEN INSERT VALUES (s.id, s.v);
ROLLBACK;
CREATE FUNCTION mm_plain_del() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
	RETURN OLD;
END;
$$;
CREATE TRIGGER mm_bd BEFORE DELETE ON mm_t FOR EACH ROW EXECUTE FUNCTION mm_plain_del();
BEGIN;
MERGE INTO mm_t t USING (SELECT * FROM mm_s2 UNION ALL SELECT * FROM mm_s3) s ON t.id = s.id
  WHEN MATCHED THEN DELETE
  WHEN NOT MATCHED THEN INSERT VALUES (s.id, s.v);
ROLLBACK;
