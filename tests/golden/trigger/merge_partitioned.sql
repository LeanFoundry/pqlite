-- MERGE into a partitioned table with triggers: the statement triggers of the table, the row triggers of the partitions that the rows go to or are in, a row moved to another partition
CREATE TABLE tp_target (tid integer, balance integer) PARTITION BY LIST (tid);
CREATE TABLE tp1 PARTITION OF tp_target FOR VALUES IN (1, 2);
CREATE TABLE tp2 PARTITION OF tp_target FOR VALUES IN (3, 4);
CREATE TABLE tp3 PARTITION OF tp_target DEFAULT;
CREATE TABLE tp_source (sid integer, delta integer);
INSERT INTO tp_target VALUES (1, 10), (2, 20), (3, 30);
INSERT INTO tp_source VALUES (2, 5), (3, 20), (4, 40), (7, 70);

CREATE FUNCTION mpt_log() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
	line text;
BEGIN
	line := TG_TABLE_NAME || ' ' || TG_WHEN || ' ' || TG_OP || ' ' || TG_LEVEL || ' trigger';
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
CREATE TRIGGER merge_bsi BEFORE INSERT ON tp_target FOR EACH STATEMENT EXECUTE PROCEDURE mpt_log();
CREATE TRIGGER merge_bsu BEFORE UPDATE ON tp_target FOR EACH STATEMENT EXECUTE PROCEDURE mpt_log();
CREATE TRIGGER merge_bsd BEFORE DELETE ON tp_target FOR EACH STATEMENT EXECUTE PROCEDURE mpt_log();
CREATE TRIGGER merge_asi AFTER INSERT ON tp_target FOR EACH STATEMENT EXECUTE PROCEDURE mpt_log();
CREATE TRIGGER merge_asu AFTER UPDATE ON tp_target FOR EACH STATEMENT EXECUTE PROCEDURE mpt_log();
CREATE TRIGGER merge_asd AFTER DELETE ON tp_target FOR EACH STATEMENT EXECUTE PROCEDURE mpt_log();
CREATE TRIGGER merge_bri BEFORE INSERT ON tp1 FOR EACH ROW EXECUTE PROCEDURE mpt_log();
CREATE TRIGGER merge_bru BEFORE UPDATE ON tp1 FOR EACH ROW EXECUTE PROCEDURE mpt_log();
CREATE TRIGGER merge_brd BEFORE DELETE ON tp1 FOR EACH ROW EXECUTE PROCEDURE mpt_log();
CREATE TRIGGER merge_ari AFTER INSERT ON tp1 FOR EACH ROW EXECUTE PROCEDURE mpt_log();
CREATE TRIGGER merge_aru AFTER UPDATE ON tp1 FOR EACH ROW EXECUTE PROCEDURE mpt_log();
CREATE TRIGGER merge_ard AFTER DELETE ON tp1 FOR EACH ROW EXECUTE PROCEDURE mpt_log();
CREATE TRIGGER merge_bri BEFORE INSERT ON tp2 FOR EACH ROW EXECUTE PROCEDURE mpt_log();
CREATE TRIGGER merge_bru BEFORE UPDATE ON tp2 FOR EACH ROW EXECUTE PROCEDURE mpt_log();
CREATE TRIGGER merge_brd BEFORE DELETE ON tp2 FOR EACH ROW EXECUTE PROCEDURE mpt_log();
CREATE TRIGGER merge_ari AFTER INSERT ON tp2 FOR EACH ROW EXECUTE PROCEDURE mpt_log();
CREATE TRIGGER merge_aru AFTER UPDATE ON tp2 FOR EACH ROW EXECUTE PROCEDURE mpt_log();
CREATE TRIGGER merge_ard AFTER DELETE ON tp2 FOR EACH ROW EXECUTE PROCEDURE mpt_log();
CREATE TRIGGER merge_ari AFTER INSERT ON tp3 FOR EACH ROW EXECUTE PROCEDURE mpt_log();
CREATE TRIGGER merge_ard AFTER DELETE ON tp3 FOR EACH ROW EXECUTE PROCEDURE mpt_log();

-- one row for each kind of action: the row triggers are those of the partition of the row
BEGIN;
MERGE INTO tp_target t USING (SELECT * FROM tp_source WHERE sid = 4) s ON t.tid = s.sid
  WHEN NOT MATCHED BY TARGET THEN INSERT VALUES (s.sid, s.delta);
