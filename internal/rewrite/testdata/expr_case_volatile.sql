SELECT CASE set_config('pqlite.x', 'y', false)::char(10) WHEN 'a'::char(10) THEN 1 WHEN 'b'::char(10) THEN 2 END FROM pg_class
