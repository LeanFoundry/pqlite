-- MERGE in a WITH item (data-modifying CTE), in SQL functions and in PL/pgSQL

CREATE TABLE tgt (tid integer PRIMARY KEY, balance integer);
CREATE TABLE src (sid integer, delta integer);
CREATE TABLE tgt_log (tid integer NOT NULL, last_change text);
INSERT INTO tgt VALUES (1, 10), (2, 20), (3, 30);
INSERT INTO src VALUES (1, 1), (3, 3), (4, 4);
INSERT INTO tgt_log VALUES (1, 'Original value');

-- the RETURNING list of the item is a table of the main statement
BEGIN;
WITH m AS (
    MERGE INTO tgt t USING src s ON t.tid = s.sid
    WHEN MATCHED AND t.tid >= 2 THEN UPDATE SET balance = t.balance + s.delta
    WHEN NOT MATCHED THEN INSERT (tid, balance) VALUES (s.sid, s.delta)
    WHEN MATCHED AND t.tid < 2 THEN DELETE
    RETURNING merge_action() AS action, old.balance AS old_balance, new.balance AS new_balance, t.*
)
SELECT * FROM m ORDER BY tid;
SELECT * FROM tgt ORDER BY tid;
ROLLBACK;

-- the main statement reads the table as the statement found it
BEGIN;
WITH m AS (
    MERGE INTO tgt t USING src s ON t.tid = s.sid
    WHEN MATCHED THEN DELETE
    WHEN NOT MATCHED THEN INSERT VALUES (s.sid, s.delta)
    RETURNING merge_action() AS action, t.tid
)
SELECT m.action, m.tid, (SELECT count(*) FROM tgt) AS rows_seen FROM m ORDER BY m.tid;
SELECT * FROM tgt ORDER BY tid;
ROLLBACK;

-- an item that the main statement does not read runs all the same, with no RETURNING
BEGIN;
WITH m AS (
    MERGE INTO tgt t USING src s ON t.tid = s.sid
    WHEN MATCHED THEN UPDATE SET balance = 0
)
SELECT count(*) FROM tgt WHERE balance = 0;
SELECT * FROM tgt ORDER BY tid;
ROLLBACK;

-- an item that reads the RETURNING list of another
BEGIN;
WITH m AS (
    MERGE INTO tgt t USING src s ON t.tid = s.sid
    WHEN MATCHED AND t.tid >= 2 THEN UPDATE SET balance = t.balance + s.delta
    WHEN NOT MATCHED THEN INSERT (tid, balance) VALUES (s.sid, s.delta)
    WHEN MATCHED AND t.tid < 2 THEN DELETE
    RETURNING merge_action() AS action, t.tid, new.balance AS new_balance,
              CASE merge_action()
                  WHEN 'INSERT' THEN 'Inserted ' || t.tid
                  WHEN 'UPDATE' THEN 'Added ' || s.delta || ' to balance'
                  WHEN 'DELETE' THEN 'Removed ' || t.tid
              END AS description
), m2 AS (
    MERGE INTO tgt_log l USING m ON l.tid = m.tid
    WHEN MATCHED THEN UPDATE SET last_change = m.description
    WHEN NOT MATCHED THEN INSERT VALUES (m.tid, m.description)
    RETURNING m.action, m.new_balance, merge_action() AS log_action, old.last_change AS old_log, new.last_change AS new_log, l.*
)
SELECT * FROM m2 ORDER BY tid;
SELECT * FROM tgt_log ORDER BY tid;
ROLLBACK;

-- the main statement is an INSERT, DELETE or UPDATE that reads the item
BEGIN;
CREATE TABLE changed (tid integer, what text);
WITH m AS (
    MERGE INTO tgt t USING src s ON t.tid = s.sid
    WHEN MATCHED THEN UPDATE SET balance = t.balance + s.delta
    WHEN NOT MATCHED THEN INSERT VALUES (s.sid, s.delta)
    RETURNING merge_action() AS action, t.tid
)
INSERT INTO changed SELECT tid, action FROM m;
SELECT * FROM changed ORDER BY tid;
WITH m AS (
    MERGE INTO tgt t USING src s ON t.tid = s.sid
    WHEN MATCHED THEN DELETE
    RETURNING t.tid
)
DELETE FROM changed WHERE tid IN (SELECT tid FROM m);
SELECT * FROM changed ORDER BY tid;
ROLLBACK;

-- with other data-modifying items
BEGIN;
WITH ins AS (
    INSERT INTO tgt VALUES (9, 90) RETURNING tid
), m AS (
    MERGE INTO tgt_log l USING (SELECT tid FROM ins) i ON l.tid = i.tid
    WHEN NOT MATCHED THEN INSERT VALUES (i.tid, 'from ins')
    RETURNING l.*
), del AS (
    DELETE FROM src WHERE sid = 4 RETURNING sid
)
SELECT (SELECT count(*) FROM m) AS merged, (SELECT count(*) FROM del) AS deleted;
SELECT * FROM tgt_log ORDER BY tid;
SELECT * FROM src ORDER BY sid;
ROLLBACK;

