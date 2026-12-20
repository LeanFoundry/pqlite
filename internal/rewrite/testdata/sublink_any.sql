SELECT amname FROM pg_am WHERE oid < ANY (SELECT oid FROM pg_language)
