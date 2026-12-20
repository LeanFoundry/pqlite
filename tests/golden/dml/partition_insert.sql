-- INSERT, COPY and MERGE into a partition, and an UPDATE of a partition key on a partition: the row goes to the table of the tree, must meet
-- the partition constraint of the partition (ancestors and own bound), and an intermediate partition routes within its sub-tree
CREATE TABLE pin_r (a integer, b text DEFAULT 'root', c integer) PARTITION BY RANGE (a);
CREATE TABLE pin_r1 PARTITION OF pin_r FOR VALUES FROM (1) TO (10);
CREATE TABLE pin_r2 PARTITION OF pin_r FOR VALUES FROM (10) TO (20) PARTITION BY LIST (c);
CREATE TABLE pin_r2a PARTITION OF pin_r2 FOR VALUES IN (1, 2);
CREATE TABLE pin_r2b PARTITION OF pin_r2 FOR VALUES IN (3);
CREATE TABLE pin_r3 PARTITION OF pin_r DEFAULT;
ALTER TABLE pin_r1 ALTER COLUMN b SET DEFAULT 'one';

-- one row, several rows, a SELECT; the default of the partition, the default of the table when the row goes in through it
INSERT INTO pin_r1 VALUES (1, 'x', 1);
INSERT INTO pin_r1 (a, c) VALUES (2, 2) RETURNING tableoid::regclass, *;
INSERT INTO pin_r1 VALUES (3, 'm', 3), (4, DEFAULT, 4) RETURNING tableoid::regclass, *;
INSERT INTO pin_r1 (a, c) SELECT g, g FROM generate_series(5, 7) g RETURNING *;
INSERT INTO pin_r (a, c) VALUES (8, 8) RETURNING tableoid::regclass, *;
INSERT INTO pin_r1 (a, c) SELECT a + 4, c FROM pin_r1 WHERE a < 3 RETURNING *;
SELECT tableoid::regclass, * FROM pin_r ORDER BY a, c;

-- a row that is not in the partition is 23514 with the row in the DETAIL, nothing of the statement is kept
INSERT INTO pin_r1 VALUES (10, 'bad', 1);
INSERT INTO pin_r1 VALUES (0, 'bad', 1);
INSERT INTO pin_r1 VALUES (NULL, 'bad', 1);
INSERT INTO pin_r1 VALUES (9, 'ok', 1), (20, 'bad', 2);
INSERT INTO pin_r1 (a, c) SELECT g, g FROM generate_series(8, 11) g;
SELECT count(*) FROM pin_r1;

-- the constraints of the partition come first: NOT NULL and CHECK before the partition constraint
ALTER TABLE pin_r1 ADD CONSTRAINT pin_r1_c CHECK (c > 0);
ALTER TABLE pin_r1 ALTER COLUMN b SET NOT NULL;
INSERT INTO pin_r1 VALUES (10, 'bad', 0);
INSERT INTO pin_r1 VALUES (10, NULL, 1);
INSERT INTO pin_r1 VALUES (10, 'bad', 1);
ALTER TABLE pin_r1 DROP CONSTRAINT pin_r1_c;
ALTER TABLE pin_r1 ALTER COLUMN b DROP NOT NULL;

-- an intermediate partition: its own constraint first, then the routing within it
INSERT INTO pin_r2 VALUES (11, 'p', 1), (12, 'p', 3), (13, 'p', 2) RETURNING tableoid::regclass, *;
INSERT INTO pin_r2 (a, c) VALUES (14, 1) RETURNING tableoid::regclass, *;
INSERT INTO pin_r2 VALUES (5, 'x', 1);
INSERT INTO pin_r2 VALUES (11, 'x', 9);
INSERT INTO pin_r2 VALUES (11, 'x', NULL);
INSERT INTO pin_r2 VALUES (11, 'x', 9), (5, 'x', 1);
INSERT INTO pin_r2 VALUES (20, 'x', 1);

-- a leaf below it checks the whole constraint: the list of its own table and the range above
INSERT INTO pin_r2a VALUES (15, 'q', 2) RETURNING tableoid::regclass, *;
INSERT INTO pin_r2a VALUES (15, 'x', 3);
INSERT INTO pin_r2a VALUES (25, 'x', 1);
INSERT INTO pin_r2b VALUES (16, 'x', 1);
INSERT INTO pin_r2b VALUES (16, 'x', 3) RETURNING tableoid::regclass, *;

-- the default partition has the rows that no other partition takes
INSERT INTO pin_r3 VALUES (30, 'd', 1), (NULL, 'd', 2) RETURNING tableoid::regclass, *;
INSERT INTO pin_r3 VALUES (5, 'x', 1);
INSERT INTO pin_r3 VALUES (15, 'x', 1);
SELECT tableoid::regclass, * FROM pin_r ORDER BY a, c, b;

