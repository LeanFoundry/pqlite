WITH t(n, s) AS (SELECT amname, amtype FROM pg_am) SELECT n FROM t WHERE s = 't' ORDER BY 1
