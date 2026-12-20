SELECT CASE relname::char(10) WHEN 'pg_class'::char(10) THEN 1 END FROM pg_class WHERE relname = 'pg_class'
