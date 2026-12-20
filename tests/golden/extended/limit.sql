-- LIMIT and OFFSET as parameters
CREATE TABLE ext_limit_t (a integer PRIMARY KEY);
INSERT INTO ext_limit_t VALUES (1), (2), (3), (4), (5);
SELECT a FROM ext_limit_t ORDER BY a LIMIT $1 OFFSET $2 \bind 2 1 \g
SELECT a FROM ext_limit_t ORDER BY a LIMIT $1 OFFSET $2 \bind 0 0 \g
SELECT a FROM ext_limit_t ORDER BY a LIMIT $1 OFFSET $2 \bind 100 0 \g
SELECT a FROM ext_limit_t ORDER BY a LIMIT $1 OFFSET $2 \bind 2 100 \g
SELECT a FROM ext_limit_t ORDER BY a LIMIT $1 OFFSET $2 \bind -1 0 \g
SELECT a FROM ext_limit_t ORDER BY a LIMIT $1 OFFSET $2 \bind 0 -1 \g
SELECT a FROM ext_limit_t ORDER BY a LIMIT $1 OFFSET $2 \bind -1 -1 \g
SELECT a FROM ext_limit_t ORDER BY a LIMIT $1 OFFSET $2 \bind abc 0 \g
SELECT a FROM ext_limit_t ORDER BY a LIMIT $1 \bind 3 \g
SELECT a FROM ext_limit_t ORDER BY a OFFSET $1 \bind 3 \g
SELECT a FROM ext_limit_t ORDER BY a FETCH FIRST $1 ROWS ONLY \bind 2 \g
SELECT a / 2 AS h FROM ext_limit_t ORDER BY h FETCH FIRST $1 ROWS WITH TIES \bind 2 \g
DROP TABLE ext_limit_t;
