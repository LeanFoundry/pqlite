WITH t AS (SELECT 1 AS x) SELECT (SELECT t.x + a.oid::int FROM t) FROM pg_am a ORDER BY 1
