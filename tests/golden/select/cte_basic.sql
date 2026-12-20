-- common table expressions as clients and applications use them
CREATE TABLE ct_emp (id int PRIMARY KEY, name text NOT NULL, boss int REFERENCES ct_emp, salary numeric(10,2));
INSERT INTO ct_emp VALUES (1, 'ann', NULL, 300), (2, 'bob', 1, 200), (3, 'cy', 1, 210), (4, 'di', 2, 100), (5, 'ed', 4, 90), (6, 'flo', 3, 95);
WITH t AS (SELECT id, name FROM ct_emp WHERE salary > 150) SELECT * FROM t ORDER BY id;
WITH a AS (SELECT 1 AS x), b AS (SELECT x + 1 AS y FROM a) SELECT * FROM a, b;
WITH t(n, s) AS (SELECT name, salary FROM ct_emp) SELECT n FROM t WHERE s < 100 ORDER BY 1;
WITH t AS (SELECT boss, count(*) AS c FROM ct_emp GROUP BY boss) SELECT e.name, t.c FROM ct_emp e JOIN t ON t.boss = e.id ORDER BY 1;
WITH t AS (SELECT * FROM ct_emp) SELECT (SELECT count(*) FROM t), (SELECT max(salary) FROM t);
WITH t AS MATERIALIZED (SELECT id FROM ct_emp) SELECT count(*) FROM t;
WITH t AS NOT MATERIALIZED (SELECT id FROM ct_emp) SELECT count(*) FROM t WHERE id > 2;
SELECT * FROM (WITH q AS (SELECT 42 AS v) SELECT v FROM q) s;
SELECT name FROM ct_emp WHERE id IN (WITH b AS (SELECT boss FROM ct_emp) SELECT boss FROM b) ORDER BY 1;
WITH t AS (SELECT 1 AS x) SELECT * FROM t UNION ALL SELECT 2 ORDER BY 1;
WITH t AS (SELECT 1 AS x) SELECT * FROM t t1, t t2;
-- recursive
WITH RECURSIVE r(n) AS (SELECT 1 UNION ALL SELECT n + 1 FROM r WHERE n < 5) SELECT * FROM r;
WITH RECURSIVE r(n) AS (VALUES (1) UNION SELECT n % 3 + 1 FROM r) SELECT * FROM r ORDER BY 1;
WITH RECURSIVE sub AS (SELECT id, name, 0 AS depth FROM ct_emp WHERE id = 2 UNION ALL SELECT e.id, e.name, s.depth + 1 FROM ct_emp e JOIN sub s ON e.boss = s.id) SELECT * FROM sub ORDER BY depth, id;
WITH RECURSIVE up AS (SELECT id, boss, name::text AS path FROM ct_emp WHERE id = 5 UNION ALL SELECT e.id, e.boss, up.path || ' > ' || e.name FROM ct_emp e JOIN up ON e.id = up.boss) SELECT path FROM up WHERE boss IS NULL;
WITH RECURSIVE fib(a, b) AS (SELECT 0::bigint, 1::bigint UNION ALL SELECT b, a + b FROM fib WHERE b < 100) SELECT a FROM fib;
WITH RECURSIVE r AS (SELECT 1 AS n UNION ALL SELECT n + 1 FROM r) SELECT * FROM r LIMIT 3;
-- data-modifying
CREATE TABLE ct_log (id serial, what text);
WITH ins AS (INSERT INTO ct_log (what) VALUES ('a'), ('b') RETURNING id, what) SELECT * FROM ins ORDER BY id;
WITH del AS (DELETE FROM ct_log WHERE what = 'a' RETURNING *) INSERT INTO ct_log (what) SELECT what || '2' FROM del RETURNING what;
WITH upd AS (UPDATE ct_emp SET salary = salary + 1 WHERE id = 6 RETURNING id, salary) SELECT * FROM upd;
WITH x AS (INSERT INTO ct_log (what) VALUES ('c')) SELECT count(*) FROM ct_log;
SELECT what FROM ct_log ORDER BY id;
WITH t AS (SELECT 5 AS v) INSERT INTO ct_log (what) SELECT v::text FROM t;
WITH t AS (SELECT 'b' AS w) UPDATE ct_log SET what = 'bb' FROM t WHERE what = t.w;
WITH t AS (SELECT '5' AS w) DELETE FROM ct_log USING t WHERE what = t.w;
SELECT what FROM ct_log ORDER BY id;
-- errors
WITH t AS (SELECT 1) SELECT * FROM t, t;
WITH t AS (SELECT 1), t AS (SELECT 2) SELECT 1;
WITH RECURSIVE r(n) AS (SELECT 1 UNION ALL SELECT n + 1 FROM r ORDER BY 1) SELECT * FROM r;
WITH RECURSIVE r(n) AS (SELECT n FROM r) SELECT * FROM r;
WITH RECURSIVE r(n) AS (SELECT 1 UNION ALL SELECT count(*) FROM r) SELECT * FROM r;
WITH RECURSIVE r(n) AS (SELECT 1 UNION ALL SELECT 1.5 FROM r) SELECT * FROM r;
WITH t(a, b) AS (SELECT 1) SELECT * FROM t;
WITH t AS (SELECT nosuch FROM ct_emp) SELECT * FROM t;
SELECT * FROM nosuchcte;
WITH t AS (SELECT 1) SELECT * FROM nosuch_t;
DROP TABLE ct_log, ct_emp;
