SELECT DISTINCT ON (amtype) amtype FROM pg_am ORDER BY amtype, set_config('pqlite.x', amname, false)