-- COPY into a partition: the same constraint, the default of the partition, a failing line stops the statement
COPY pin_r1 (a, c) FROM STDIN;
2	20
3	30
\.
COPY pin_r1 FROM STDIN;
4	copy	40
5	copy	50
10	copy	60
\.
COPY pin_r2 (a, c) FROM STDIN;
17	1
18	3
\.
COPY pin_r2 (a, c) FROM STDIN;
17	1
18	7
\.
COPY pin_r2a FROM STDIN;
19	copy	2
19	copy	3
\.
SELECT tableoid::regclass, * FROM pin_r WHERE b = 'copy' OR c IN (20, 30) OR a IN (17, 18, 19) ORDER BY a, c, b;

-- ON CONFLICT DO NOTHING
CREATE TABLE pin_u (id integer PRIMARY KEY, v text) PARTITION BY RANGE (id);
CREATE TABLE pin_u1 PARTITION OF pin_u FOR VALUES FROM (1) TO (10);
CREATE TABLE pin_u2 PARTITION OF pin_u FOR VALUES FROM (10) TO (20);
INSERT INTO pin_u1 VALUES (1, 'a'), (2, 'b');
INSERT INTO pin_u1 VALUES (1, 'dup'), (3, 'c') ON CONFLICT DO NOTHING RETURNING *;
INSERT INTO pin_u1 VALUES (2, 'dup'), (4, 'd') ON CONFLICT (id) DO NOTHING RETURNING *;
INSERT INTO pin_u1 VALUES (12, 'out') ON CONFLICT DO NOTHING;
INSERT INTO pin_u1 VALUES (1, 'dup') ON CONFLICT (v) DO NOTHING;
SELECT tableoid::regclass, * FROM pin_u ORDER BY id;

-- an UPDATE of a key on a partition: the row stays in the partition, or the statement fails
WITH u AS (UPDATE pin_r1 SET a = a + 1 WHERE a IN (1, 3) RETURNING *) SELECT * FROM u ORDER BY a, c, b;
UPDATE pin_r1 SET a = 11 WHERE a = 2 AND c = 2;
UPDATE pin_r1 SET a = NULL WHERE a = 2 AND c = 2;
UPDATE pin_r1 SET a = 0, c = 0 WHERE a = 2 AND c = 2 RETURNING *;
WITH u AS (UPDATE pin_r1 SET c = c + 1000 WHERE a = 2 RETURNING *) SELECT * FROM u ORDER BY a, c, b;
WITH u AS (UPDATE pin_r1 SET a = 9 - a WHERE a < 5 RETURNING *) SELECT * FROM u ORDER BY a, c, b;
UPDATE pin_r1 SET a = 20 - a WHERE a < 5;
SELECT tableoid::regclass, * FROM pin_r1 ORDER BY a, c;

-- an UPDATE of an intermediate partition moves a row within it, and fails when it would leave it
WITH u AS (UPDATE pin_r2 SET c = 3 WHERE c = 1 RETURNING tableoid::regclass, *) SELECT * FROM u ORDER BY a, c;
WITH u AS (UPDATE pin_r2 SET c = c - 1 WHERE c = 3 RETURNING tableoid::regclass, *) SELECT * FROM u ORDER BY a, c;
UPDATE pin_r2 SET a = a - 10 WHERE a = 11;
UPDATE pin_r2 SET c = 9 WHERE a = 11;
UPDATE pin_r2 SET a = 5 WHERE a = 12;
SELECT tableoid::regclass, * FROM pin_r2 ORDER BY a, c;
UPDATE pin_r2a SET c = 3 WHERE a = 15;
UPDATE pin_r2a SET a = 5 WHERE a = 15;
UPDATE pin_r2a SET a = 16 WHERE a = 15 RETURNING tableoid::regclass, *;
UPDATE pin_r2a SET b = 'u' WHERE a = 16 RETURNING tableoid::regclass, *;

-- an UPDATE of the partitioned table still moves the row
UPDATE pin_r SET a = 12 WHERE a = 16 RETURNING tableoid::regclass, *;
SELECT tableoid::regclass, * FROM pin_r2 ORDER BY a, c, b;

-- MERGE into a partition: INSERT and UPDATE actions meet the constraint of the partition
CREATE TABLE pin_s (k integer, v text);
INSERT INTO pin_s VALUES (4, 'm4'), (6, 'm6'), (9, 'm9');
BEGIN;
MERGE INTO pin_r1 t USING pin_s s ON t.a = s.k
  WHEN MATCHED THEN UPDATE SET b = s.v
  WHEN NOT MATCHED THEN INSERT (a, b, c) VALUES (s.k, s.v, 1)
  RETURNING merge_action(), t.tableoid::regclass, t.*;
