-- values that the input function rejects: CONTEXT names the parameter and the value
SELECT $1::int AS r \bind abc \g
SELECT $1::int AS r \bind '' \g
SELECT $1::bool AS a, $2::int AS b \bind t xx \g
SELECT $1::bool AS r \bind 'it''s' \g
SELECT $1::bytea AS r \bind '\\xzz' \g
SELECT $1::int2 AS r \bind 32768 \g
SELECT $1::regclass AS r \bind ext_bind_errors_nope \g
-- the number of values must match the statement
SELECT $1::int AS a, $2::int AS b \bind 1 \g
SELECT $1::int AS a \bind 1 2 \g
SELECT 1 AS one \bind 1 \g
SELECT $1::int AS a \bind \g
-- the session still works
SELECT $1::int + 1 AS r \bind 1 \g
