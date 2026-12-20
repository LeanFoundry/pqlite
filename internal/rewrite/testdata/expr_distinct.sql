SELECT relpages IS DISTINCT FROM 1, relname IS NOT DISTINCT FROM 'a', relname IS DISTINCT FROM 'a'::text, relname::char(10) IS DISTINCT FROM 'a'::char(10) FROM pg_class WHERE relname = 'pg_class'
