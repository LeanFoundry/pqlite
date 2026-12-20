-- sum, avg, min, max, variance and standard deviation over smallint, integer, bigint and numeric
CREATE TABLE num_a (id int, i2 int2, i4 int4, i8 int8, n numeric);
INSERT INTO num_a VALUES (1, 1, 10, 10000000000, 1.5), (2, -2, 20, -5, 2.25), (3, 3, 30, 7, 0.125), (4, 4, 40, 9223372036854775807, 3), (5, NULL, NULL, NULL, NULL);
SELECT sum(i2), sum(i4), sum(i8), sum(n) FROM num_a;
SELECT avg(i2), avg(i4), avg(i8), avg(n) FROM num_a;
SELECT min(n), max(n), count(n), count(*) FROM num_a;
SELECT var_pop(i2), var_pop(i4), var_pop(i8), var_pop(n) FROM num_a;
SELECT var_samp(i2), var_samp(i4), var_samp(i8), var_samp(n) FROM num_a;
SELECT variance(i2), variance(i4), variance(i8), variance(n) FROM num_a;
SELECT stddev_pop(i2), stddev_pop(i4), stddev_pop(i8), stddev_pop(n) FROM num_a;
SELECT stddev_samp(i2), stddev_samp(i4), stddev_samp(i8), stddev_samp(n) FROM num_a;
SELECT stddev(i2), stddev(i4), stddev(i8), stddev(n) FROM num_a;
SELECT pg_typeof(sum(i2)), pg_typeof(sum(i4)), pg_typeof(sum(i8)), pg_typeof(sum(n)), pg_typeof(avg(i2)), pg_typeof(avg(n)), pg_typeof(min(n)), pg_typeof(var_pop(i4)), pg_typeof(stddev(n)) FROM num_a;
-- empty input
SELECT sum(i2), sum(i4), sum(i8), sum(n), avg(i2), avg(i4), avg(i8), avg(n), min(n), max(n) FROM num_a WHERE id < 0;
SELECT var_pop(i2), var_samp(i4), variance(i8), stddev_pop(n), stddev_samp(n), stddev(i2), count(n) FROM num_a WHERE id < 0;
-- one row
SELECT sum(i2), sum(i8), sum(n), avg(i4), avg(n), min(n), max(n) FROM num_a WHERE id = 1;
SELECT var_pop(i2), var_pop(n), var_samp(i4), var_samp(n), variance(i8), stddev_pop(i2), stddev_pop(n), stddev_samp(i8), stddev_samp(n), stddev(n) FROM num_a WHERE id = 1;
-- only NULLs
SELECT sum(n), avg(n), min(n), max(n), var_pop(n), stddev_samp(i4), sum(i2) FROM num_a WHERE id = 5;
-- two rows
SELECT var_pop(n), var_samp(n), stddev_pop(n), stddev_samp(n), var_samp(i4), stddev_samp(i2) FROM num_a WHERE id IN (1, 2);
-- display scale of the result
SELECT sum(n), avg(n), min(n), max(n) FROM num_a WHERE id IN (1, 3);
SELECT sum(n), avg(n) FROM num_a WHERE id = 4;
-- FILTER
SELECT sum(n) FILTER (WHERE id > 2), avg(i4) FILTER (WHERE i4 > 10), count(*) FILTER (WHERE n > 2), min(n) FILTER (WHERE id < 0), max(n) FILTER (WHERE id < 4), var_pop(n) FILTER (WHERE id < 3) FROM num_a;
-- GROUP BY an integer key
SELECT id % 2 AS g, sum(i2), sum(i8), sum(n), avg(n), min(n), max(n) FROM num_a GROUP BY id % 2 ORDER BY g;
SELECT id % 2 AS g, var_pop(n), var_samp(n), stddev_pop(i4), stddev_samp(i4) FROM num_a GROUP BY id % 2 ORDER BY g;
SELECT id % 2 AS g, sum(n) FILTER (WHERE n > 1) FROM num_a GROUP BY id % 2 HAVING sum(n) > 1 ORDER BY g;
-- NaN and infinity
CREATE TABLE num_sp (grp int, n numeric);
INSERT INTO num_sp VALUES (1, 1), (1, 'NaN'), (2, 1), (2, 'Infinity'), (3, 'Infinity'), (3, '-Infinity'), (4, 'Infinity'), (5, '-Infinity'), (5, 2), (6, 'NaN'), (7, 1), (7, 2), (7, 'NaN'), (7, 'Infinity'), (8, 'Infinity'), (8, 'Infinity'), (9, 1.5);
SELECT grp, sum(n), avg(n), min(n), max(n) FROM num_sp GROUP BY grp ORDER BY grp;
SELECT grp, var_pop(n), var_samp(n), stddev_pop(n), stddev_samp(n) FROM num_sp GROUP BY grp ORDER BY grp;
SELECT grp, variance(n), stddev(n) FROM num_sp GROUP BY grp ORDER BY grp;
SELECT sum(n) FILTER (WHERE n < 'Infinity'), max(n) FILTER (WHERE n <> 'NaN'), min(n) FILTER (WHERE n > '-Infinity') FROM num_sp;
-- large values: the sum of bigints does not overflow
CREATE TABLE num_big (i8 int8, i4 int4, i2 int2);
INSERT INTO num_big VALUES (9223372036854775807, 2147483647, 32767), (9223372036854775807, 2147483647, 32767), (-9223372036854775808, -2147483648, -32768), (1, 1, 1);
SELECT sum(i8), avg(i8), sum(i4), avg(i4), sum(i2), avg(i2) FROM num_big;
SELECT var_pop(i8), var_samp(i8), stddev_pop(i8), stddev_samp(i8), var_pop(i4), stddev_pop(i2) FROM num_big;
DROP TABLE num_big;
DROP TABLE num_sp;
DROP TABLE num_a;
