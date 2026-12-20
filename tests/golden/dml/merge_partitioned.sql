-- MERGE into a partitioned table: LIST and RANGE, sub-partitions, the partition key changed by an action, tableoid and RETURNING, the errors of routing
CREATE TABLE pa_target (tid integer, balance float, val text) PARTITION BY LIST (tid);
CREATE TABLE part1 PARTITION OF pa_target FOR VALUES IN (1,4);
CREATE TABLE part2 PARTITION OF pa_target FOR VALUES IN (2,5,6);
CREATE TABLE part3 PARTITION OF pa_target FOR VALUES IN (3,8,9);
CREATE TABLE part4 PARTITION OF pa_target DEFAULT;
CREATE TABLE pa_source (sid integer, delta float);
INSERT INTO pa_source SELECT id, id * 10 FROM generate_series(1,14) AS id;
INSERT INTO pa_target SELECT id, id * 100, 'initial' FROM generate_series(1,15,2) AS id;

-- every kind of action; the rows go to the partitions of their keys
BEGIN;
MERGE INTO pa_target t USING pa_source s ON t.tid = s.sid
  WHEN MATCHED THEN UPDATE SET balance = balance + delta, val = val || ' updated by merge'
  WHEN NOT MATCHED THEN INSERT VALUES (sid, delta, 'inserted by merge')
  WHEN NOT MATCHED BY SOURCE THEN UPDATE SET val = val || ' not matched by source';
SELECT tableoid::regclass, * FROM pa_target ORDER BY tid, val;
ROLLBACK;

-- a constant condition in ON
BEGIN;
MERGE INTO pa_target t USING pa_source s ON t.tid = s.sid AND tid = 1
  WHEN MATCHED THEN UPDATE SET balance = balance + delta, val = val || ' updated by merge'
  WHEN NOT MATCHED THEN INSERT VALUES (sid, delta, 'inserted by merge')
  WHEN NOT MATCHED BY SOURCE THEN UPDATE SET val = val || ' not matched by source';
SELECT tableoid::regclass, * FROM pa_target ORDER BY tid, val;
ROLLBACK;

-- the partition key changed: the row moves to another partition
BEGIN;
MERGE INTO pa_target t USING pa_source s ON t.tid = s.sid
  WHEN MATCHED THEN UPDATE SET tid = tid + 1, balance = balance + delta, val = val || ' updated by merge'
  WHEN NOT MATCHED THEN INSERT VALUES (sid, delta, 'inserted by merge')
  WHEN NOT MATCHED BY SOURCE THEN UPDATE SET tid = 1, val = val || ' not matched by source';
SELECT tableoid::regclass, * FROM pa_target ORDER BY tid, val;
ROLLBACK;

-- RETURNING: tableoid is the partition of the new row, and for DELETE of the old one
BEGIN;
MERGE INTO pa_target t USING pa_source s ON t.tid = s.sid AND t.tid = 1
  WHEN MATCHED THEN UPDATE SET tid = tid + 1, balance = balance + delta, val = val || ' updated by merge'
  RETURNING merge_action(), old.*, new.*, t.*;
SELECT * FROM pa_target ORDER BY tid;
ROLLBACK;
BEGIN;
MERGE INTO pa_target t USING pa_source s ON t.tid = s.sid
  WHEN MATCHED AND s.sid < 6 THEN DELETE
  WHEN MATCHED THEN UPDATE SET tid = 4
  WHEN NOT MATCHED AND s.sid > 12 THEN INSERT VALUES (s.sid, s.delta, 'new')
  RETURNING merge_action() AS act, t.tableoid::regclass AS part, old.tid AS old_tid, new.tid AS new_tid, t.val;
ROLLBACK;
BEGIN;
MERGE INTO pa_target t USING pa_source s ON t.tid = s.sid AND s.sid < 9
  WHEN MATCHED THEN UPDATE SET tid = 7
  WHEN NOT MATCHED AND s.sid = 10 THEN INSERT VALUES (s.sid, s.delta, 'new')
  RETURNING merge_action() AS act, t.tableoid::regclass AS part, t.tid, t.val;
