SELECT amname, (SELECT lanname FROM pg_language l WHERE l.lanname = a.amname) FROM pg_am a
