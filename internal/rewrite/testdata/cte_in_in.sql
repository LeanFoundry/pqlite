SELECT amname FROM pg_am WHERE oid IN (WITH b AS (SELECT amhandler FROM pg_am) SELECT amhandler FROM b) ORDER BY 1
