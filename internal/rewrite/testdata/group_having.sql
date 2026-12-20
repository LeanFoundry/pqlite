SELECT relkind, count(*) FROM pg_class GROUP BY relkind HAVING count(*) > 5
