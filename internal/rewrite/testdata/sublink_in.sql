SELECT amname FROM pg_am WHERE amname IN (SELECT lanname FROM pg_language)
