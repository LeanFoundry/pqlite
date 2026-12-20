SELECT array_agg(relname ORDER BY relname DESC) FILTER (WHERE relkind = 'r'), array_agg(DISTINCT relnatts ORDER BY relnatts) FROM pg_class
