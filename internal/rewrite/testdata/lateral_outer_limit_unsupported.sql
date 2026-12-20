SELECT 1 FROM pg_am a, LATERAL (SELECT l.lanname FROM pg_language l LIMIT a.oid::int) s
