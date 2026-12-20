SELECT x = y, x <> y, x < y, x <= y, x > y, x >= y, x IS DISTINCT FROM y FROM (VALUES (1.0, 1.00), (NULL, 1)) v(x, y)
