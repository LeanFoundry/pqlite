SELECT amtype, count(*), grouping(amtype) FROM pg_am GROUP BY ROLLUP (amtype)
