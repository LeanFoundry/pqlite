-- parameter types inferred from the context, shown by the results
CREATE TABLE ext_infer_t (a integer PRIMARY KEY, b text, c varchar(5), d name);
INSERT INTO ext_infer_t VALUES (1, 'one', 'uno', 'x'), (2, 'two', 'dos', 'y'), (3, 'three', 'tres', 'z');
SELECT pg_typeof($1 + 1) AS t, $1 + 1 AS r \bind 41 \g
SELECT pg_typeof($1::bigint) AS t, $1::bigint AS r \bind 9 \g
SELECT pg_typeof($1 || 'x') AS t, $1 || 'x' AS r \bind ab \g
SELECT pg_typeof($1 = $2) AS t, $1 = $2 AS r \bind a a \g
SELECT a, b FROM ext_infer_t WHERE a = $1 ORDER BY a \bind 2 \g
SELECT a FROM ext_infer_t WHERE b = $1 ORDER BY a \bind three \g
SELECT a FROM ext_infer_t WHERE a = ANY($1) ORDER BY a \bind '{1,3}' \g
SELECT a FROM ext_infer_t WHERE a IN ($1, $2) ORDER BY a \bind 1 2 \g
SELECT a FROM ext_infer_t WHERE a BETWEEN $1 AND $2 ORDER BY a \bind 2 3 \g
SELECT COALESCE($1, a) AS r FROM ext_infer_t ORDER BY a \bind 7 \g
SELECT a FROM ext_infer_t WHERE c = $1 ORDER BY a \bind dos \g
SELECT a FROM ext_infer_t WHERE d = $1 ORDER BY a \bind z \g
SELECT $1 UNION SELECT 1 ORDER BY 1 \bind 5 \g
SELECT CASE WHEN a = 1 THEN $1 ELSE 'x' END AS r FROM ext_infer_t ORDER BY a \bind y \g
INSERT INTO ext_infer_t (a, b) VALUES ($1, $2) RETURNING a, b \bind 4 four \g
UPDATE ext_infer_t SET b = $2 WHERE a = $1 RETURNING a, b \bind 4 FOUR \g
INSERT INTO ext_infer_t VALUES ($1) ON CONFLICT (a) DO UPDATE SET b = $2 RETURNING a, b \bind 4 again \g
SELECT a, b FROM ext_infer_t ORDER BY a;
DROP TABLE ext_infer_t;
