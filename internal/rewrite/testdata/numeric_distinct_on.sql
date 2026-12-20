SELECT DISTINCT ON (x) x, y FROM (VALUES (1.0, 2)) v(x, y) ORDER BY x, y
