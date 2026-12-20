-- MERGE and foreign keys with RESTRICT, the join that DO NOTHING clauses leave alone, and the two parts of a FULL join
CREATE TABLE mk_p (id integer PRIMARY KEY);
CREATE TABLE mk_c (id integer PRIMARY KEY, pid integer REFERENCES mk_p ON DELETE RESTRICT ON UPDATE RESTRICT);
INSERT INTO mk_p VALUES (1), (2), (3);
INSERT INTO mk_c VALUES (1, 1);
-- RESTRICT is tested for each row, whatever another row of the statement becomes
MERGE INTO mk_p t USING (VALUES (1, 5), (2, 1)) s (id, n) ON t.id = s.id WHEN MATCHED THEN UPDATE SET id = s.n;
MERGE INTO mk_p t USING (VALUES (1)) s (id) ON t.id = s.id WHEN MATCHED THEN DELETE;
MERGE INTO mk_p t USING (VALUES (1)) s (id) ON t.id = s.id WHEN MATCHED THEN UPDATE SET id = t.id;
MERGE INTO mk_p t USING (VALUES (2), (3)) s (id) ON t.id = s.id WHEN MATCHED THEN UPDATE SET id = t.id + 10;
SELECT * FROM mk_p ORDER BY id;
-- a key with NO ACTION is mended by a later row of the statement
CREATE TABLE mk_na (id integer PRIMARY KEY);
CREATE TABLE mk_nc (id integer PRIMARY KEY, pid integer REFERENCES mk_na);
INSERT INTO mk_na VALUES (1), (2);
INSERT INTO mk_nc VALUES (1, 1), (2, 2);
MERGE INTO mk_na t USING (VALUES (1, 5), (2, 1)) s (id, n) ON t.id = s.id WHEN MATCHED THEN UPDATE SET id = s.n;
MERGE INTO mk_na t USING (VALUES (1, 5), (2, 7)) s (id, n) ON t.id = s.id WHEN MATCHED THEN UPDATE SET id = s.n;
-- DO NOTHING clauses do not make the join an outer one, so these rows are never evaluated
CREATE TABLE mk_j (a integer, b integer);
CREATE TABLE mk_js (x integer);
INSERT INTO mk_j VALUES (1, 1);
INSERT INTO mk_js VALUES (1), (0);
MERGE INTO mk_j USING mk_js s ON mk_j.a = s.x WHEN MATCHED THEN UPDATE SET b = 9 WHEN NOT MATCHED AND 10 / s.x > 1 THEN DO NOTHING;
MERGE INTO mk_j USING mk_js s ON mk_j.a = s.x WHEN MATCHED THEN UPDATE SET b = 8 WHEN NOT MATCHED BY SOURCE AND 10 / mk_j.a > 1 THEN DO NOTHING;
MERGE INTO mk_j USING mk_js s ON mk_j.a = s.x WHEN NOT MATCHED AND 10 / s.x > 1 THEN DO NOTHING;
SELECT * FROM mk_j;
-- a FULL join: matched, unmatched in the source and unmatched in the target, with a target row that two source rows match
CREATE TABLE mk_f (id integer, v text);
INSERT INTO mk_f VALUES (1, 'a'), (2, 'b'), (3, 'c');
MERGE INTO mk_f t USING (VALUES (2), (2), (4)) s (x) ON t.id = s.x
  WHEN MATCHED AND s.x = 5 THEN DELETE
  WHEN MATCHED THEN DO NOTHING
  WHEN NOT MATCHED BY SOURCE AND t.id = 1 THEN UPDATE SET v = 'only source'
  WHEN NOT MATCHED BY SOURCE THEN DELETE
  WHEN NOT MATCHED THEN INSERT VALUES (s.x, 'new');
SELECT * FROM mk_f ORDER BY id;
-- a SQL function that is volatile sees what the statement has written
CREATE TABLE mk_n (id integer PRIMARY KEY, v bigint);
INSERT INTO mk_n VALUES (1, 0), (2, 0);
CREATE FUNCTION mk_cnt() RETURNS bigint LANGUAGE sql VOLATILE AS 'SELECT count(*) FROM mk_n';
MERGE INTO mk_n t USING (VALUES (1), (2)) s (id) ON t.id = s.id WHEN MATCHED AND s.id = 1 THEN DELETE WHEN MATCHED THEN UPDATE SET v = mk_cnt();
SELECT * FROM mk_n;
-- the keys of a table that a cascade of the target reaches are tested at the end of the statement
CREATE TABLE mk_rp (id integer PRIMARY KEY);
CREATE TABLE mk_g (k integer PRIMARY KEY);
CREATE TABLE mk_t (k integer PRIMARY KEY, r integer REFERENCES mk_rp);
CREATE TABLE mk_cc (id integer PRIMARY KEY, x integer REFERENCES mk_t (k) ON UPDATE CASCADE REFERENCES mk_g (k));
INSERT INTO mk_rp VALUES (1);
INSERT INTO mk_g VALUES (1);
INSERT INTO mk_t VALUES (1, 1);
INSERT INTO mk_cc VALUES (1, 1);
MERGE INTO mk_t t USING (VALUES (1)) s (k) ON t.k = s.k WHEN MATCHED THEN UPDATE SET k = 5;
SELECT k FROM mk_t UNION ALL SELECT x FROM mk_cc;
CREATE TABLE mk_t2 (k integer PRIMARY KEY);
CREATE TABLE mk_cc2 (id integer PRIMARY KEY, x integer REFERENCES mk_t2 (k) ON UPDATE CASCADE REFERENCES mk_g (k));
INSERT INTO mk_t2 VALUES (1);
INSERT INTO mk_cc2 VALUES (1, 1);
MERGE INTO mk_t2 t USING (VALUES (1)) s (k) ON t.k = s.k WHEN MATCHED THEN UPDATE SET k = 5;
SELECT k FROM mk_t2 UNION ALL SELECT x FROM mk_cc2;
