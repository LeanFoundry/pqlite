SELECT (SELECT set_config('pqlite.x', 'y', false)) < ANY (SELECT 'z'::text)
