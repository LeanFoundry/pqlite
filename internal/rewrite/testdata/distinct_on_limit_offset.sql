SELECT DISTINCT ON (a) a, b FROM (VALUES (1, 'x'), (1, 'y'), (2, 'z'), (3, 'w')) v(a, b) ORDER BY a, b LIMIT 1 OFFSET 1
