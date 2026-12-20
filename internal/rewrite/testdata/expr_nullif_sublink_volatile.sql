SELECT NULLIF((SELECT set_config('pqlite.x', 'y', false)), 'a')
