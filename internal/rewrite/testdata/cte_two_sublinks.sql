WITH t AS (SELECT * FROM pg_am) SELECT (SELECT count(*) FROM t), (SELECT max(oid) FROM t)
