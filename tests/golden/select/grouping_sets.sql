-- GROUPING SETS, ROLLUP and CUBE with GROUPING().
CREATE TABLE gs (a text, b int, v int);
INSERT INTO gs VALUES ('x', 1, 10), ('x', 2, 20), ('y', 1, 5), ('y', 1, 7), (NULL, 3, 1);
SELECT a, b, sum(v), count(*) FROM gs GROUP BY GROUPING SETS ((a), (b), ()) ORDER BY a NULLS FIRST, b NULLS FIRST, 3;
SELECT a, b, sum(v), grouping(a, b) FROM gs GROUP BY ROLLUP (a, b) ORDER BY 4, a NULLS FIRST, b NULLS FIRST;
SELECT a, b, sum(v), grouping(a), grouping(b) FROM gs GROUP BY CUBE (a, b) ORDER BY 4, 5, a NULLS FIRST, b NULLS FIRST;
SELECT a, sum(v) FROM gs GROUP BY ROLLUP (a) HAVING sum(v) > 10 ORDER BY a NULLS FIRST;
SELECT a, b, count(*) FROM gs GROUP BY a, ROLLUP (b) ORDER BY a NULLS FIRST, b NULLS FIRST;
SELECT a, b, count(*) FROM gs GROUP BY GROUPING SETS (a, b), GROUPING SETS (a) ORDER BY a NULLS FIRST, b NULLS FIRST;
SELECT DISTINCT a FROM gs GROUP BY ROLLUP (a, b) ORDER BY a NULLS FIRST;
SELECT a, b, sum(v) FILTER (WHERE b > 1), string_agg(v::text, ',' ORDER BY v) FROM gs GROUP BY CUBE (a, b) ORDER BY a NULLS FIRST, b NULLS FIRST;
SELECT grouping(a) FROM gs GROUP BY b;
SELECT a, b FROM gs GROUP BY ROLLUP (a) ORDER BY 1;
SELECT sum(v) FROM gs GROUP BY GROUPING SETS (());
SELECT count(*) FROM gs WHERE false GROUP BY ROLLUP (a);
SELECT count(*) FROM gs WHERE false GROUP BY GROUPING SETS (());
DROP TABLE gs;
