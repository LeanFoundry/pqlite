-- record text output: a whole row as a result column, as psql and clients print it.
CREATE TABLE doc (id int PRIMARY KEY, t text, b bool, arr int[], f float8, n numeric);
INSERT INTO doc VALUES (1, 'he said "hi"', true, '{1,2}', 2, 1.50), (2, '', false, '{}', 0.5, NULL), (3, NULL, NULL, NULL, NULL, -1), (4, 'a,b (c)\d', true, '{3}', -0.0, 0);
SELECT s FROM (SELECT id, t, b, arr FROM doc) s ORDER BY s.id;
SELECT d FROM doc d ORDER BY id;
SELECT x FROM (VALUES (1, ''), (2, 'a b'), (3, NULL)) x;
SELECT s FROM (SELECT 'tab	x' AS a, ' lead' AS b, 'q''uote' AS c) s;
SELECT s FROM (SELECT) s;
SELECT s FROM (SELECT NULL::int AS a, NULL::text AS b) s;
DROP TABLE doc;
