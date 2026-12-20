-- named prepared statements: \parse, \bind_named, \close_prepared
SELECT $1::int + 1 AS r \parse ext_named_s
\bind_named ext_named_s 1 \g
\bind_named ext_named_s 41 \g
SELECT $1::text AS r \parse ext_named_s
\bind_named ext_named_s 2 \g
\bind_named ext_named_nope 1 \g
SELECT 1 AS one \parse ext_named_t
\bind_named ext_named_t \g
\bind_named ext_named_t 5 \g
\close_prepared ext_named_s
\bind_named ext_named_s 1 \g
\close_prepared ext_named_s
\close_prepared ext_named_nope
\close_prepared ext_named_t
\bind_named ext_named_t \g
