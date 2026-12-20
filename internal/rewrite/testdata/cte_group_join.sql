WITH t AS (SELECT amtype, count(*) AS c FROM pg_am GROUP BY amtype) SELECT a.amname, t.c FROM pg_am a JOIN t ON t.amtype = a.amtype ORDER BY 1
