SELECT amname FROM pg_am WHERE EXISTS (SELECT 1 FROM pg_language WHERE lanname = 'sql')
