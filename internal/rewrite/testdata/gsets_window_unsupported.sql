SELECT amtype, count(*), rank() OVER () FROM pg_am GROUP BY ROLLUP (amtype)
