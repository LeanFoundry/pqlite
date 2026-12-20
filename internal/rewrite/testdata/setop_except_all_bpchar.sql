SELECT x FROM (VALUES ('a'::bpchar), ('a '::bpchar), ('b'::bpchar)) v(x) EXCEPT ALL SELECT 'a '::bpchar
