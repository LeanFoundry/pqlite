-- parameters whose type cannot be inferred, or inferred twice differently
SELECT $1 IS NULL \bind 1 \g
SELECT 1,
       $2 \bind 1 2 \g
SELECT pg_typeof($1) \bind 1 \g
SELECT 1,
       $0 \bind 1 \g
SELECT $1,
       $1 + 1 \bind 1 \g
CREATE TABLE ext_infer_errors_t (a integer, b text);
INSERT INTO ext_infer_errors_t
VALUES ($1, $1) \bind 1 \g
INSERT INTO ext_infer_errors_t VALUES ($1, $2) \bind 1 \g
SELECT 1 FROM ext_infer_errors_t WHERE a = $1 \bind abc \g
SELECT count(*) FROM ext_infer_errors_t;
DROP TABLE ext_infer_errors_t;
