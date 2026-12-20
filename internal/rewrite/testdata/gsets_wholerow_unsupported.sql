SELECT amtype, max(pg_am::text) FROM pg_am GROUP BY ROLLUP (amtype)
