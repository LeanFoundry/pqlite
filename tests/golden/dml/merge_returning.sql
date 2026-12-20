-- MERGE ... RETURNING: merge_action(), the old and new row, the columns of the source, and the rows that DO NOTHING leaves out
CREATE TABLE mr_t (id integer PRIMARY KEY, v text, n integer DEFAULT 7);
CREATE TABLE mr_s (id integer, v text);
INSERT INTO mr_s VALUES (2, 'B'), (3, 'C'), (4, 'D');
INSERT INTO mr_t VALUES (2, 'b', 2), (3, 'c', 3), (1, 'a', 1);
-- each action: the plain columns are the new row, the deleted row for DELETE
BEGIN;
MERGE INTO mr_t t USING mr_s s ON t.id = s.id
  WHEN MATCHED AND s.id = 2 THEN DELETE
  WHEN MATCHED THEN UPDATE SET v = s.v, n = t.n + 10
  WHEN NOT MATCHED THEN INSERT VALUES (s.id, s.v)
  RETURNING merge_action() AS act, t.*;
SELECT * FROM mr_t ORDER BY id;
ROLLBACK;
-- OLD and NEW: NULL columns for the row that an action does not have
BEGIN;
MERGE INTO mr_t t USING mr_s s ON t.id = s.id
  WHEN MATCHED AND s.id = 2 THEN DELETE
  WHEN MATCHED THEN UPDATE SET v = s.v, n = t.n + 10
  WHEN NOT MATCHED THEN INSERT VALUES (s.id, s.v)
  RETURNING merge_action() AS act, old.*, new.*;
ROLLBACK;
-- columns of OLD and NEW in an expression, and the aliases of WITH
BEGIN;
MERGE INTO mr_t t USING mr_s s ON t.id = s.id
  WHEN MATCHED THEN UPDATE SET n = t.n * 100
  RETURNING WITH (OLD AS o, NEW AS n) merge_action() AS act, o.id, o.n AS old_n, n.n AS new_n, n.n - o.n AS diff, t.n AS plain_n, o.v IS NULL AS old_null;
ROLLBACK;
-- a LEFT join: the source columns are NULL for the row that a NOT MATCHED BY SOURCE action takes
BEGIN;
MERGE INTO mr_t t USING (SELECT * FROM mr_s WHERE id = 2) s ON t.id = s.id
  WHEN MATCHED THEN DO NOTHING
  WHEN NOT MATCHED BY SOURCE AND t.id = 1 THEN DELETE
  RETURNING merge_action(), s.id AS sid, s.v AS sv, old.*, new.*;
ROLLBACK;
-- the source in RETURNING: NULL for a target row that no source row matched
BEGIN;
MERGE INTO mr_t t USING mr_s s ON t.id = s.id
  WHEN MATCHED THEN UPDATE SET v = t.v || s.v
  WHEN NOT MATCHED BY SOURCE THEN UPDATE SET v = 'gone'
  WHEN NOT MATCHED THEN INSERT (id, v) VALUES (s.id, s.v)
  RETURNING merge_action(), s.id AS sid, s.v AS sv, t.id, t.v;
ROLLBACK;
-- DO NOTHING returns no row and is not counted
BEGIN;
MERGE INTO mr_t t USING mr_s s ON t.id = s.id
  WHEN MATCHED AND s.id = 2 THEN DO NOTHING
  WHEN MATCHED THEN DELETE
  WHEN NOT MATCHED THEN DO NOTHING
  RETURNING merge_action(), t.id;
ROLLBACK;
-- no row at all
MERGE INTO mr_t t USING (SELECT 1 AS id WHERE false) s ON t.id = s.id
  WHEN MATCHED THEN DELETE
  RETURNING merge_action(), t.*;
-- a sub-select in RETURNING that uses merge_action()
CREATE TABLE mr_names (action text, abbrev text);
INSERT INTO mr_names VALUES ('INSERT', 'ins'), ('UPDATE', 'upd'), ('DELETE', 'del');
BEGIN;
MERGE INTO mr_t t USING mr_s s ON t.id = s.id
  WHEN MATCHED AND s.id = 2 THEN DELETE
  WHEN MATCHED THEN UPDATE SET v = s.v
  WHEN NOT MATCHED THEN INSERT VALUES (s.id, s.v)
  RETURNING (SELECT abbrev FROM mr_names WHERE action = merge_action()) AS act,
    CASE merge_action() WHEN 'INSERT' THEN 'new ' || new.id WHEN 'UPDATE' THEN 'changed ' || t.id ELSE 'gone ' || old.id END AS what;
