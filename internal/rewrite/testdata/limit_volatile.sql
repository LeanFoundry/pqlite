SELECT amtype FROM pg_am ORDER BY amtype OFFSET (random() * 3)::int
