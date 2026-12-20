SELECT relpages::text, relhasindex::text, relpages::int8::text FROM pg_class WHERE relname = 'pg_class'
