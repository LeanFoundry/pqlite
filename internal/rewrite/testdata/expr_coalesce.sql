SELECT COALESCE(relpages, relallvisible, 0), COALESCE(relpages), COALESCE(relname::text, 'x') FROM pg_class WHERE relname = 'pg_class'
