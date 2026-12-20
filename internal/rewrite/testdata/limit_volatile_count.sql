SELECT amtype FROM pg_am ORDER BY amtype LIMIT (random() * 3)::int
