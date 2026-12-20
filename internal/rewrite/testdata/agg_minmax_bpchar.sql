SELECT max(x), min(x) FROM (VALUES ('a '::char(3)), ('b'::char(3))) v(x)
