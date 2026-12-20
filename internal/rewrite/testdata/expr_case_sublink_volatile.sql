SELECT CASE (SELECT set_config('pqlite.x', 'y', false))::bpchar WHEN 'a'::bpchar THEN 1 WHEN 'b'::bpchar THEN 2 END
