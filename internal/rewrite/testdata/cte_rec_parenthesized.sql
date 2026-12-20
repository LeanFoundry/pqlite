WITH RECURSIVE r(n) AS (SELECT 1 UNION ALL SELECT x.n + 1 FROM pg_am e, (pg_am f JOIN r x ON x.n = f.oid) WHERE x.n < 3) SELECT * FROM r
