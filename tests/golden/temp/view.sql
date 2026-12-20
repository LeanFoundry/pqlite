-- temp views: explicit, implicit through a temp table, errors, CASCADE
CREATE TEMP TABLE tmp_t (id int, v text);
INSERT INTO tmp_t VALUES (1, 'one'), (2, 'two');
CREATE TEMP VIEW tmp_tv AS SELECT id FROM tmp_t;
CREATE VIEW tmp_v AS SELECT id, v FROM tmp_t;
CREATE VIEW public.tmp_v2 AS SELECT id FROM tmp_t;
CREATE VIEW tmp_v3 AS SELECT id FROM tmp_tv;
CREATE VIEW tmp_v4 AS SELECT s.id FROM (SELECT id FROM tmp_t) s;
CREATE VIEW tmp_v5 AS SELECT t.id FROM tmp_t t JOIN (SELECT 1 AS k) j ON true;
CREATE VIEW tmp_v6 AS SELECT 1 AS one;
CREATE TEMP VIEW tmp_tv2 AS SELECT one FROM tmp_v6;
SELECT relname, relkind, relpersistence FROM pg_class WHERE relname IN ('tmp_tv', 'tmp_v', 'tmp_v2', 'tmp_v3', 'tmp_v4', 'tmp_v5', 'tmp_v6', 'tmp_tv2') ORDER BY relname;
SELECT id FROM tmp_tv ORDER BY id;
SELECT id, v FROM tmp_v ORDER BY id;
SELECT id FROM tmp_v3 ORDER BY id;
SELECT id FROM tmp_v4 ORDER BY id;
SELECT id FROM tmp_v5 ORDER BY id;
SELECT one FROM tmp_tv2;
-- the temp schema takes a view with or without TEMP
CREATE TEMP VIEW pg_temp.tmp_x AS SELECT id FROM tmp_t;
CREATE VIEW pg_temp.tmp_y AS SELECT 1 AS one;
SELECT relname, relpersistence FROM pg_class WHERE relname IN ('tmp_x', 'tmp_y') ORDER BY relname;
DROP VIEW tmp_x, tmp_y, tmp_tv2, tmp_v5, tmp_v4, tmp_v3, tmp_v, tmp_tv;
DROP VIEW tmp_v6;
-- a dependent view blocks DROP TABLE, CASCADE drops it
CREATE TEMP TABLE tmp_c1 (id int);
CREATE TEMP VIEW tmp_cv AS SELECT id FROM tmp_c1;
DROP TABLE tmp_c1;
DROP TABLE tmp_c1 CASCADE;
SELECT relname FROM pg_class WHERE relname IN ('tmp_c1', 'tmp_cv') ORDER BY 1;
DROP TABLE tmp_t;
