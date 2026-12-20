SELECT count(*), grouping(amtype) FROM pg_am GROUP BY GROUPING SETS ((), (amtype))
