SELECT n, m, y FROM (VALUES (1), (2)) v(n), LATERAL (SELECT n + 1 AS m) s, (VALUES (1)) a(x) RIGHT JOIN (VALUES (5)) b(y) ON a.x = b.y ORDER BY 1