ROLLBACK;

-- DELETE and NOT MATCHED BY SOURCE
BEGIN;
MERGE INTO pa_target t USING (SELECT * FROM pa_source WHERE sid IN (1, 2, 3, 4)) s ON t.tid = s.sid
  WHEN MATCHED THEN DELETE
  WHEN NOT MATCHED BY SOURCE AND t.tid > 10 THEN DELETE;
SELECT tableoid::regclass, tid FROM pa_target ORDER BY tid;
ROLLBACK;

-- an empty target, and a DO NOTHING clause
BEGIN;
TRUNCATE pa_target;
MERGE INTO pa_target t USING (VALUES (10, 100)) AS s(sid, delta) ON t.tid = s.sid
  WHEN NOT MATCHED THEN INSERT VALUES (1, 10, 'inserted by merge')
  WHEN MATCHED THEN DO NOTHING;
SELECT tableoid::regclass, * FROM pa_target ORDER BY tid, val;
ROLLBACK;

-- a target row that two source rows match
BEGIN;
INSERT INTO pa_source VALUES (1, 1), (2, 2);
MERGE INTO pa_target t USING pa_source s ON t.tid = s.sid AND t.tid < 3
  WHEN MATCHED THEN UPDATE SET val = 'twice';
ROLLBACK;
BEGIN;
INSERT INTO pa_source VALUES (5, 1);
MERGE INTO pa_target t USING pa_source s ON t.tid = s.sid
  WHEN MATCHED AND s.delta = 50 THEN DELETE
  WHEN MATCHED THEN UPDATE SET val = 'twice';
ROLLBACK;

-- a row that no partition takes
CREATE TABLE pn_target (tid integer, val text) PARTITION BY LIST (tid);
CREATE TABLE pn1 PARTITION OF pn_target FOR VALUES IN (1, 2);
CREATE TABLE pn2 PARTITION OF pn_target FOR VALUES IN (3);
INSERT INTO pn_target VALUES (1, 'a'), (3, 'c');
MERGE INTO pn_target t USING pa_source s ON t.tid = s.sid
  WHEN NOT MATCHED THEN INSERT VALUES (s.sid, 'new');
MERGE INTO pn_target t USING pa_source s ON t.tid = s.sid AND s.sid < 4
  WHEN MATCHED THEN UPDATE SET tid = t.tid + 10, val = 'moved';
MERGE INTO pn_target t USING (VALUES (2, 'x')) AS s(sid, v) ON t.tid = s.sid
  WHEN NOT MATCHED THEN INSERT VALUES (s.sid + 20, s.v);
SELECT tableoid::regclass, * FROM pn_target ORDER BY tid;

-- RANGE with sub-partitions
CREATE TABLE pb_target (logts timestamp, tid integer, balance float, val text) PARTITION BY RANGE (logts);
CREATE TABLE part_m01 PARTITION OF pb_target FOR VALUES FROM ('2017-01-01') TO ('2017-02-01') PARTITION BY LIST (tid);
CREATE TABLE part_m01_odd PARTITION OF part_m01 FOR VALUES IN (1,3,5,7,9);
CREATE TABLE part_m01_even PARTITION OF part_m01 FOR VALUES IN (2,4,6,8);
CREATE TABLE part_m02 PARTITION OF pb_target FOR VALUES FROM ('2017-02-01') TO ('2017-03-01') PARTITION BY LIST (tid);
CREATE TABLE part_m02_odd PARTITION OF part_m02 FOR VALUES IN (1,3,5,7,9);
CREATE TABLE part_m02_even PARTITION OF part_m02 FOR VALUES IN (2,4,6,8);
CREATE TABLE pb_source (sid integer, delta float);
INSERT INTO pb_source SELECT id, id * 10 FROM generate_series(1,14) AS id;
INSERT INTO pb_target SELECT '2017-01-31', id, id * 100, 'initial' FROM generate_series(1,9,3) AS id;
INSERT INTO pb_target SELECT '2017-02-28', id, id * 100, 'initial' FROM generate_series(2,9,3) AS id;
BEGIN;
MERGE INTO pb_target t USING (SELECT '2017-01-15' AS slogts, * FROM pb_source WHERE sid < 10) s ON t.tid = s.sid
  WHEN MATCHED THEN UPDATE SET balance = balance + delta, val = val || ' updated by merge'
  WHEN NOT MATCHED THEN INSERT VALUES (slogts::timestamp, sid, delta, 'inserted by merge')
  RETURNING merge_action(), old.*, new.*, t.*;
