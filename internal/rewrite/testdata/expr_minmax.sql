SELECT GREATEST(relpages, 1), LEAST(relname, 'a') FROM pg_class WHERE relname = 'pg_class'
