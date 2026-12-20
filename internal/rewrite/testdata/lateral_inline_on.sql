SELECT n, m FROM (VALUES (1), (2)) v(n) JOIN LATERAL (SELECT n + 1 AS m) s ON m > 2