SELECT tableoid::regclass, * FROM pb_target ORDER BY tid;
ROLLBACK;
-- the key of a level changed: a row moves between sub-partitions, and from one partition to another
BEGIN;
MERGE INTO pb_target t USING pb_source s ON t.tid = s.sid
  WHEN MATCHED AND s.sid = 1 THEN UPDATE SET tid = 2
  WHEN MATCHED AND s.sid = 5 THEN UPDATE SET logts = '2017-02-10'
  WHEN MATCHED AND s.sid = 8 THEN UPDATE SET logts = '2017-01-10', tid = 3
  WHEN NOT MATCHED AND s.sid = 9 THEN INSERT VALUES ('2017-02-02', 9, 1, 'x')
  RETURNING merge_action() AS act, t.tableoid::regclass AS part, t.tid, t.logts;
SELECT tableoid::regclass, * FROM pb_target ORDER BY logts, tid;
ROLLBACK;
-- no partition at the second level, and no partition at the first
MERGE INTO pb_target t USING pb_source s ON t.tid = s.sid AND s.sid = 1
  WHEN MATCHED THEN UPDATE SET tid = 12;
MERGE INTO pb_target t USING pb_source s ON t.tid = s.sid AND s.sid = 1
  WHEN MATCHED THEN UPDATE SET logts = '2018-01-01';
MERGE INTO pb_target t USING pb_source s ON t.tid = 100
  WHEN NOT MATCHED THEN INSERT VALUES ('2017-01-15', 11, 1, 'y');

-- a partitioned table with a primary key
CREATE TABLE pk_target (tid integer PRIMARY KEY, v text) PARTITION BY RANGE (tid);
CREATE TABLE pk1 PARTITION OF pk_target FOR VALUES FROM (0) TO (10);
CREATE TABLE pk2 PARTITION OF pk_target FOR VALUES FROM (10) TO (20);
INSERT INTO pk_target VALUES (1, 'a'), (12, 'b');
MERGE INTO pk_target t USING (VALUES (1), (3), (13)) AS s(sid) ON t.tid = s.sid
  WHEN MATCHED THEN UPDATE SET tid = tid + 8
  WHEN NOT MATCHED THEN INSERT VALUES (s.sid, 'n');
SELECT tableoid::regclass, * FROM pk_target ORDER BY tid;
MERGE INTO pk_target t USING (VALUES (9), (13)) AS s(sid) ON t.tid = s.sid
  WHEN MATCHED AND s.sid = 9 THEN UPDATE SET tid = tid + 5
  WHEN MATCHED THEN UPDATE SET tid = tid - 8;
SELECT tableoid::regclass, * FROM pk_target ORDER BY tid;
MERGE INTO pk_target t USING (VALUES (3)) AS s(sid) ON t.tid = s.sid
  WHEN MATCHED THEN UPDATE SET tid = NULL;

-- a partitioned table without partitions
CREATE TABLE pe_target (tid integer) PARTITION BY LIST (tid);
MERGE INTO pe_target t USING pa_source s ON t.tid = s.sid
  WHEN NOT MATCHED THEN INSERT VALUES (s.sid);
MERGE INTO pe_target t USING pa_source s ON t.tid = s.sid
  WHEN MATCHED THEN DELETE;

-- a partition as the target: only the rows of the partition match
BEGIN;
MERGE INTO part1 t USING pa_source s ON t.tid = s.sid
  WHEN MATCHED THEN UPDATE SET val = 'part1'
  WHEN NOT MATCHED BY SOURCE THEN UPDATE SET val = 'by source';
