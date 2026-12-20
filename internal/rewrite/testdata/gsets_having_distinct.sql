SELECT DISTINCT amtype FROM pg_am GROUP BY CUBE (amtype, amname) HAVING count(*) > 0 ORDER BY 1 LIMIT 2
