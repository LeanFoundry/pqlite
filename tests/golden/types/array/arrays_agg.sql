-- arrays_agg: array_agg and ARRAY(subquery).
CREATE TABLE agg_t (g int, x int, s text, n numeric);
INSERT INTO agg_t VALUES (1, 3, 'c', 1.5), (1, 1, 'a', 2.50), (1, NULL, NULL, NULL), (2, 2, 'b', 1.50), (2, 2, 'b b', 7), (3, NULL, NULL, NULL);
SELECT array_agg(x ORDER BY x), array_agg(s ORDER BY s DESC), array_agg(n ORDER BY n, g) FROM agg_t;
SELECT g, array_agg(x ORDER BY x NULLS FIRST), array_agg(s ORDER BY x, s) FROM agg_t GROUP BY g ORDER BY g;
SELECT g, array_agg(DISTINCT x ORDER BY x), array_agg(DISTINCT s ORDER BY s) FROM agg_t GROUP BY g ORDER BY g;
SELECT array_agg(x ORDER BY x) FILTER (WHERE x > 1), array_agg(x) FILTER (WHERE x > 100), array_agg(x ORDER BY x) FILTER (WHERE x IS NOT NULL) FROM agg_t;
SELECT array_agg(x) FROM agg_t WHERE false;
SELECT g, array_agg(x) FROM agg_t WHERE false GROUP BY g;
SELECT pg_typeof(array_agg(x)), pg_typeof(array_agg(s)), pg_typeof(array_agg(n)), pg_typeof(array_agg(x > 1)) FROM agg_t;
SELECT array_length(array_agg(x), 1), cardinality(array_agg(s)), array_to_string(array_agg(s ORDER BY s), ','), (array_agg(x ORDER BY x DESC NULLS LAST))[1] FROM agg_t;
SELECT array_remove(array_agg(x ORDER BY x), NULL), array_agg(n ORDER BY n, g) @> ARRAY[7.0] FROM agg_t;
SELECT g FROM agg_t GROUP BY g HAVING array_agg(x ORDER BY x) = ARRAY[2, 2] ORDER BY g;
SELECT ARRAY(SELECT x FROM agg_t WHERE x IS NOT NULL ORDER BY x), ARRAY(SELECT s FROM agg_t WHERE false), ARRAY(SELECT x FROM agg_t ORDER BY x DESC LIMIT 2);
SELECT pg_typeof(ARRAY(SELECT s FROM agg_t)), cardinality(ARRAY(SELECT 1 FROM agg_t)), ARRAY(SELECT x FROM agg_t WHERE false) = '{}';
SELECT g, ARRAY(SELECT x FROM agg_t i WHERE i.g = o.g AND x IS NOT NULL ORDER BY x) FROM (SELECT DISTINCT g FROM agg_t) o ORDER BY g;
SELECT ARRAY(VALUES (3), (1), (2)), ARRAY(SELECT x * 2 FROM agg_t WHERE g = 1 ORDER BY x);
SELECT x FROM agg_t WHERE x = ANY (ARRAY(SELECT x FROM agg_t WHERE g = 2)) ORDER BY x;
-- Errors.
SELECT ARRAY(SELECT x, s FROM agg_t);
SELECT array_agg();
SELECT array_agg(x, s) FROM agg_t;
SELECT g, array_agg(x) FROM agg_t;
-- Cleanup.
DROP TABLE agg_t;
