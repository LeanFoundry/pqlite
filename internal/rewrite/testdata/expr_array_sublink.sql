SELECT ARRAY(SELECT relname FROM pg_class ORDER BY relname LIMIT 2), (SELECT ARRAY(SELECT attnum FROM pg_attribute WHERE attrelid = c.oid ORDER BY attnum)) FROM pg_class c
