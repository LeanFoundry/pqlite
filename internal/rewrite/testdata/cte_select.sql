WITH t AS (SELECT oid, relname FROM pg_class WHERE relpages > 150) SELECT * FROM t ORDER BY oid
