SELECT (SELECT count(*) FROM pg_am a2 WHERE a2.amtype = a1.amtype GROUP BY ROLLUP (a2.amname) ORDER BY 1 LIMIT 1) FROM pg_am a1
