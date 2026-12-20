SELECT amname FROM pg_am WHERE amname NOT IN (SELECT lanname FROM pg_language)