SELECT tableoid::regclass, * FROM pa_target ORDER BY tid;
ROLLBACK;
BEGIN;
MERGE INTO part3 t USING pa_source s ON t.tid = s.sid
  WHEN MATCHED THEN DELETE
  RETURNING merge_action(), t.tableoid::regclass, t.tid;
SELECT tableoid::regclass, tid FROM pa_target ORDER BY tid;
ROLLBACK;
BEGIN;
MERGE INTO part_m01_odd t USING pb_source s ON t.tid = s.sid
  WHEN MATCHED THEN DELETE;
SELECT tableoid::regclass, tid FROM pb_target ORDER BY tid;
ROLLBACK;
-- an intermediate partition
BEGIN;
MERGE INTO part_m02 t USING pb_source s ON t.tid = s.sid
  WHEN MATCHED THEN UPDATE SET val = 'm02'
  RETURNING merge_action(), t.tableoid::regclass, t.tid, t.val;
SELECT tableoid::regclass, tid, val FROM pb_target ORDER BY tid;
ROLLBACK;

-- a target with a NOT NULL column, a CHECK, a default, a foreign key and a dropped column, in a WITH item, a prepared statement and a function
CREATE TABLE ex_ref (id int PRIMARY KEY);
INSERT INTO ex_ref VALUES (1), (2), (3), (4), (5), (6), (7), (8);
CREATE TABLE ex_t (a int NOT NULL, b int DEFAULT 5 CHECK (b < 1000), c text, fk int REFERENCES ex_ref) PARTITION BY RANGE (a);
CREATE TABLE ex_t1 PARTITION OF ex_t FOR VALUES FROM (0) TO (5);
CREATE TABLE ex_t2 PARTITION OF ex_t FOR VALUES FROM (5) TO (10);
ALTER TABLE ex_t DROP COLUMN c;
CREATE TABLE ex_s (x int, y int);
INSERT INTO ex_s VALUES (1, 1), (2, 2), (6, 6), (7, 7);
INSERT INTO ex_t VALUES (1, 1, 1), (6, 6, 6);
WITH m AS (MERGE INTO ex_t t USING ex_s s ON t.a = s.x WHEN MATCHED THEN UPDATE SET b = t.b + s.y WHEN NOT MATCHED THEN INSERT (a, fk) VALUES (s.x, s.y) RETURNING merge_action() AS act, t.tableoid::regclass AS part, t.a, t.b)
SELECT * FROM m ORDER BY a;
SELECT tableoid::regclass, * FROM ex_t ORDER BY a;
-- tableoid in a condition
MERGE INTO ex_t t USING ex_s s ON t.a = s.x AND t.tableoid = 'ex_t1'::regclass WHEN MATCHED THEN UPDATE SET b = 100;
SELECT tableoid::regclass, * FROM ex_t ORDER BY a;
PREPARE ex_pm (int) AS MERGE INTO ex_t t USING ex_s s ON t.a = s.x WHEN MATCHED AND s.y > $1 THEN DELETE RETURNING t.a;
EXECUTE ex_pm(5);
EXECUTE ex_pm(0);
SELECT tableoid::regclass, * FROM ex_t ORDER BY a;
-- the constraints of the table
MERGE INTO ex_t t USING (VALUES (3, 4)) s(x, y) ON t.a = s.x WHEN NOT MATCHED THEN INSERT (a, fk) VALUES (s.x, s.y);
MERGE INTO ex_t t USING (VALUES (3, 99)) s(x, y) ON t.a = s.x WHEN MATCHED THEN UPDATE SET a = NULL;
MERGE INTO ex_t t USING (VALUES (3, 99)) s(x, y) ON t.a = s.x WHEN MATCHED THEN UPDATE SET b = 5000;
MERGE INTO ex_t t USING (VALUES (13, 99)) s(x, y) ON t.a = s.x WHEN NOT MATCHED THEN INSERT (a, b) VALUES (4, 5000);
MERGE INTO ex_t t USING (VALUES (8, 99)) s(x, y) ON t.a = s.x WHEN NOT MATCHED THEN INSERT (a, b) VALUES (s.x, DEFAULT);
SELECT tableoid::regclass, * FROM ex_t ORDER BY a;
-- the tree as the source, and as its own source
CREATE TABLE ex_q (a int, b int);
INSERT INTO ex_q VALUES (3, 0), (8, 0), (9, 0);
MERGE INTO ex_q USING ex_t ON ex_q.a = ex_t.a WHEN MATCHED THEN UPDATE SET b = ex_t.b;
SELECT * FROM ex_q ORDER BY a;
MERGE INTO ex_t t USING ex_t o ON t.a = o.a + 1 WHEN MATCHED THEN UPDATE SET b = o.b + 1000;
SELECT tableoid::regclass, * FROM ex_t ORDER BY a;
-- a statement that fails leaves the tree as it was
BEGIN;
MERGE INTO ex_t t USING ex_s s ON t.a = s.x WHEN MATCHED AND s.x = 1 THEN UPDATE SET b = 3 WHEN MATCHED THEN UPDATE SET b = 5000;
ROLLBACK;
SELECT tableoid::regclass, * FROM ex_t ORDER BY a;
-- functions: PL/pgSQL with FOUND, SQL with RETURNING, and a sequence in the source
CREATE FUNCTION ex_f(k int) RETURNS boolean LANGUAGE plpgsql AS $$
BEGIN
  MERGE INTO ex_t t USING ex_s s ON t.a = s.x WHEN MATCHED THEN UPDATE SET b = t.b + k WHEN NOT MATCHED THEN INSERT (a, b) VALUES (s.x, s.y + k);
  RETURN FOUND;
