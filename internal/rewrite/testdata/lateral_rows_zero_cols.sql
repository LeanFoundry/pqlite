SELECT a.amname FROM pg_am a, LATERAL (SELECT FROM pg_language l WHERE l.lanname = a.amname) s