SELECT tableoid::regclass, * FROM tp_target ORDER BY tid, balance;
ROLLBACK;
BEGIN;
MERGE INTO tp_target t USING tp_source s ON t.tid = s.sid AND s.sid = 2
  WHEN MATCHED THEN UPDATE SET balance = t.balance - s.delta;
SELECT tableoid::regclass, * FROM tp_target ORDER BY tid, balance;
ROLLBACK;
BEGIN;
MERGE INTO tp_target t USING tp_source s ON t.tid = s.sid AND s.sid = 3
  WHEN MATCHED THEN DELETE;
SELECT tableoid::regclass, * FROM tp_target ORDER BY tid, balance;
ROLLBACK;

-- an insert into the partition that has AFTER triggers only
BEGIN;
MERGE INTO tp_target t USING (SELECT * FROM tp_source WHERE sid = 7) s ON t.tid = s.sid
  WHEN NOT MATCHED BY TARGET THEN INSERT VALUES (s.sid, s.delta);
SELECT tableoid::regclass, * FROM tp_target ORDER BY tid, balance;
ROLLBACK;

-- the partition key changed: the row triggers of DELETE of the old partition and of INSERT of the new one fire, and the statement triggers of UPDATE
BEGIN;
MERGE INTO tp_target t USING tp_source s ON t.tid = s.sid AND s.sid = 2
  WHEN MATCHED THEN UPDATE SET tid = 3;
SELECT tableoid::regclass, * FROM tp_target ORDER BY tid, balance;
ROLLBACK;
BEGIN;
MERGE INTO tp_target t USING tp_source s ON t.tid = s.sid AND s.sid = 3
  WHEN MATCHED THEN UPDATE SET tid = 9;
SELECT tableoid::regclass, * FROM tp_target ORDER BY tid, balance;
ROLLBACK;
-- a key that changes within its partition is an UPDATE of the row
BEGIN;
MERGE INTO tp_target t USING tp_source s ON t.tid = s.sid AND s.sid = 2
  WHEN MATCHED THEN UPDATE SET tid = 1, balance = 0;
ROLLBACK;

-- all kinds in one statement, with RETURNING
BEGIN;
MERGE INTO tp_target t USING tp_source s ON t.tid = s.sid
  WHEN MATCHED AND s.sid = 2 THEN UPDATE SET balance = t.balance - s.delta
  WHEN MATCHED THEN DELETE
  WHEN NOT MATCHED AND s.sid = 4 THEN INSERT VALUES (s.sid, s.delta)
  WHEN NOT MATCHED THEN INSERT VALUES (s.sid, s.delta * 2)
  RETURNING merge_action() AS act, t.tableoid::regclass AS part, t.*;
SELECT tableoid::regclass, * FROM tp_target ORDER BY tid, balance;
ROLLBACK;
BEGIN;
MERGE INTO tp_target t USING (SELECT * FROM tp_source WHERE sid = 2) s ON t.tid = s.sid
  WHEN MATCHED THEN UPDATE SET balance = t.balance - s.delta
  WHEN NOT MATCHED BY SOURCE AND t.tid = 3 THEN DELETE
  WHEN NOT MATCHED BY SOURCE THEN UPDATE SET balance = -1
  RETURNING merge_action() AS act, t.tableoid::regclass AS part, t.*;
SELECT tableoid::regclass, * FROM tp_target ORDER BY tid, balance;
ROLLBACK;

-- no row is taken: the statement triggers of each action still fire
BEGIN;
MERGE INTO tp_target t USING (SELECT * FROM tp_source WHERE false) s ON t.tid = s.sid
  WHEN MATCHED AND s.delta > 5 THEN DELETE
  WHEN MATCHED THEN UPDATE SET balance = 0
  WHEN NOT MATCHED THEN INSERT VALUES (s.sid, s.delta);
ROLLBACK;

-- a partition as the target: its own statement triggers (none), its row triggers
BEGIN;
MERGE INTO tp1 t USING tp_source s ON t.tid = s.sid
  WHEN MATCHED THEN UPDATE SET balance = t.balance + s.delta
  WHEN NOT MATCHED BY SOURCE THEN DELETE;
SELECT tableoid::regclass, * FROM tp_target ORDER BY tid, balance;
ROLLBACK;

