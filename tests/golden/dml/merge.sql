-- MERGE: the join of the target and the source, the first WHEN clause that holds for each row, and the tag
CREATE TABLE mrg_t (id integer PRIMARY KEY, v text, n integer DEFAULT 7);
CREATE TABLE mrg_s (id integer, v text);
INSERT INTO mrg_s VALUES (2, 'B'), (3, 'C'), (4, 'D');
INSERT INTO mrg_t VALUES (1, 'a', 1), (2, 'b', 2), (3, 'c', 3);
-- an update and an insert
MERGE INTO mrg_t t USING mrg_s s ON t.id = s.id
  WHEN MATCHED THEN UPDATE SET v = s.v, n = t.n + 10
  WHEN NOT MATCHED THEN INSERT VALUES (s.id, s.v);
SELECT * FROM mrg_t ORDER BY id;
-- by source, a delete, and a condition on the clause
DELETE FROM mrg_t;
INSERT INTO mrg_t VALUES (1, 'a', 1), (2, 'b', 2), (3, 'c', 3);
MERGE INTO mrg_t t USING mrg_s s ON t.id = s.id
  WHEN MATCHED AND s.id = 2 THEN DELETE
  WHEN MATCHED THEN UPDATE SET v = t.v || s.v
  WHEN NOT MATCHED BY SOURCE THEN DELETE;
SELECT * FROM mrg_t ORDER BY id;
-- both kinds of NOT MATCHED, DEFAULT VALUES, and a column list
DELETE FROM mrg_t;
INSERT INTO mrg_t VALUES (1, 'a', 1), (2, 'b', 2), (3, 'c', 3);
MERGE INTO mrg_t t USING mrg_s s ON t.id = s.id
  WHEN NOT MATCHED BY SOURCE THEN UPDATE SET v = 'gone'
  WHEN NOT MATCHED BY TARGET AND s.id = 4 THEN INSERT (id) VALUES (s.id * 10)
  WHEN NOT MATCHED THEN INSERT DEFAULT VALUES;
SELECT * FROM mrg_t ORDER BY id;
-- DO NOTHING counts no row, and the first clause that holds is the one taken
DELETE FROM mrg_t;
INSERT INTO mrg_t VALUES (1, 'a', 1), (2, 'b', 2), (3, 'c', 3);
MERGE INTO mrg_t t USING mrg_s s ON t.id = s.id
  WHEN MATCHED AND s.id = 2 THEN DO NOTHING
  WHEN MATCHED THEN DELETE
  WHEN NOT MATCHED THEN DO NOTHING;
SELECT * FROM mrg_t ORDER BY id;
-- a condition that is NULL does not hold
MERGE INTO mrg_t t USING mrg_s s ON t.id = s.id
  WHEN MATCHED AND s.id > NULL THEN DELETE
  WHEN MATCHED THEN UPDATE SET v = upper(t.v);
SELECT * FROM mrg_t ORDER BY id;
-- no row in the source
MERGE INTO mrg_t t USING (SELECT 1 AS id, 'x' AS v WHERE false) s ON t.id = s.id
  WHEN MATCHED THEN DELETE
  WHEN NOT MATCHED THEN INSERT VALUES (s.id, s.v);
-- sources: VALUES, a join, a sub-select that aggregates
MERGE INTO mrg_t t USING (VALUES (2, 'two'), (9, 'nine')) AS s (id, v) ON t.id = s.id
  WHEN MATCHED THEN UPDATE SET v = s.v
  WHEN NOT MATCHED THEN INSERT VALUES (s.id, s.v);
CREATE TABLE mrg_ja (id integer, v text);
CREATE TABLE mrg_jb (id integer, v text);
INSERT INTO mrg_ja VALUES (1, 'a1'), (5, 'a5');
INSERT INTO mrg_jb VALUES (1, 'b1'), (5, 'b5');
MERGE INTO mrg_t t USING (mrg_ja a JOIN mrg_jb b ON a.id = b.id) ON t.id = a.id
  WHEN MATCHED THEN UPDATE SET v = a.v || b.v
  WHEN NOT MATCHED THEN INSERT VALUES (b.id, b.v || a.v);
MERGE INTO mrg_t t USING (SELECT count(*) AS c, 1 AS id FROM mrg_s) s ON t.id = s.id
  WHEN MATCHED THEN UPDATE SET n = s.c;
