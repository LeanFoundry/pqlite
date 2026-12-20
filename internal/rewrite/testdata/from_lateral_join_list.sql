SELECT a.amname, s.n FROM pg_am a, pg_language l JOIN LATERAL (SELECT l.lanname AS n) s ON true ORDER BY 1, 2 LIMIT 2
