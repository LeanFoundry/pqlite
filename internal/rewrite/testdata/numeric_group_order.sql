SELECT x, count(*) FROM (VALUES (1.0), (1.00), (NULL)) v(x) GROUP BY x ORDER BY x DESC