SELECT * FROM mrg_t ORDER BY id;
-- a source row of NULLs is a source row
CREATE TABLE mrg_n (id integer, v text);
INSERT INTO mrg_n VALUES (1, 'a');
MERGE INTO mrg_n t USING (SELECT NULL::integer AS id, NULL::text AS v) s ON t.id = s.id
  WHEN NOT MATCHED BY SOURCE THEN DELETE
  WHEN NOT MATCHED THEN INSERT VALUES (s.id, s.v);
SELECT id, v, id IS NULL AS id_null, v IS NULL AS v_null FROM mrg_n;
DELETE FROM mrg_n;
INSERT INTO mrg_n VALUES (NULL, 'a');
MERGE INTO mrg_n t USING (SELECT NULL::integer AS id) s ON t.id IS NOT DISTINCT FROM s.id
  WHEN MATCHED THEN UPDATE SET v = 'matched'
  WHEN NOT MATCHED BY SOURCE THEN DELETE;
SELECT * FROM mrg_n;
-- a target row that two source rows match is changed once
CREATE TABLE mrg_c (id integer, v text);
CREATE TABLE mrg_cs (id integer, v text);
INSERT INTO mrg_c VALUES (1, 'a');
INSERT INTO mrg_cs VALUES (1, 'x'), (1, 'y');
MERGE INTO mrg_c t USING mrg_cs s ON t.id = s.id WHEN MATCHED THEN UPDATE SET v = s.v;
MERGE INTO mrg_c t USING mrg_cs s ON t.id = s.id WHEN MATCHED THEN DELETE;
MERGE INTO mrg_c t USING mrg_cs s ON t.id = s.id WHEN MATCHED AND s.v = 'x' THEN UPDATE SET v = 'p' WHEN MATCHED THEN DELETE;
SELECT * FROM mrg_c;
MERGE INTO mrg_c t USING mrg_cs s ON t.id = s.id WHEN MATCHED AND s.v = 'y' THEN UPDATE SET v = s.v;
MERGE INTO mrg_c t USING mrg_cs s ON t.id = s.id WHEN MATCHED AND s.v = 'x' THEN DO NOTHING WHEN MATCHED THEN UPDATE SET v = 'z';
SELECT * FROM mrg_c;
-- constraints: the errors and the DETAIL lines of INSERT and UPDATE, and nothing is left behind
CREATE TABLE mrg_k (id integer PRIMARY KEY, v text NOT NULL, n integer CHECK (n < 10));
CREATE TABLE mrg_ks (id integer, v text, n integer);
INSERT INTO mrg_k VALUES (1, 'a', 1), (2, 'b', 2);
INSERT INTO mrg_ks VALUES (7, 'x', 3);
MERGE INTO mrg_k t USING mrg_ks s ON t.id = s.id WHEN NOT MATCHED THEN INSERT VALUES (2, s.v, s.n);
UPDATE mrg_ks SET id = 1;
MERGE INTO mrg_k t USING mrg_ks s ON t.id = s.id WHEN MATCHED THEN UPDATE SET id = 2;
UPDATE mrg_ks SET id = 5, v = NULL;
MERGE INTO mrg_k t USING mrg_ks s ON t.id = s.id WHEN NOT MATCHED THEN INSERT VALUES (s.id, s.v, s.n);
UPDATE mrg_ks SET id = 1, v = 'x', n = 30;
MERGE INTO mrg_k t USING mrg_ks s ON t.id = s.id WHEN MATCHED THEN UPDATE SET n = s.n;
MERGE INTO mrg_k t USING mrg_ks s ON t.id = s.id WHEN MATCHED THEN UPDATE SET v = NULL;
SELECT * FROM mrg_k ORDER BY id;
-- the foreign keys are tested at the end of the statement
CREATE TABLE mrg_p (id integer PRIMARY KEY);
CREATE TABLE mrg_ch (id integer PRIMARY KEY, pid integer REFERENCES mrg_p);
INSERT INTO mrg_p VALUES (1);
MERGE INTO mrg_ch t USING (VALUES (1, 2)) s (id, pid) ON t.id = s.id WHEN NOT MATCHED THEN INSERT VALUES (s.id, s.pid);
MERGE INTO mrg_p t USING (VALUES (1)) s (id) ON t.id = s.id WHEN MATCHED THEN DELETE;
SELECT * FROM mrg_p;
INSERT INTO mrg_p VALUES (1);
INSERT INTO mrg_ch VALUES (1, 1);
MERGE INTO mrg_p t USING (VALUES (1)) s (id) ON t.id = s.id WHEN MATCHED THEN DELETE;
MERGE INTO mrg_p t USING (VALUES (1)) s (id) ON t.id = s.id WHEN MATCHED THEN UPDATE SET id = 3;
CREATE TABLE mrg_tree (id integer PRIMARY KEY, parent integer REFERENCES mrg_tree);
MERGE INTO mrg_tree t USING (VALUES (2, 1), (1, NULL)) s (id, parent) ON t.id = s.id
  WHEN NOT MATCHED THEN INSERT VALUES (s.id, s.parent);
