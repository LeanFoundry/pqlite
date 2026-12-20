SELECT 1 FROM pg_am a, LATERAL (SELECT 1 FROM pg_language l WHERE l.lanname = a.amname) s
