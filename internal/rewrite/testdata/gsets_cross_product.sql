SELECT amtype, amname, grouping(amtype, amname) FROM pg_am GROUP BY amtype, ROLLUP (amname), GROUPING SETS ((oid), ())
