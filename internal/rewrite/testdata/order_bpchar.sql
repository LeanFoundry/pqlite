SELECT x FROM (VALUES ('a'::bpchar), ('a '::bpchar)) v(x) ORDER BY x DESC