END $$;
SELECT ex_f(10);
CREATE FUNCTION ex_g(k int) RETURNS SETOF int LANGUAGE sql AS $$
  MERGE INTO ex_t t USING ex_s s ON t.a = s.x WHEN MATCHED THEN UPDATE SET a = t.a + k RETURNING t.a $$;
SELECT * FROM ex_g(1) ORDER BY 1;
SELECT tableoid::regclass, * FROM ex_t ORDER BY a, b;
CREATE SEQUENCE ex_sq;
MERGE INTO ex_t t USING (SELECT nextval('ex_sq') AS n, x FROM ex_s) u ON t.a = u.x + 100 WHEN NOT MATCHED THEN INSERT (a, b) VALUES (u.x, u.n);
SELECT tableoid::regclass, a, b FROM ex_t ORDER BY a, b;
-- a column added and a partition made after one was dropped
ALTER TABLE ex_t ADD COLUMN c text DEFAULT 'd';
ALTER TABLE ex_t DROP COLUMN b;
CREATE TABLE ex_t3 PARTITION OF ex_t FOR VALUES FROM (50) TO (60);
MERGE INTO ex_t t USING ex_s s ON t.a = s.x WHEN MATCHED THEN UPDATE SET c = 'm' WHEN NOT MATCHED THEN INSERT (a) VALUES (s.x + 49);
SELECT tableoid::regclass, a, c FROM ex_t ORDER BY a, c;
MERGE INTO ex_t t USING ex_s s ON t.a = s.x AND s.x = 2 WHEN MATCHED THEN UPDATE SET a = 50 RETURNING t.a, t.c, s.*, t.tableoid::regclass;

