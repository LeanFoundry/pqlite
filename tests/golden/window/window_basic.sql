-- window functions: ranking, offsets, aggregates over windows, frames, named windows, errors.
CREATE TABLE emp (id int PRIMARY KEY, dept text, name text, salary numeric(10,2), hired date, bonus int);
INSERT INTO emp VALUES
 (1, 'eng', 'ann', 120.00, '2020-01-05', 10),
 (2, 'eng', 'bob', 100.00, '2021-03-01', NULL),
 (3, 'eng', 'cid', 100.00, '2019-07-15', 5),
 (4, 'ops', 'dan', 80.50, '2022-02-02', 3),
 (5, 'ops', 'eve', 95.25, '2018-11-30', NULL),
 (6, 'hr', 'fay', 70.00, '2023-05-05', 1),
 (7, 'eng', 'gus', 130.00, '2022-09-09', 7);
SELECT id, dept, salary, row_number() OVER (PARTITION BY dept ORDER BY salary DESC, id) AS rn, rank() OVER (PARTITION BY dept ORDER BY salary DESC) AS rk, dense_rank() OVER (PARTITION BY dept ORDER BY salary DESC) AS drk FROM emp ORDER BY dept, rn;
SELECT id, salary, percent_rank() OVER w, cume_dist() OVER w, ntile(3) OVER w FROM emp WINDOW w AS (ORDER BY salary, id) ORDER BY salary, id;
SELECT id, hired, lag(id) OVER w, lead(id) OVER w, lag(id, 2, -1) OVER w, lead(name, 1, 'none') OVER w FROM emp WINDOW w AS (ORDER BY hired) ORDER BY hired;
SELECT id, dept, first_value(name) OVER w, last_value(name) OVER w, nth_value(name, 2) OVER w FROM emp WINDOW w AS (PARTITION BY dept ORDER BY id ROWS BETWEEN UNBOUNDED PRECEDING AND UNBOUNDED FOLLOWING) ORDER BY id;
SELECT id, dept, salary, sum(salary) OVER (PARTITION BY dept) AS dept_total, count(*) OVER (PARTITION BY dept) AS n, avg(salary) OVER (PARTITION BY dept) AS dept_avg, min(salary) OVER (), max(salary) OVER () FROM emp ORDER BY id;
SELECT id, salary, sum(salary) OVER (ORDER BY id) AS running, count(bonus) OVER (ORDER BY id) AS cnt_bonus, sum(bonus) OVER (ORDER BY id ROWS BETWEEN 1 PRECEDING AND 1 FOLLOWING) AS sliding FROM emp ORDER BY id;
SELECT id, salary, sum(salary) OVER (ORDER BY salary) AS range_default, sum(salary) OVER (ORDER BY salary, id ROWS UNBOUNDED PRECEDING) AS rows_running, sum(salary) OVER (ORDER BY salary RANGE BETWEEN CURRENT ROW AND UNBOUNDED FOLLOWING) AS to_end FROM emp ORDER BY salary, id;
SELECT id, bonus, sum(id) OVER (ORDER BY bonus RANGE BETWEEN 2 PRECEDING AND 2 FOLLOWING) FROM emp WHERE bonus IS NOT NULL ORDER BY bonus;
SELECT id, sum(id) OVER (ORDER BY id GROUPS BETWEEN 1 PRECEDING AND CURRENT ROW), sum(id) OVER (ORDER BY id ROWS BETWEEN UNBOUNDED PRECEDING AND CURRENT ROW EXCLUDE CURRENT ROW) FROM emp ORDER BY id;
SELECT dept, sum(salary), rank() OVER (ORDER BY sum(salary) DESC) FROM emp GROUP BY dept ORDER BY 3, 1;
SELECT dept, string_agg(name, ',') OVER (PARTITION BY dept ORDER BY id) FROM emp ORDER BY dept, id;
SELECT id, count(*) FILTER (WHERE bonus > 4) OVER (ORDER BY id) FROM emp ORDER BY id;
SELECT * FROM (SELECT id, dept, row_number() OVER (PARTITION BY dept ORDER BY salary DESC, id) AS rn FROM emp) s WHERE rn = 1 ORDER BY dept;
SELECT id, row_number() OVER () > 0 FROM emp ORDER BY id;
SELECT id, row_number() OVER w2 FROM emp WINDOW w1 AS (PARTITION BY dept), w2 AS (w1 ORDER BY id) ORDER BY id;
SELECT id, row_number() OVER (ORDER BY id DESC) FROM emp ORDER BY row_number() OVER (ORDER BY id DESC);
SELECT count(*) OVER (), id FROM emp WHERE dept = 'hr';
SELECT array_agg(id) OVER (ORDER BY id ROWS BETWEEN CURRENT ROW AND 1 FOLLOWING) FROM emp ORDER BY id;
-- Errors.
SELECT id FROM emp WHERE row_number() OVER () > 1;
SELECT sum(row_number() OVER ()) FROM emp;
SELECT row_number() OVER (ORDER BY id) FROM emp GROUP BY dept;
SELECT id, row_number() OVER nope FROM emp;
SELECT ntile(0) OVER (ORDER BY id) FROM emp;
SELECT nth_value(id, 0) OVER (ORDER BY id) FROM emp;
SELECT row_number() FROM emp;
SELECT sum(id) OVER (ORDER BY id ROWS BETWEEN -1 PRECEDING AND CURRENT ROW) FROM emp;
SELECT sum(id) OVER (RANGE BETWEEN 1 PRECEDING AND CURRENT ROW) FROM emp;
SELECT id FROM emp GROUP BY id HAVING rank() OVER (ORDER BY id) > 1;
UPDATE emp SET bonus = row_number() OVER ();
DROP TABLE emp;
