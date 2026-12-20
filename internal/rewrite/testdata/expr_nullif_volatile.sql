SELECT NULLIF(set_config('pqlite.x', 'y', false), 'a') FROM pg_class
