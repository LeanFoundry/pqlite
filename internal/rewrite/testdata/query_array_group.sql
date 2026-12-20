SELECT reloptions, count(*) FROM pg_class GROUP BY reloptions UNION SELECT DISTINCT reloptions, 1 FROM pg_class
