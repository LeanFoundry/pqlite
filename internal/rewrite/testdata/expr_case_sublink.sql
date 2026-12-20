SELECT CASE (SELECT 'a'::bpchar) WHEN 'a'::bpchar THEN 1 WHEN 'b'::bpchar THEN 2 END
