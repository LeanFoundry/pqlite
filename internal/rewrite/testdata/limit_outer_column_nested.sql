SELECT amname, (SELECT max(g) FROM (SELECT oid AS g FROM pg_am b ORDER BY g OFFSET a.oid::bigint) s) FROM pg_am a
