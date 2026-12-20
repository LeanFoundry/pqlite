SELECT amtype, unnest(ARRAY[1, 2]) FROM pg_am GROUP BY ROLLUP (amtype)
