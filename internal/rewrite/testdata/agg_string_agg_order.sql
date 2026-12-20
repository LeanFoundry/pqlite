SELECT string_agg(relname::text, ',' ORDER BY relname DESC) FROM pg_class
