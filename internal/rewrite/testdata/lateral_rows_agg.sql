SELECT a.amname, s.n FROM pg_am a LEFT JOIN LATERAL (SELECT count(*) AS n FROM pg_language l WHERE l.lanname = a.amname) s ON true
