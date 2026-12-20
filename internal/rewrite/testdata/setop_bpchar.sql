SELECT x FROM (VALUES ('a'::bpchar)) v(x) UNION SELECT 'a '::bpchar
