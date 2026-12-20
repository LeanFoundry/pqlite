SELECT x, count(*) FROM (VALUES ('a'::bpchar), ('a '::bpchar)) v(x) GROUP BY x
