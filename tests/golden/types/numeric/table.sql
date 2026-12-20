-- numeric columns: DEFAULT, CHECK, DML, comparisons and ordering
CREATE TABLE num_t (id int PRIMARY KEY, v numeric, w numeric(8,2) DEFAULT 1.5 CHECK (w >= 0));
INSERT INTO num_t(id, v) VALUES (1, '-Infinity'), (2, -1.5), (3, -1.50), (4, -0.0001), (5, 0), (6, 0.00), (7, 0.00000000000000000001), (8, 1), (9, 1.0), (10, 1.00), (11, 1.5), (12, 9999), (13, 10000), (14, 'Infinity'), (15, 'NaN'), (16, NULL);
SELECT id, v, w FROM num_t ORDER BY id;
INSERT INTO num_t(id, v, w) VALUES (17, 7.250, 2) RETURNING id, v, w;
INSERT INTO num_t(id, v, w) VALUES (18, 7.25, 1234.567);
INSERT INTO num_t(id, v, w) VALUES (19, 7.25, 1000000);
INSERT INTO num_t(id, v, w) VALUES (20, 7.25, -1);
UPDATE num_t SET w = -1 WHERE id = 1;
UPDATE num_t SET v = v + 1, w = w * 2 WHERE id = 17 RETURNING id, v, w;
UPDATE num_t SET w = DEFAULT WHERE id = 17;
DELETE FROM num_t WHERE id = 17;
-- WHERE with each comparison
SELECT id, v FROM num_t WHERE v = 1 ORDER BY id;
SELECT id, v FROM num_t WHERE v <> 1 ORDER BY id;
SELECT id, v FROM num_t WHERE v < 1 ORDER BY id;
SELECT id, v FROM num_t WHERE v <= 1 ORDER BY id;
SELECT id, v FROM num_t WHERE v > 1 ORDER BY id;
SELECT id, v FROM num_t WHERE v >= 1 ORDER BY id;
SELECT id, v FROM num_t WHERE v = 1.500 ORDER BY id;
SELECT id, v FROM num_t WHERE v = -1.5 ORDER BY id;
SELECT id, v FROM num_t WHERE v = 'NaN' ORDER BY id;
SELECT id, v FROM num_t WHERE v > 'NaN' ORDER BY id;
SELECT id, v FROM num_t WHERE v < 'Infinity' ORDER BY id;
SELECT id, v FROM num_t WHERE v >= 'Infinity' ORDER BY id;
SELECT id, v FROM num_t WHERE v < 0.0001 AND v > -0.0001 ORDER BY id;
SELECT id, v FROM num_t WHERE v > 9999 ORDER BY id;
SELECT id, v FROM num_t WHERE v < 10000 AND v >= 9999 ORDER BY id;
SELECT id, v FROM num_t WHERE v = 10000.0000 ORDER BY id;
SELECT id, v FROM num_t WHERE v = 0.00000000000000000001 ORDER BY id;
SELECT id, v FROM num_t WHERE 1 < v ORDER BY id;
SELECT id, v FROM num_t WHERE v = id - 15 ORDER BY id;
SELECT id, v FROM num_t WHERE v = NULL ORDER BY id;
SELECT id, v FROM num_t WHERE v IS NULL ORDER BY id;
SELECT id, v FROM num_t WHERE v IS NOT NULL AND v > 'NaN' ORDER BY id;
SELECT id, v, v = 1.0 AS eq, v < 1.0 AS lt, v > 1.0 AS gt FROM num_t WHERE id IN (2, 8, 11, 14, 15, 16) ORDER BY id;
-- IN lists, IN sub-selects, IS DISTINCT FROM, BETWEEN
SELECT id, v FROM num_t WHERE v IN (1, 1.5, 'NaN', -1.50) ORDER BY id;
SELECT id, v FROM num_t WHERE v NOT IN (1, 1.5, 'NaN', -1.50) ORDER BY id;
SELECT id, v FROM num_t WHERE v IN (1.00) ORDER BY id;
SELECT id, v FROM num_t WHERE v IN ('Infinity', '-Infinity') ORDER BY id;
SELECT id, v FROM num_t WHERE v IN (SELECT v FROM num_t WHERE id IN (3, 7, 13, 15)) ORDER BY id;
SELECT id, v FROM num_t WHERE v NOT IN (SELECT v FROM num_t WHERE id IN (3, 7, 13, 15)) ORDER BY id;
SELECT id, v FROM num_t WHERE v IS DISTINCT FROM 1.00 ORDER BY id;
SELECT id, v FROM num_t WHERE v IS NOT DISTINCT FROM 1.00 ORDER BY id;
SELECT id, v FROM num_t WHERE v IS NOT DISTINCT FROM 'NaN' ORDER BY id;
SELECT id, v FROM num_t WHERE v IS NOT DISTINCT FROM NULL ORDER BY id;
SELECT id, v FROM num_t WHERE v BETWEEN -1 AND 1 ORDER BY id;
SELECT id, v FROM num_t WHERE v NOT BETWEEN -1 AND 1 ORDER BY id;
SELECT id, v FROM num_t WHERE v BETWEEN 1 AND 'Infinity' ORDER BY id;
SELECT id, v FROM num_t WHERE v BETWEEN SYMMETRIC 1 AND -1 ORDER BY id;
-- ORDER BY: NaN above infinity, equal values of different scale tie
SELECT id, v FROM num_t ORDER BY v, id;
SELECT id, v FROM num_t ORDER BY v DESC, id;
SELECT id, v FROM num_t ORDER BY v NULLS FIRST, id;
SELECT id, v FROM num_t ORDER BY v DESC NULLS LAST, id;
SELECT id, v FROM num_t WHERE v IS NOT NULL ORDER BY v, id DESC;
SELECT id, v FROM num_t ORDER BY v, id LIMIT 3;
SELECT id, v FROM num_t ORDER BY v DESC, id LIMIT 3 OFFSET 1;
SELECT id, v FROM num_t ORDER BY v, id LIMIT 5 OFFSET 7;
SELECT id, v FROM num_t ORDER BY v * -1, id;
SELECT id, v FROM num_t ORDER BY 2, 1;
-- GREATEST and LEAST
SELECT id, v, GREATEST(v, 1), LEAST(v, 1.0), GREATEST(v, 1.00, 0.5), LEAST(v, 'NaN') FROM num_t ORDER BY id;
SELECT GREATEST(1.0, 1.00, 1), LEAST(1.0, 1.00, 1), GREATEST(1, 1.0), LEAST(1, 1.0);
-- join on numeric = int
CREATE TABLE num_i (n int);
INSERT INTO num_i VALUES (0), (1), (2), (10000), (-1);
SELECT t.id, t.v, i.n FROM num_t t JOIN num_i i ON t.v = i.n ORDER BY t.id, i.n;
SELECT t.id, t.v, i.n FROM num_t t JOIN num_i i ON t.v < i.n AND t.v > i.n - 1 ORDER BY t.id, i.n;
SELECT i.n, t.id FROM num_i i LEFT JOIN num_t t ON t.v = i.n ORDER BY i.n, t.id;
-- count(DISTINCT), min and max, GROUP BY
SELECT count(*), count(v), count(DISTINCT v) FROM num_t;
SELECT count(DISTINCT v) FROM num_t WHERE v > 0 AND v < 'Infinity';
SELECT min(v), max(v) FROM num_t;
SELECT min(v), max(v) FROM num_t WHERE v < 'Infinity';
SELECT min(v), max(v) FROM num_t WHERE id IN (8, 9, 10);
-- values of one scale
CREATE TABLE num_s (id int, v numeric);
INSERT INTO num_s VALUES (1, 1.0), (2, 2.5), (3, 1.0), (4, 'NaN'), (5, 'NaN'), (6, NULL), (7, 'Infinity'), (8, '-Infinity'), (9, 2.5), (10, NULL);
SELECT v, count(*) FROM num_s GROUP BY v ORDER BY v;
SELECT v, count(*), min(id), max(id) FROM num_s GROUP BY v ORDER BY v DESC;
SELECT v, count(*) FROM num_s GROUP BY v HAVING count(*) > 1 ORDER BY v;
SELECT v * 2 AS d, count(*) FROM num_s WHERE v IS NOT NULL GROUP BY v * 2 ORDER BY d;
SELECT count(DISTINCT v) FROM num_s;
-- a group mixing display scales shows the first value of the group
CREATE TABLE num_g (v numeric);
INSERT INTO num_g VALUES (1.0), (1.00), (2.50), (2.5), ('NaN'), (NULL);
SELECT v, count(*) FROM num_g GROUP BY v ORDER BY v;
SELECT count(*), count(DISTINCT v) FROM num_g;
DROP TABLE num_g;
DROP TABLE num_s;
DROP TABLE num_i;
DROP TABLE num_t;
