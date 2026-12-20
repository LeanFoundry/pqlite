SELECT amtype, sum(random()) FROM pg_am GROUP BY ROLLUP (amtype)
