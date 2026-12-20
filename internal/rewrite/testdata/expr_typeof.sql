SELECT pg_typeof(relpages), pg_typeof(relname), pg_typeof(relpages + 1) FROM pg_class WHERE relname = 'pg_class'
