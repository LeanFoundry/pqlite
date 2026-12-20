SELECT amtype FROM pg_am ORDER BY amtype FETCH FIRST ((random() * 3)::int) ROWS WITH TIES
