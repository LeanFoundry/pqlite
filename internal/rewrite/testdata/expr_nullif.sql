SELECT NULLIF(relpages, 1), NULLIF(relname, relname || 'x') FROM pg_class WHERE relname = 'pg_class'
