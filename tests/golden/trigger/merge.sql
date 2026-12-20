-- MERGE on a table with triggers: statement triggers of each kind of action, row triggers, BEFORE ROW triggers that skip or change a row
CREATE TABLE tg_target (tid integer, balance integer);
CREATE TABLE tg_source (sid integer, delta integer);
INSERT INTO tg_target VALUES (1, 10), (2, 20), (3, 30);
INSERT INTO tg_source VALUES (2, 5), (3, 20), (4, 40);

CREATE FUNCTION tg_log() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
	line text;
BEGIN
	line := TG_WHEN || ' ' || TG_OP || ' ' || TG_LEVEL || ' trigger';
	IF TG_LEVEL = 'ROW' THEN
		IF TG_OP = 'INSERT' THEN
			line := line || format(' row: (%s,%s)', NEW.tid, NEW.balance);
		ELSIF TG_OP = 'UPDATE' THEN
			line := line || format(' row: (%s,%s) -> (%s,%s)', OLD.tid, OLD.balance, NEW.tid, NEW.balance);
		ELSE
			line := line || format(' row: (%s,%s)', OLD.tid, OLD.balance);
		END IF;
	END IF;
	RAISE NOTICE '%', line;
	IF TG_WHEN = 'BEFORE' AND TG_LEVEL = 'ROW' THEN
		IF TG_OP = 'DELETE' THEN
			RETURN OLD;
		END IF;
		RETURN NEW;
	END IF;
	RETURN NULL;
END;
$$;
CREATE TRIGGER merge_bsi BEFORE INSERT ON tg_target FOR EACH STATEMENT EXECUTE PROCEDURE tg_log();
CREATE TRIGGER merge_bsu BEFORE UPDATE ON tg_target FOR EACH STATEMENT EXECUTE PROCEDURE tg_log();
CREATE TRIGGER merge_bsd BEFORE DELETE ON tg_target FOR EACH STATEMENT EXECUTE PROCEDURE tg_log();
CREATE TRIGGER merge_asi AFTER INSERT ON tg_target FOR EACH STATEMENT EXECUTE PROCEDURE tg_log();
CREATE TRIGGER merge_asu AFTER UPDATE ON tg_target FOR EACH STATEMENT EXECUTE PROCEDURE tg_log();
CREATE TRIGGER merge_asd AFTER DELETE ON tg_target FOR EACH STATEMENT EXECUTE PROCEDURE tg_log();
CREATE TRIGGER merge_bri BEFORE INSERT ON tg_target FOR EACH ROW EXECUTE PROCEDURE tg_log();
CREATE TRIGGER merge_bru BEFORE UPDATE ON tg_target FOR EACH ROW EXECUTE PROCEDURE tg_log();
CREATE TRIGGER merge_brd BEFORE DELETE ON tg_target FOR EACH ROW EXECUTE PROCEDURE tg_log();
CREATE TRIGGER merge_ari AFTER INSERT ON tg_target FOR EACH ROW EXECUTE PROCEDURE tg_log();
CREATE TRIGGER merge_aru AFTER UPDATE ON tg_target FOR EACH ROW EXECUTE PROCEDURE tg_log();
CREATE TRIGGER merge_ard AFTER DELETE ON tg_target FOR EACH ROW EXECUTE PROCEDURE tg_log();

-- one row for each kind of action
BEGIN;
MERGE INTO tg_target t USING tg_source s ON t.tid = s.sid
  WHEN NOT MATCHED BY TARGET THEN INSERT VALUES (s.sid, s.delta);
SELECT * FROM tg_target ORDER BY tid;
ROLLBACK;
BEGIN;
MERGE INTO tg_target t USING tg_source s ON t.tid = s.sid AND s.sid = 2
  WHEN MATCHED THEN UPDATE SET balance = t.balance - s.delta;
SELECT * FROM tg_target ORDER BY tid;
ROLLBACK;
BEGIN;
MERGE INTO tg_target t USING tg_source s ON t.tid = s.sid AND s.sid = 3
  WHEN MATCHED THEN DELETE;
SELECT * FROM tg_target ORDER BY tid;
ROLLBACK;

-- the statement triggers of each kind of action that a WHEN clause has fire with no row, those of DO NOTHING do not
BEGIN;
MERGE INTO tg_target t USING (SELECT 1 AS sid, 1 AS delta WHERE false) s ON t.tid = s.sid
  WHEN MATCHED AND s.delta > 0 THEN UPDATE SET balance = 0
  WHEN MATCHED THEN DO NOTHING
  WHEN NOT MATCHED THEN INSERT VALUES (s.sid, s.delta);