ROLLBACK;
-- the tag counts the rows that actions changed, with or without RETURNING
MERGE INTO mr_t t USING mr_s s ON t.id = s.id WHEN MATCHED THEN UPDATE SET n = 0 RETURNING t.id;
-- defaults, a generated column and an identity column
CREATE TABLE mr_g (id integer GENERATED ALWAYS AS IDENTITY PRIMARY KEY, a integer, b integer GENERATED ALWAYS AS (a * 2) STORED, c text DEFAULT 'dflt');
INSERT INTO mr_g (a) VALUES (1), (2);
MERGE INTO mr_g t USING (VALUES (2, 20), (9, 90)) AS s (a, x) ON t.a = s.a
  WHEN MATCHED THEN UPDATE SET a = s.x
  WHEN NOT MATCHED THEN INSERT (a) VALUES (s.a)
  RETURNING merge_action(), old.*, new.*;
-- a FULL join: the target rows and the source rows that matched nothing, in the two kinds of NOT MATCHED
BEGIN;
MERGE INTO mr_t t USING mr_s s ON t.id = s.id
  WHEN NOT MATCHED BY SOURCE THEN DELETE
  WHEN NOT MATCHED BY TARGET THEN INSERT VALUES (s.id, s.v)
  RETURNING merge_action(), old.id AS old_id, new.id AS new_id, s.id AS sid;
SELECT * FROM mr_t ORDER BY id;
ROLLBACK;
-- a join as the source, and a target without an alias
CREATE TABLE mr_a (id integer, v text);
INSERT INTO mr_a VALUES (2, 'x'), (5, 'y');
BEGIN;
MERGE INTO mr_t USING (mr_s s JOIN mr_a a ON s.id = a.id) ON mr_t.id = s.id
  WHEN MATCHED THEN UPDATE SET v = a.v
  RETURNING merge_action(), a.v, mr_t.*, s.v AS sv;
ROLLBACK;
-- the star is the source and then the target; a constant, and a sub-select over OLD
BEGIN;
MERGE INTO mr_t t USING mr_s s ON t.id = s.id WHEN MATCHED THEN UPDATE SET v = s.v WHEN NOT MATCHED THEN INSERT VALUES (s.id, s.v) RETURNING *;
ROLLBACK;
BEGIN;
MERGE INTO mr_t t USING mr_s s ON t.id = s.id WHEN MATCHED THEN DELETE
  RETURNING 1 AS one, (SELECT count(*) FROM mr_s x WHERE x.id = old.id) AS c, t.v || '!' AS bang;
ROLLBACK;
-- a conflict in the row that RETURNING would give
MERGE INTO mr_t t USING mr_s s ON t.id = s.id + 1 WHEN NOT MATCHED THEN INSERT VALUES (s.id, 'dup') RETURNING t.id;
SELECT * FROM mr_t ORDER BY id;
-- merge_action() is only in the RETURNING list of MERGE
SELECT merge_action() FROM mr_t;
UPDATE mr_t SET n = n + 1 RETURNING merge_action();
MERGE INTO mr_t t USING mr_s s ON t.id = s.id WHEN MATCHED AND merge_action() = 'UPDATE' THEN DELETE;
MERGE INTO mr_t t USING mr_s s ON t.id = s.id WHEN MATCHED THEN UPDATE SET v = merge_action();
-- a WITH item that is a MERGE needs RETURNING
WITH foo AS (
  MERGE INTO mr_t t USING mr_s s ON t.id = s.id WHEN MATCHED THEN DELETE
) SELECT * FROM foo;
-- COPY of a MERGE needs RETURNING
COPY (
  MERGE INTO mr_t t USING mr_s s ON t.id = s.id WHEN MATCHED THEN DELETE
) TO stdout;
-- COPY of a MERGE with RETURNING
BEGIN;
COPY (
  MERGE INTO mr_t t USING mr_s s ON t.id = s.id
  WHEN MATCHED AND s.id = 2 THEN DELETE
  WHEN MATCHED THEN UPDATE SET v = s.v
  WHEN NOT MATCHED THEN INSERT VALUES (s.id, s.v)
  RETURNING merge_action(), old.*, new.*
) TO stdout;
ROLLBACK;
