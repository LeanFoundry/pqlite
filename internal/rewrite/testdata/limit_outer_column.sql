SELECT amname FROM pg_am a WHERE EXISTS (SELECT 1 FROM pg_am b LIMIT a.oid::bigint)
