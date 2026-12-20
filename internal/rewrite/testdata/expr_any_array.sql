SELECT 'a' = ANY (reloptions), relname::text <> ALL (reloptions) FROM pg_class WHERE relname = 'pg_class'