-- an item that sees a WITH item of the statement as its source
BEGIN;
WITH ds AS (SELECT sid, delta * 100 AS big FROM src),
m AS (
    MERGE INTO tgt t USING ds ON t.tid = ds.sid
    WHEN MATCHED THEN UPDATE SET balance = ds.big
    RETURNING t.*
)
SELECT * FROM m ORDER BY tid;
ROLLBACK;

-- a target row that two source rows match fails the statement and the whole statement is undone
BEGIN;
INSERT INTO src VALUES (1, 100);
WITH m AS (
    MERGE INTO tgt t USING src s ON t.tid = s.sid
    WHEN MATCHED THEN UPDATE SET balance = s.delta
    RETURNING t.tid
)
SELECT * FROM m;
ROLLBACK;
BEGIN;
INSERT INTO tgt_log VALUES (2, 'two');
WITH ins AS (
    INSERT INTO tgt_log VALUES (7, 'seven') RETURNING tid
), m AS (
    MERGE INTO tgt t USING (VALUES (1, 5), (1, 6)) AS s(sid, delta) ON t.tid = s.sid
    WHEN MATCHED THEN UPDATE SET balance = s.delta
    RETURNING t.tid
)
SELECT * FROM m;
ROLLBACK;
SELECT * FROM tgt_log ORDER BY tid;

-- a constraint of the target
WITH m AS (
    MERGE INTO tgt t USING (VALUES (2, 5)) AS s(sid, delta) ON t.tid = s.sid + 1
    WHEN MATCHED THEN UPDATE SET tid = 1
    RETURNING t.tid
)
SELECT * FROM m;
WITH m AS (
    MERGE INTO tgt t USING (VALUES (7, 1)) AS s(sid, delta) ON t.tid = s.sid
    WHEN NOT MATCHED THEN INSERT VALUES (NULL, s.delta)
    RETURNING t.tid
)
SELECT * FROM m;
SELECT * FROM tgt ORDER BY tid;

-- an item with no RETURNING list cannot be read
WITH m AS (
    MERGE INTO tgt t USING src s ON t.tid = s.sid WHEN MATCHED THEN DELETE
)
SELECT * FROM m;

-- a MERGE in a WITH item of a SQL function
BEGIN;
CREATE FUNCTION merge_cte_func(k integer, d integer) RETURNS text
LANGUAGE sql AS
$$
    WITH m AS (
        MERGE INTO tgt t USING (VALUES ($1, $2)) AS s(sid, delta) ON t.tid = s.sid
        WHEN MATCHED THEN UPDATE SET balance = t.balance + s.delta
        WHEN NOT MATCHED THEN INSERT VALUES (s.sid, s.delta)
        RETURNING merge_action() AS action, t.balance
    )
    SELECT action || ' ' || balance FROM m;
$$;
SELECT merge_cte_func(1, 5), merge_cte_func(8, 80);
SELECT * FROM tgt ORDER BY tid;
ROLLBACK;

-- and of PL/pgSQL
BEGIN;
CREATE FUNCTION merge_cte_pl(k integer, d integer) RETURNS text
LANGUAGE plpgsql AS
$$
DECLARE
    r text;
BEGIN
    WITH m AS (
        MERGE INTO tgt t USING (VALUES (k, d)) AS s(sid, delta) ON t.tid = s.sid
        WHEN MATCHED THEN UPDATE SET balance = t.balance + s.delta
        WHEN NOT MATCHED THEN INSERT VALUES (s.sid, s.delta)
        RETURNING merge_action() AS action, t.balance
    )
    SELECT action || ' ' || balance INTO r FROM m;
    RETURN r;
END;
$$;
SELECT merge_cte_pl(2, 5), merge_cte_pl(8, 80);
SELECT * FROM tgt ORDER BY tid;
ROLLBACK;

-- foreign keys of the target of an item are tested at the end of the statement
CREATE TABLE fk_parent (id integer PRIMARY KEY);
CREATE TABLE fk_child (id integer PRIMARY KEY, pid integer REFERENCES fk_parent);
INSERT INTO fk_parent VALUES (1), (2);
INSERT INTO fk_child VALUES (10, 1);
WITH m AS (
    MERGE INTO fk_child c USING (VALUES (11, 5)) AS v(id, pid) ON c.id = v.id
    WHEN NOT MATCHED THEN INSERT VALUES (v.id, v.pid)
    RETURNING c.id
)
SELECT * FROM m;
WITH m AS (
    MERGE INTO fk_parent p USING (VALUES (1)) AS v(id) ON p.id = v.id
    WHEN MATCHED THEN DELETE
    RETURNING p.id
)
SELECT * FROM m;
WITH m AS (
    MERGE INTO fk_parent p USING (VALUES (2)) AS v(id) ON p.id = v.id
    WHEN MATCHED THEN DELETE
    RETURNING p.id
)
SELECT * FROM m;
SELECT * FROM fk_parent ORDER BY id;