MERGE INTO tg_target t USING (SELECT 1 AS sid, 1 AS delta WHERE false) s ON t.tid = s.sid
  WHEN MATCHED THEN DO NOTHING
  WHEN NOT MATCHED THEN DO NOTHING;
MERGE INTO tg_target t USING tg_source s ON t.tid = s.sid AND false
  WHEN NOT MATCHED BY SOURCE AND false THEN DELETE
  WHEN NOT MATCHED BY TARGET AND false THEN DO NOTHING;
ROLLBACK;

-- an UPDATE OF trigger fires for a column of the SET list of any clause
CREATE TRIGGER merge_of_bal BEFORE UPDATE OF balance ON tg_target FOR EACH STATEMENT EXECUTE PROCEDURE tg_log();
CREATE TRIGGER merge_of_tid AFTER UPDATE OF tid ON tg_target FOR EACH ROW EXECUTE PROCEDURE tg_log();
BEGIN;
MERGE INTO tg_target t USING tg_source s ON t.tid = s.sid AND s.sid = 2
  WHEN MATCHED AND false THEN UPDATE SET balance = 1
  WHEN MATCHED THEN UPDATE SET tid = t.tid;
ROLLBACK;
DROP TRIGGER merge_of_bal ON tg_target;
DROP TRIGGER merge_of_tid ON tg_target;

-- a WHEN condition of a trigger
CREATE TRIGGER merge_when AFTER UPDATE ON tg_target FOR EACH ROW WHEN (NEW.balance > OLD.balance) EXECUTE PROCEDURE tg_log();
BEGIN;
MERGE INTO tg_target t USING tg_source s ON t.tid = s.sid AND s.sid = 2
  WHEN MATCHED THEN UPDATE SET balance = t.balance - s.delta;
MERGE INTO tg_target t USING tg_source s ON t.tid = s.sid AND s.sid = 2
  WHEN MATCHED THEN UPDATE SET balance = t.balance + s.delta;
ROLLBACK;
DROP TRIGGER merge_when ON tg_target;

-- the order of the triggers of the actions of a statement that changes three rows
BEGIN;
UPDATE tg_target SET balance = 0 WHERE tid = 3;
MERGE INTO tg_target t USING tg_source s ON t.tid = s.sid
  WHEN MATCHED AND t.balance > s.delta THEN UPDATE SET balance = t.balance - s.delta
  WHEN MATCHED THEN DELETE
  WHEN NOT MATCHED THEN INSERT VALUES (s.sid, s.delta);
SELECT * FROM tg_target ORDER BY tid;
ROLLBACK;

-- not matched by source, and RETURNING
BEGIN;
DELETE FROM tg_source;
MERGE INTO tg_target t USING tg_source s ON t.tid = s.sid
  WHEN NOT MATCHED BY SOURCE AND tid = 1 THEN UPDATE SET balance = 0
  WHEN NOT MATCHED BY SOURCE AND tid = 2 THEN DELETE
RETURNING merge_action(), old.tid, old.balance, new.tid, new.balance, t.*;
SELECT * FROM tg_target ORDER BY tid;
ROLLBACK;

-- a BEFORE ROW trigger that returns NULL skips the row: the row is not counted, found or returned, and its AFTER triggers do not fire
CREATE FUNCTION tg_skip() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
	RETURN NULL;
END;
$$;
CREATE TRIGGER merge_skip BEFORE INSERT OR UPDATE OR DELETE ON tg_target FOR EACH ROW EXECUTE FUNCTION tg_skip();
DO $$
BEGIN
MERGE INTO tg_target t USING tg_source s ON t.tid = s.sid
WHEN MATCHED AND s.sid = 3 THEN UPDATE SET balance = t.balance + s.delta
WHEN MATCHED THEN DELETE
WHEN NOT MATCHED THEN INSERT VALUES (sid, delta);
IF FOUND THEN
  RAISE NOTICE 'Found';
ELSE
  RAISE NOTICE 'Not found';
END IF;
END;
$$;
SELECT * FROM tg_target FULL OUTER JOIN tg_source ON (sid = tid) ORDER BY tid, sid;
MERGE INTO tg_target t USING tg_source s ON t.tid = s.sid
WHEN MATCHED THEN DELETE
WHEN NOT MATCHED THEN INSERT VALUES (sid, delta)
RETURNING merge_action(), t.*;
-- a row that a BEFORE trigger skipped may be matched again by another source row, which skips it too: no error
DROP TRIGGER merge_skip ON tg_target;
DROP FUNCTION tg_skip();
CREATE TABLE tg_again (tid integer, balance integer);
INSERT INTO tg_again VALUES (2, 20);
CREATE FUNCTION tg_skip_nonzero() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
	IF OLD.balance = 20 THEN
		RETURN NULL;
	END IF;
	RETURN NEW;
