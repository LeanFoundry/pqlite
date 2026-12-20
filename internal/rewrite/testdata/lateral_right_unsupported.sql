SELECT 1 FROM pg_am a JOIN LATERAL (SELECT 1 WHERE a.amname = 'x') s ON true RIGHT JOIN pg_language l ON true
