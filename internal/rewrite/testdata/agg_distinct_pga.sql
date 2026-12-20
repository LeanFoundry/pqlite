SELECT string_agg(DISTINCT relname::text, ',') FROM pg_class