SELECT * FROM mrg_tree ORDER BY id;
MERGE INTO mrg_tree t USING (VALUES (1)) s (id) ON t.id = s.id WHEN MATCHED THEN DELETE;
-- generated and identity columns, and defaults
CREATE TABLE mrg_g (id integer GENERATED ALWAYS AS IDENTITY, a integer, b integer GENERATED ALWAYS AS (a * 2) STORED, c text DEFAULT 'dflt');
MERGE INTO mrg_g t USING (VALUES (1), (2)) s (a) ON t.a = s.a
  WHEN NOT MATCHED THEN INSERT (a) VALUES (s.a);
MERGE INTO mrg_g t USING (VALUES (1), (3)) s (a) ON t.a = s.a
  WHEN MATCHED THEN UPDATE SET a = t.a + 100, c = DEFAULT
  WHEN NOT MATCHED THEN INSERT (a, c) VALUES (s.a, DEFAULT);
SELECT a, b, c, id IS NOT NULL AS has_id FROM mrg_g ORDER BY a;
MERGE INTO mrg_g t USING (VALUES (9)) s (a) ON t.a = s.a WHEN NOT MATCHED THEN INSERT (id, a) VALUES (50, s.a);
MERGE INTO mrg_g t USING (VALUES (9)) s (a) ON t.a = s.a WHEN NOT MATCHED THEN INSERT (b) VALUES (1);
MERGE INTO mrg_g t USING (VALUES (9)) s (a) ON t.a = s.a WHEN NOT MATCHED THEN INSERT OVERRIDING SYSTEM VALUE VALUES (50, s.a);
SELECT a, b, c, id IS NOT NULL AS has_id FROM mrg_g ORDER BY a;
-- parameters
PREPARE mrg_p (integer, text) AS
  MERGE INTO mrg_s t USING (SELECT $1 AS id) s ON t.id = s.id
  WHEN MATCHED THEN UPDATE SET v = $2
  WHEN NOT MATCHED THEN INSERT VALUES (s.id, $2);
EXECUTE mrg_p (2, 'again');
EXECUTE mrg_p (8, 'new');
EXECUTE mrg_p (8, 'newer');
SELECT * FROM mrg_s ORDER BY id;
-- a transaction that is rolled back, and a read-only one
BEGIN;
MERGE INTO mrg_s t USING (VALUES (2)) s (id) ON t.id = s.id WHEN MATCHED THEN DELETE;
SELECT count(*) FROM mrg_s;
ROLLBACK;
SELECT count(*) FROM mrg_s;
BEGIN READ ONLY;
MERGE INTO mrg_s t USING (VALUES (2)) s (id) ON t.id = s.id WHEN MATCHED THEN DELETE;
ROLLBACK;
-- in a function: FOUND
CREATE FUNCTION mrg_fn(k integer) RETURNS boolean LANGUAGE plpgsql AS $$
BEGIN
  MERGE INTO mrg_s t USING (SELECT k AS id) s ON t.id = s.id WHEN MATCHED THEN DELETE;
  RETURN FOUND;
END $$;
SELECT mrg_fn(3), mrg_fn(99);
SELECT * FROM mrg_s ORDER BY id;
-- an error of a column of a value
MERGE INTO mrg_s t USING (VALUES (2)) s (id) ON t.id = s.id WHEN MATCHED THEN UPDATE SET id = 1 / (t.id - 2);
SELECT * FROM mrg_s ORDER BY id;
