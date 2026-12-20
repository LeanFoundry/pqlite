SELECT 1 FROM pg_am a LEFT JOIN (pg_language l JOIN LATERAL (SELECT 1 WHERE l.lanname = a.amname) s ON true) ON true
