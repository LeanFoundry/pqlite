SELECT relpages + 1, current_setting('pqlite.x'), set_config('pqlite.x', 'y', false), relname::text FROM pg_class WHERE relname = 'pg_class'
