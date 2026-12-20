SELECT a.amname, s.lanname FROM pg_am a LEFT JOIN LATERAL (SELECT l.lanname FROM pg_language l WHERE l.lanname = a.amname LIMIT $1) s ON true
