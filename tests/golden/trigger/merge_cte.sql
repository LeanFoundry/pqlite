-- MERGE in a WITH item on a table with triggers: the BEFORE triggers run with the item, the AFTER triggers when the whole statement is done
CREATE TABLE tc_target (tid integer PRIMARY KEY, balance integer);
CREATE TABLE tc_source (sid integer, delta integer);
CREATE TABLE tc_other (id integer);
INSERT INTO tc_target VALUES (1, 10), (2, 20), (3, 30);
INSERT INTO tc_source VALUES (2, 5), (3, 20), (4, 40);

CREATE FUNCTION tc_log() RETURNS trigger LANGUAGE plpgsql AS $$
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
		IF TG_OP = 'INSERT' AND NEW.tid = 5 THEN
			RETURN NULL;
		END IF;
		NEW.balance := NEW.balance + 1;
		RETURN NEW;
	END IF;
	RETURN NULL;
END;
$$;
CREATE TRIGGER mc_bsi BEFORE INSERT ON tc_target FOR EACH STATEMENT EXECUTE PROCEDURE tc_log();
CREATE TRIGGER mc_bsu BEFORE UPDATE ON tc_target FOR EACH STATEMENT EXECUTE PROCEDURE tc_log();
CREATE TRIGGER mc_bsd BEFORE DELETE ON tc_target FOR EACH STATEMENT EXECUTE PROCEDURE tc_log();
CREATE TRIGGER mc_asi AFTER INSERT ON tc_target FOR EACH STATEMENT EXECUTE PROCEDURE tc_log();
CREATE TRIGGER mc_asu AFTER UPDATE ON tc_target FOR EACH STATEMENT EXECUTE PROCEDURE tc_log();
CREATE TRIGGER mc_asd AFTER DELETE ON tc_target FOR EACH STATEMENT EXECUTE PROCEDURE tc_log();
CREATE TRIGGER mc_bri BEFORE INSERT ON tc_target FOR EACH ROW EXECUTE PROCEDURE tc_log();
CREATE TRIGGER mc_bru BEFORE UPDATE ON tc_target FOR EACH ROW EXECUTE PROCEDURE tc_log();
CREATE TRIGGER mc_brd BEFORE DELETE ON tc_target FOR EACH ROW EXECUTE PROCEDURE tc_log();
CREATE TRIGGER mc_ari AFTER INSERT ON tc_target FOR EACH ROW EXECUTE PROCEDURE tc_log();
CREATE TRIGGER mc_aru AFTER UPDATE ON tc_target FOR EACH ROW EXECUTE PROCEDURE tc_log();
CREATE TRIGGER mc_ard AFTER DELETE ON tc_target FOR EACH ROW EXECUTE PROCEDURE tc_log();

-- RETURNING shows the rows as the BEFORE triggers made them; the AFTER triggers come once the main statement is done
BEGIN;
WITH m AS (
  MERGE INTO tc_target t USING tc_source s ON t.tid = s.sid
    WHEN MATCHED AND s.sid = 3 THEN DELETE
    WHEN MATCHED THEN UPDATE SET balance = t.balance + s.delta
    WHEN NOT MATCHED THEN INSERT VALUES (s.sid, s.delta)
    RETURNING merge_action() AS action, t.tid, t.balance
)
SELECT * FROM m ORDER BY tid;
SELECT * FROM tc_target ORDER BY tid;
ROLLBACK;

-- a BEFORE ROW trigger that returns NULL skips the row: it is not returned and has no AFTER trigger
BEGIN;
WITH m AS (
  MERGE INTO tc_target t USING (VALUES (4, 40), (5, 50)) AS s(sid, delta) ON t.tid = s.sid
    WHEN NOT MATCHED THEN INSERT VALUES (s.sid, s.delta)
    RETURNING t.tid
)
SELECT * FROM m ORDER BY tid;
ROLLBACK;

-- the main statement is an INSERT that reads the item
BEGIN;
WITH m AS (
  MERGE INTO tc_target t USING tc_source s ON t.tid = s.sid
    WHEN MATCHED THEN UPDATE SET balance = t.balance + s.delta
    RETURNING t.tid
)
INSERT INTO tc_other SELECT tid FROM m;
SELECT * FROM tc_other ORDER BY id;
ROLLBACK;

-- an item that the main statement does not read
BEGIN;
WITH m AS (
  MERGE INTO tc_target t USING tc_source s ON t.tid = s.sid
    WHEN MATCHED AND s.sid = 2 THEN DELETE
)
SELECT count(*) FROM tc_target;
ROLLBACK;

-- an error after the BEFORE triggers ran: no AFTER trigger fires
BEGIN;
WITH m AS (
  MERGE INTO tc_target t USING (VALUES (1, 5), (1, 6)) AS s(sid, delta) ON t.tid = s.sid
    WHEN MATCHED THEN UPDATE SET balance = s.delta
    RETURNING t.tid
)
SELECT * FROM m;
ROLLBACK;

-- the main statement reads the table as the statement found it
BEGIN;
WITH m AS (
  MERGE INTO tc_target t USING tc_source s ON t.tid = s.sid
    WHEN NOT MATCHED THEN INSERT VALUES (s.sid, s.delta)
    RETURNING t.tid
)
SELECT (SELECT count(*) FROM tc_target) AS before_count, count(*) AS merged FROM m;
SELECT count(*) FROM tc_target;
ROLLBACK;