ROLLBACK;
BEGIN;
MERGE INTO pin_r1 t USING pin_s s ON t.a = s.k
  WHEN MATCHED THEN UPDATE SET a = s.k + 1, b = s.v
  RETURNING merge_action(), t.tableoid::regclass, t.*;
ROLLBACK;
MERGE INTO pin_r1 t USING pin_s s ON t.a = s.k
  WHEN NOT MATCHED THEN INSERT (a, b, c) VALUES (s.k + 4, s.v, 1);
MERGE INTO pin_r1 t USING pin_s s ON t.a = s.k
  WHEN MATCHED THEN UPDATE SET a = s.k + 6;
MERGE INTO pin_r2 t USING (VALUES (13), (50)) s(k) ON t.a = s.k
  WHEN NOT MATCHED THEN INSERT (a, c) VALUES (s.k, 1);
MERGE INTO pin_r2 t USING (VALUES (13)) s(k) ON t.a = s.k
  WHEN MATCHED THEN UPDATE SET c = 3
  RETURNING tableoid::regclass, t.*;
MERGE INTO pin_r2 t USING (VALUES (13)) s(k) ON t.a = s.k
  WHEN MATCHED THEN UPDATE SET c = 7;
MERGE INTO pin_r2 t USING (VALUES (13)) s(k) ON t.a = s.k
  WHEN MATCHED THEN UPDATE SET a = 1;

-- row triggers of a partition fire for the rows put into it, statement triggers of the partition and not of the table above
CREATE FUNCTION pin_trg() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  RAISE NOTICE '% % % % %', TG_NAME, TG_WHEN, TG_LEVEL, TG_OP, CASE WHEN TG_LEVEL = 'ROW' THEN NEW.a::text ELSE '-' END;
  IF TG_LEVEL = 'ROW' AND TG_WHEN = 'BEFORE' THEN
    IF NEW.b = 'skip' THEN RETURN NULL; END IF;
    IF NEW.b = 'move' THEN NEW.a := 12; END IF;
    IF NEW.b = 'mark' THEN NEW.b := 'marked'; END IF;
  END IF;
  RETURN NEW;
END $$;
CREATE TRIGGER pin_r_bs BEFORE INSERT ON pin_r FOR EACH STATEMENT EXECUTE FUNCTION pin_trg();
CREATE TRIGGER pin_r1_bs BEFORE INSERT ON pin_r1 FOR EACH STATEMENT EXECUTE FUNCTION pin_trg();
CREATE TRIGGER pin_r1_as AFTER INSERT ON pin_r1 FOR EACH STATEMENT EXECUTE FUNCTION pin_trg();
CREATE TRIGGER pin_r1_br BEFORE INSERT ON pin_r1 FOR EACH ROW EXECUTE FUNCTION pin_trg();
CREATE TRIGGER pin_r1_ar AFTER INSERT ON pin_r1 FOR EACH ROW EXECUTE FUNCTION pin_trg();
CREATE TRIGGER pin_r2_bs BEFORE INSERT ON pin_r2 FOR EACH STATEMENT EXECUTE FUNCTION pin_trg();
CREATE TRIGGER pin_r2a_br BEFORE INSERT ON pin_r2a FOR EACH ROW EXECUTE FUNCTION pin_trg();
CREATE TRIGGER pin_r2a_ar AFTER INSERT ON pin_r2a FOR EACH ROW EXECUTE FUNCTION pin_trg();
INSERT INTO pin_r1 (a, b, c) VALUES (3, 'mark', 1), (4, 'skip', 1), (5, 'plain', 1) RETURNING tableoid::regclass, *;
INSERT INTO pin_r1 (a, b, c) VALUES (6, 'move', 1);
INSERT INTO pin_r1 (a, b, c) VALUES (7, 'plain', 1), (30, 'plain', 1);
INSERT INTO pin_r2 (a, b, c) VALUES (13, 'mark', 2), (14, 'skip', 2), (14, 'plain', 3);
INSERT INTO pin_r2a (a, b, c) VALUES (15, 'plain', 1);
INSERT INTO pin_r2a (a, b, c) VALUES (15, 'move', 1);
COPY pin_r1 (a, b, c) FROM STDIN;
8	mark	1
9	skip	1
\.
MERGE INTO pin_r1 t USING (VALUES (8, 'merged')) s(k, v) ON t.a = s.k AND t.b = s.v
  WHEN NOT MATCHED THEN INSERT (a, b, c) VALUES (s.k, s.v, 1);
SELECT tableoid::regclass, * FROM pin_r WHERE b IN ('marked', 'plain', 'mark', 'merged') ORDER BY a, b;
INSERT INTO pin_r (a, b, c) VALUES (1, 'plain', 1);
DROP TRIGGER pin_r1_br ON pin_r1;
UPDATE pin_r1 SET a = 20 WHERE a = 5 AND b = 'one' AND c = 5;
