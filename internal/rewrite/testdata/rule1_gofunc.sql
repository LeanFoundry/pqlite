SELECT relname::text, relpages / 2, - relpages, relnatts + 1 FROM pg_class WHERE relname = 'pg_class'
