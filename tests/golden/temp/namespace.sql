-- the temp schema: pg_temp qualification, persistence errors, SET SCHEMA, search_path, other sessions
CREATE TABLE pg_temp.tmp_a (id int);
SELECT relname, relpersistence, relnamespace = pg_my_temp_schema() AS mine FROM pg_class WHERE relname = 'tmp_a';
SELECT substr(n.nspname::text, 1, 8) = 'pg_temp_' AS temp_name FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace WHERE c.relname = 'tmp_a';
SELECT pg_is_other_temp_schema(pg_my_temp_schema());
-- errors: the temp schema takes only temporary relations
CREATE TEMP TABLE public.tmp_b (id int);
CREATE UNLOGGED TABLE pg_temp.tmp_c (id int);
SELECT relname FROM pg_class WHERE relname IN ('tmp_b', 'tmp_c') ORDER BY 1;
-- qualified use
INSERT INTO pg_temp.tmp_a VALUES (1), (2);
SELECT id FROM pg_temp.tmp_a ORDER BY id;
-- SET SCHEMA into and out of the temp schema
CREATE TABLE tmp_p (id int);
ALTER TABLE tmp_p SET SCHEMA pg_temp;
ALTER TABLE pg_temp.tmp_a SET SCHEMA public;
DROP TABLE tmp_p;
-- a temp table masks a permanent one of the same name, wherever pg_temp stands in search_path
CREATE TABLE public.tmp_m (src text);
INSERT INTO public.tmp_m VALUES ('public');
CREATE TEMP TABLE tmp_m (src text);
INSERT INTO tmp_m VALUES ('temp');
SELECT src FROM tmp_m;
SET search_path = public, pg_temp;
SELECT src FROM tmp_m;
SET search_path = pg_temp, public;
SELECT src FROM tmp_m;
RESET search_path;
SELECT src FROM tmp_m;
DROP TABLE pg_temp.tmp_m;
DROP TABLE public.tmp_m;
-- creating in an unqualified name with only pg_temp on the path
SET search_path = pg_temp;
CREATE TABLE tmp_d (a int);
SELECT relname, relpersistence FROM pg_class WHERE relname = 'tmp_d';
RESET search_path;
-- another session sees none of it
CREATE TEMP TABLE tmp_x (id int);
\c
SELECT pg_my_temp_schema() = 0 AS no_temp_schema;
SELECT pg_is_other_temp_schema(pg_my_temp_schema());
SELECT * FROM tmp_x;
SELECT * FROM pg_temp.tmp_x;
DROP TABLE pg_temp.tmp_x;
DROP TABLE IF EXISTS pg_temp.tmp_x;
-- the temp schema appears with the first temp relation
CREATE TEMP TABLE tmp_e (id int);
SELECT pg_my_temp_schema() <> 0 AS has_temp_schema;
SELECT pg_is_other_temp_schema(pg_my_temp_schema());
DROP TABLE pg_temp.tmp_e;