CREATE TABLE wp (a int, b int) PARTITION BY LIST (a);
CREATE TABLE wp1 PARTITION OF wp FOR VALUES IN (1, 2);
CREATE TABLE wp2 PARTITION OF wp FOR VALUES IN (3, 4);
CREATE TABLE ws (x int, y int);
INSERT INTO ws VALUES (1, 10), (2, 20), (3, 30), (9, 90);
INSERT INTO wp VALUES (1, 1), (2, 2), (3, 3), (4, 4);
-- a MERGE into a partition as a WITH item
WITH m AS (MERGE INTO wp1 t USING ws s ON t.a = s.x WHEN MATCHED THEN UPDATE SET b = t.b + s.y RETURNING merge_action() AS act, t.a, t.b, t.tableoid::regclass AS part)
SELECT * FROM m ORDER BY a;
SELECT tableoid::regclass, * FROM wp ORDER BY a;
WITH m AS (MERGE INTO wp2 t USING ws s ON t.a = s.x WHEN MATCHED THEN DELETE RETURNING t.a)
SELECT count(*) FROM m;
SELECT tableoid::regclass, * FROM wp ORDER BY a;
-- the partitioned table as its own source
MERGE INTO wp t USING wp o ON t.a = o.a + 1 WHEN MATCHED THEN UPDATE SET b = o.b + 100;
SELECT tableoid::regclass, * FROM wp ORDER BY a;
MERGE INTO wp t USING wp o ON t.a = o.a WHEN MATCHED AND o.b > 100 THEN DELETE WHEN NOT MATCHED THEN INSERT VALUES (o.a + 1, o.b);
SELECT tableoid::regclass, * FROM wp ORDER BY a, b;
MERGE INTO wp1 t USING wp o ON t.a = o.a WHEN MATCHED THEN UPDATE SET b = o.b + 1;
SELECT tableoid::regclass, * FROM wp ORDER BY a, b;

-- OLD.tableoid and NEW.tableoid of RETURNING: the partition of the old and of the new row, NULL for the side that the action lacks
CREATE TABLE mo_t (a integer, b integer) PARTITION BY RANGE (a);
CREATE TABLE mo_t1 PARTITION OF mo_t FOR VALUES FROM (0) TO (10) PARTITION BY LIST (b);
CREATE TABLE mo_t1x PARTITION OF mo_t1 FOR VALUES IN (1);
CREATE TABLE mo_t1y PARTITION OF mo_t1 FOR VALUES IN (2);
CREATE TABLE mo_t2 PARTITION OF mo_t FOR VALUES FROM (10) TO (20);
CREATE TABLE mo_plain (a integer, b integer);
CREATE TABLE mo_s (x integer);
INSERT INTO mo_s VALUES (1), (2), (3), (4);
INSERT INTO mo_t VALUES (1, 1), (2, 1), (3, 1), (4, 1);
INSERT INTO mo_plain VALUES (1, 1), (2, 1), (3, 1);
MERGE INTO mo_t t USING mo_s s ON t.a = s.x
  WHEN MATCHED AND s.x = 1 THEN UPDATE SET a = 12
  WHEN MATCHED AND s.x = 2 THEN UPDATE SET b = 2
  WHEN MATCHED AND s.x = 3 THEN DELETE
  WHEN MATCHED THEN UPDATE SET a = a + 1
  RETURNING merge_action(), t.a, old.tableoid::regclass AS old_part, new.tableoid::regclass AS new_part, t.tableoid::regclass AS part;
MERGE INTO mo_t t USING (VALUES (7)) s(x) ON t.a = s.x WHEN NOT MATCHED THEN INSERT VALUES (s.x, 2)
  RETURNING merge_action(), t.a, old.tableoid::regclass AS old_part, new.tableoid::regclass AS new_part, t.tableoid::regclass AS part;
MERGE INTO mo_plain t USING mo_s s ON t.a = s.x
  WHEN MATCHED AND s.x = 3 THEN DELETE WHEN MATCHED THEN UPDATE SET b = 5
  WHEN NOT MATCHED THEN INSERT VALUES (s.x, 9)
  RETURNING merge_action(), t.a, old.tableoid::regclass AS old_part, new.tableoid::regclass AS new_part, t.tableoid::regclass AS part;
-- a partition that is partitioned as the target: its own key moves the row within it
MERGE INTO mo_t1 t USING (VALUES (5)) s(x) ON t.a = s.x WHEN MATCHED THEN UPDATE SET b = 1
  RETURNING merge_action(), t.a, t.b, old.tableoid::regclass AS old_part, new.tableoid::regclass AS new_part;
MERGE INTO mo_t1 t USING (VALUES (5)) s(x) ON t.a = s.x WHEN MATCHED THEN UPDATE SET b = 7;
SELECT tableoid::regclass, * FROM mo_t ORDER BY a, b;
