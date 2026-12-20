SELECT a.amname, s.k FROM pg_am a, LATERAL (SELECT 1 AS k) s
