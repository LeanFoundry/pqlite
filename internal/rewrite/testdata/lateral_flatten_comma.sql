SELECT a.amname, s.n, l.lanname FROM pg_am a, LATERAL (SELECT count(*) AS n FROM pg_language x WHERE x.lanname = a.amname) s LEFT JOIN pg_language l ON l.oid = s.n
