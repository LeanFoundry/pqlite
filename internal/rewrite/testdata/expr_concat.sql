SELECT 'a' || relpages, relpages || 'a', concat(relname, relpages, 'x'), relname || 'x' FROM pg_class WHERE relname = 'pg_class'