-- a BEFORE ROW trigger of a partition that skips a row, and one that changes the row
CREATE FUNCTION mpt_skip() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
	RAISE NOTICE '% % skips tid %', TG_TABLE_NAME, TG_OP, COALESCE(NEW.tid, OLD.tid);
	IF TG_OP = 'DELETE' THEN
		RETURN NULL;
	END IF;
	RETURN NULL;
END;
$$;
CREATE FUNCTION mpt_bump() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
	NEW.balance := NEW.balance + 1000;
	RETURN NEW;
END;
$$;
DROP TRIGGER merge_bri ON tp1;
DROP TRIGGER merge_bru ON tp1;
DROP TRIGGER merge_brd ON tp1;
CREATE TRIGGER skip_d BEFORE DELETE ON tp1 FOR EACH ROW EXECUTE PROCEDURE mpt_skip();
CREATE TRIGGER skip_u BEFORE UPDATE ON tp1 FOR EACH ROW WHEN (OLD.tid = 1) EXECUTE PROCEDURE mpt_skip();
CREATE TRIGGER bump_i BEFORE INSERT ON tp3 FOR EACH ROW EXECUTE PROCEDURE mpt_bump();
BEGIN;
MERGE INTO tp_target t USING tp_source s ON t.tid = s.sid
  WHEN MATCHED AND s.sid = 2 THEN UPDATE SET balance = 99
  WHEN NOT MATCHED THEN INSERT VALUES (s.sid, s.delta)
  RETURNING merge_action() AS act, t.tableoid::regclass AS part, t.*;
SELECT tableoid::regclass, * FROM tp_target ORDER BY tid, balance;
ROLLBACK;
BEGIN;
MERGE INTO tp_target t USING (SELECT * FROM tp_source WHERE sid = 2) s ON t.tid = s.sid
  WHEN NOT MATCHED BY SOURCE THEN UPDATE SET balance = 98
  RETURNING merge_action() AS act, t.tableoid::regclass AS part, t.*;
SELECT tableoid::regclass, * FROM tp_target ORDER BY tid, balance;
ROLLBACK;
BEGIN;
MERGE INTO tp_target t USING tp_source s ON t.tid = s.sid OR s.sid = 3
  WHEN MATCHED AND t.tid < 3 THEN DELETE;
SELECT tableoid::regclass, * FROM tp_target ORDER BY tid, balance;
ROLLBACK;

-- a row trigger that makes the partition constraint fail
CREATE FUNCTION mpt_move() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
	NEW.tid := 3;
	RETURN NEW;
END;
$$;
CREATE TRIGGER move_i BEFORE INSERT ON tp3 FOR EACH ROW EXECUTE PROCEDURE mpt_move();
MERGE INTO tp_target t USING tp_source s ON t.tid = s.sid
  WHEN NOT MATCHED THEN INSERT VALUES (s.sid, s.delta);
SELECT tableoid::regclass, * FROM tp_target ORDER BY tid, balance;

-- a BEFORE UPDATE trigger of a partition that gives the row the key of another partition: a MERGE into the partition fails
-- the partition constraint
CREATE TABLE mpk_t (a integer, b integer) PARTITION BY LIST (a);
CREATE TABLE mpk_t1 PARTITION OF mpk_t FOR VALUES IN (1, 2);
CREATE TABLE mpk_t2 PARTITION OF mpk_t FOR VALUES IN (3, 4);
CREATE TABLE mpk_s (x integer);
INSERT INTO mpk_s VALUES (1), (2);
INSERT INTO mpk_t VALUES (1, 10), (2, 20);
CREATE FUNCTION mpk_key() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN NEW.a := 3; RETURN NEW; END $$;
CREATE TRIGGER mpk_t1_b BEFORE UPDATE ON mpk_t1 FOR EACH ROW WHEN (OLD.a = 1) EXECUTE FUNCTION mpk_key();
MERGE INTO mpk_t1 t USING mpk_s s ON t.a = s.x AND s.x = 1 WHEN MATCHED THEN UPDATE SET b = 5;
MERGE INTO mpk_t1 t USING mpk_s s ON t.a = s.x AND s.x = 2 WHEN MATCHED THEN UPDATE SET b = 5;
SELECT tableoid::regclass, * FROM mpk_t ORDER BY a;
