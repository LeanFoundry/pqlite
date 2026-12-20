SELECT amname FROM pg_am WHERE oid > ALL (SELECT oid FROM pg_language)
