SELECT a.amname, s.n FROM pg_am a JOIN (pg_language l JOIN LATERAL (SELECT l.lanname AS n) s ON true) ON a.amname = 'btree' ORDER BY 2 LIMIT 2
