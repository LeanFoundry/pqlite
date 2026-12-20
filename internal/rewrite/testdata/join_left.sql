SELECT a.amname, l.lanname FROM pg_am a LEFT JOIN pg_language l ON l.lanname = a.amname WHERE l.lanname IS NULL
