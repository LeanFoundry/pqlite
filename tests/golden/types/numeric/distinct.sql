-- SELECT DISTINCT and set operations over numeric: equal values of different scale are duplicates
CREATE TABLE num_d (id int, v numeric, w numeric);
INSERT INTO num_d VALUES (1, 1.5, 10), (2, 2.5, 10), (3, 1.5, 20), (4, 'NaN', 10), (5, 'NaN', 10), (6, 'Infinity', 20), (7, 'Infinity', 20), (8, '-Infinity', 10), (9, NULL, 10), (10, NULL, 10), (11, 2.5, 20), (12, 0, 10), (13, 0, 10), (14, -3, 30), (15, 100, NULL), (16, 100, NULL);
-- DISTINCT over one column: NaN, infinities and the two NULLs
SELECT DISTINCT v FROM num_d ORDER BY v;
SELECT DISTINCT v FROM num_d ORDER BY v DESC;
SELECT DISTINCT v FROM num_d WHERE v = 'NaN';
SELECT DISTINCT v FROM num_d WHERE v IS NULL;
SELECT DISTINCT w FROM num_d ORDER BY w;
-- DISTINCT over (id, v) keeps every row, over (v, w) and (w, v) removes the repeats
SELECT DISTINCT id, v FROM num_d WHERE id < 8 ORDER BY id;
SELECT DISTINCT v, w FROM num_d ORDER BY v, w;
SELECT DISTINCT w, v FROM num_d ORDER BY w, v;
-- ORDER BY and LIMIT
SELECT DISTINCT v FROM num_d ORDER BY v DESC LIMIT 3;
SELECT DISTINCT v FROM num_d ORDER BY v LIMIT 3 OFFSET 2;
SELECT DISTINCT v, w FROM num_d WHERE v IS NOT NULL ORDER BY v DESC, w NULLS FIRST LIMIT 4;
-- in a sub-select, under count(*), in IN and in a join
SELECT v FROM (SELECT DISTINCT v FROM num_d) s WHERE v > 0 ORDER BY v;
SELECT count(*) FROM (SELECT DISTINCT v FROM num_d) s;
SELECT count(*), count(v) FROM (SELECT DISTINCT v FROM num_d) s;
SELECT count(*) FROM (SELECT DISTINCT v, w FROM num_d) s;
SELECT id FROM num_d WHERE v IN (SELECT DISTINCT v FROM num_d WHERE w = 30) ORDER BY id;
SELECT s.v, d.id FROM (SELECT DISTINCT v FROM num_d WHERE v > 0) s JOIN num_d d ON d.v = s.v WHERE d.id < 5 ORDER BY d.id;
-- set operations with duplicates in both inputs
CREATE TABLE num_sa (v numeric);
INSERT INTO num_sa VALUES (1.5), (1.5), (2.5), ('NaN'), ('NaN'), (NULL), (NULL), (0), ('Infinity'), (-3);
CREATE TABLE num_sb (v numeric);
INSERT INTO num_sb VALUES (1.5), (2.5), (2.5), ('NaN'), (NULL), ('Infinity'), ('Infinity'), (7), ('-Infinity');
CREATE TABLE num_sc (v numeric);
INSERT INTO num_sc VALUES (2.5), ('NaN'), (0);
SELECT v FROM num_sa UNION SELECT v FROM num_sb ORDER BY v;
SELECT v FROM num_sa UNION ALL SELECT v FROM num_sb ORDER BY v;
SELECT v FROM num_sa INTERSECT SELECT v FROM num_sb ORDER BY v;
SELECT v FROM num_sa EXCEPT SELECT v FROM num_sb ORDER BY v;
SELECT v FROM num_sb EXCEPT SELECT v FROM num_sa ORDER BY v;
SELECT v FROM num_sa EXCEPT ALL SELECT v FROM num_sb ORDER BY v;
SELECT v FROM num_sb EXCEPT ALL SELECT v FROM num_sa ORDER BY v;
SELECT count(*) FROM (SELECT v FROM num_sa UNION SELECT v FROM num_sb) s;
SELECT count(*) FROM (SELECT v FROM num_sa UNION ALL SELECT v FROM num_sb) s;
SELECT count(*) FROM (SELECT v FROM num_sa INTERSECT SELECT v FROM num_sb) s;
SELECT count(*) FROM (SELECT v FROM num_sa EXCEPT SELECT v FROM num_sb) s;
SELECT count(*) FROM (SELECT v FROM num_sa EXCEPT ALL SELECT v FROM num_sb) s;
-- nested operations
(SELECT v FROM num_sa UNION SELECT v FROM num_sb) EXCEPT SELECT v FROM num_sc ORDER BY v;
SELECT v FROM num_sa UNION SELECT v FROM num_sb UNION SELECT v FROM num_sc ORDER BY v;
SELECT v FROM num_sa EXCEPT (SELECT v FROM num_sb INTERSECT SELECT v FROM num_sc) ORDER BY v;
SELECT v FROM (SELECT v FROM num_sa UNION SELECT v FROM num_sb) s WHERE v > 1 ORDER BY v;
-- set operation with ORDER BY and LIMIT
SELECT v FROM num_sa UNION SELECT v FROM num_sb ORDER BY v DESC LIMIT 3;
SELECT v FROM num_sa UNION SELECT v FROM num_sb ORDER BY v LIMIT 2 OFFSET 1;
SELECT v FROM num_sa EXCEPT ALL SELECT v FROM num_sc ORDER BY v DESC LIMIT 4;
-- two columns
SELECT id, v FROM num_d WHERE id < 8 UNION SELECT id, v FROM num_d WHERE id > 5 ORDER BY id;
SELECT id, v FROM num_d WHERE id < 8 INTERSECT SELECT id, v FROM num_d WHERE id > 5 ORDER BY id;
SELECT w, v FROM num_d WHERE id < 8 EXCEPT SELECT w, v FROM num_d WHERE id > 5 ORDER BY w, v;
-- equal values of different scale, inserted as 1, 1.0, 1.00: which one a result shows is the server's choice
CREATE TABLE num_ma (v numeric, w numeric);
INSERT INTO num_ma VALUES (1, 5);
INSERT INTO num_ma VALUES (1.0, 5);
INSERT INTO num_ma VALUES (1.00, 5);
CREATE TABLE num_mb (v numeric);
INSERT INTO num_mb VALUES (1.000);
INSERT INTO num_mb VALUES (1.0000);
CREATE TABLE num_mc (v numeric);
INSERT INTO num_mc VALUES (2);
SELECT DISTINCT v FROM num_ma;
SELECT count(*) FROM (SELECT DISTINCT v FROM num_ma) s;
SELECT DISTINCT v, w FROM num_ma;
SELECT count(*) FROM (SELECT DISTINCT v, w FROM num_ma) s;
SELECT v FROM num_ma UNION SELECT v FROM num_mb;
SELECT count(*) FROM (SELECT v FROM num_ma UNION SELECT v FROM num_mb) s;
SELECT v FROM num_ma INTERSECT SELECT v FROM num_mb;
SELECT count(*) FROM (SELECT v FROM num_ma INTERSECT SELECT v FROM num_mb) s;
SELECT v FROM num_ma EXCEPT SELECT v FROM num_mc;
SELECT count(*) FROM (SELECT v FROM num_ma EXCEPT SELECT v FROM num_mc) s;
SELECT v FROM num_ma EXCEPT ALL SELECT v FROM num_mb;
SELECT count(*) FROM (SELECT v FROM num_ma EXCEPT ALL SELECT v FROM num_mb) s;
DROP TABLE num_mc;
DROP TABLE num_mb;
DROP TABLE num_ma;
DROP TABLE num_sc;
DROP TABLE num_sb;
DROP TABLE num_sa;
DROP TABLE num_d;
