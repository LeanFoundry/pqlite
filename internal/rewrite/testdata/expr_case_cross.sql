SELECT CASE relname WHEN 'pg_class'::text THEN 1 WHEN 'pg_type'::text THEN 2 END FROM pg_class WHERE relname = 'pg_class'