END;
$$;
CREATE TRIGGER merge_again BEFORE UPDATE ON tg_again FOR EACH ROW EXECUTE FUNCTION tg_skip_nonzero();
MERGE INTO tg_again t USING (VALUES (2, 5), (2, 6)) AS s (sid, delta) ON t.tid = s.sid
WHEN MATCHED AND s.delta = 5 THEN UPDATE SET balance = t.balance - s.delta
WHEN MATCHED THEN UPDATE SET balance = 0
RETURNING merge_action(), t.*;
DROP TABLE tg_again;
DROP FUNCTION tg_skip_nonzero();

-- BEFORE ROW triggers change the row that is written and the row that RETURNING gives
DROP TRIGGER merge_bri ON tg_target;
DROP TRIGGER merge_bru ON tg_target;
DROP TRIGGER merge_brd ON tg_target;
CREATE FUNCTION tg_change() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
	IF TG_OP = 'INSERT' THEN
		NEW.balance := NEW.balance * 10;
	ELSE
		NEW.balance := NEW.balance + 1000;
	END IF;
	RETURN NEW;
END;
$$;
CREATE TRIGGER merge_change BEFORE INSERT OR UPDATE ON tg_target FOR EACH ROW EXECUTE FUNCTION tg_change();
BEGIN;
MERGE INTO tg_target t USING tg_source s ON t.tid = s.sid AND s.sid IN (2, 4)
  WHEN MATCHED THEN UPDATE SET balance = s.delta
  WHEN NOT MATCHED THEN INSERT VALUES (s.sid, s.delta)
RETURNING merge_action(), old.balance, new.balance, t.balance;
SELECT * FROM tg_target ORDER BY tid;
ROLLBACK;

-- A sub-select in the SET list, in the INSERT values or in RETURNING sees the tables as the statement found them, not what
-- the BEFORE ROW trigger wrote for the rows before (every row of a statement gives the same values)
CREATE TABLE ms_t (k integer PRIMARY KEY, v text);
CREATE TABLE ms_lg (n integer);
CREATE TABLE ms_side (k integer PRIMARY KEY, x integer);
INSERT INTO ms_t SELECT g, 'a' FROM generate_series(1, 5) g;
INSERT INTO ms_side SELECT g, 0 FROM generate_series(1, 200) g;
CREATE FUNCTION ms_f() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
	INSERT INTO ms_lg VALUES (NEW.k);
	UPDATE ms_side SET x = x + 1 WHERE k = NEW.k + 1;
	RETURN NEW;
END;
$$;
CREATE TRIGGER ms_bw BEFORE INSERT OR UPDATE ON ms_t FOR EACH ROW EXECUTE FUNCTION ms_f();
MERGE INTO ms_t t USING (SELECT g AS sk FROM generate_series(1, 5) g) s ON t.k = s.sk
WHEN MATCHED THEN UPDATE SET v = (SELECT count(*) FROM ms_lg)::text || '/' || (SELECT x FROM ms_side WHERE ms_side.k = t.k)::text
RETURNING v, (SELECT count(*) FROM ms_lg), (SELECT x FROM ms_side WHERE ms_side.k = t.k);
SELECT count(*) FROM ms_lg;
SELECT sum(x) FROM ms_side;
DELETE FROM ms_lg;
UPDATE ms_side SET x = 0;
MERGE INTO ms_t t USING (SELECT g AS sk FROM generate_series(10, 13) g) s ON t.k = s.sk
WHEN NOT MATCHED THEN INSERT VALUES (s.sk, (SELECT count(*) FROM ms_lg)::text || '/' || (SELECT x FROM ms_side WHERE ms_side.k = s.sk)::text)
RETURNING v, (SELECT count(*) FROM ms_lg);
DELETE FROM ms_lg;
UPDATE ms_side SET x = 0;
MERGE INTO ms_t t USING (SELECT g AS sk FROM generate_series(1, 5) g) s ON t.k = s.sk
WHEN MATCHED THEN UPDATE SET v = CASE WHEN EXISTS (SELECT 1 FROM ms_lg) THEN 'seen' ELSE 'none' END || (t.k IN (SELECT n FROM ms_lg))::text
RETURNING v;
DROP TABLE ms_t, ms_lg, ms_side;
DROP FUNCTION ms_f();
