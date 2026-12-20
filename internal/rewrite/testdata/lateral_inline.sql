SELECT v.n, s.m FROM (VALUES (1), (2)) v(n), LATERAL (SELECT n + 1 AS m) s
