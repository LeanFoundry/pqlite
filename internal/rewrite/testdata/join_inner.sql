SELECT a.amname, l.lanname FROM pg_am a JOIN pg_language l ON l.lanname = a.amname
