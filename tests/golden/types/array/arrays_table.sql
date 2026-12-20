-- arrays_table: array columns in CREATE TABLE, INSERT, UPDATE, SELECT and RETURNING.
CREATE TABLE arr_t (id int PRIMARY KEY, tags text[] NOT NULL DEFAULT '{}', nums int[], big bigint[] DEFAULT ARRAY[]::bigint[], names varchar(5)[], amounts numeric(6,2)[], flags bool[], days date[], grid int[][]);
INSERT INTO arr_t (id) VALUES (1) RETURNING *;
INSERT INTO arr_t VALUES (2, '{a,b}', '{1,2,3}', ARRAY[10000000000, 2], ARRAY['ab', 'cd'], '{1.5,2.25}', '{t,f}', '{2024-01-02}', '{{1,2},{3,4}}');
INSERT INTO arr_t (id, tags, nums) VALUES (3, ARRAY['x', NULL, 'y z'], ARRAY[1, NULL]), (4, '{"a,b","c\"d"}', NULL) RETURNING id, tags, nums;
INSERT INTO arr_t (id, nums, big) SELECT 5, big::int[], nums::bigint[] FROM arr_t WHERE id = 3;
INSERT INTO arr_t (id, amounts) VALUES (6, '{1.005,2}'), (7, ARRAY[3, 4.5]);
INSERT INTO arr_t (id, tags) VALUES (8, ARRAY[1, 2]);
SELECT * FROM arr_t ORDER BY id;
SELECT id, tags[1], nums[2], cardinality(tags), array_length(nums, 1), grid[2][1] FROM arr_t ORDER BY id;
SELECT id FROM arr_t WHERE 'a' = ANY (tags) ORDER BY id;
SELECT id FROM arr_t WHERE 2 = ANY (nums) OR tags @> ARRAY['x'] ORDER BY id;
SELECT id FROM arr_t WHERE tags = '{a,b}' OR nums = ARRAY[1, NULL] ORDER BY id;
SELECT id FROM arr_t WHERE tags && ARRAY['a', 'x', 'q'] ORDER BY id;
SELECT id, tags FROM arr_t ORDER BY tags, id;
SELECT tags, count(*) FROM arr_t GROUP BY tags ORDER BY tags;
UPDATE arr_t SET tags = tags || 'new'::text, nums = array_append(nums, 9) WHERE id IN (2, 4) RETURNING id, tags, nums;
UPDATE arr_t SET nums = ARRAY[7, 8], tags = DEFAULT, names = '{abcde}' WHERE id = 1 RETURNING *;
UPDATE arr_t SET tags = array_remove(tags, 'a') WHERE id = 2 RETURNING tags;
DELETE FROM arr_t WHERE nums = '{7,8}' RETURNING id;
SELECT attname, format_type(atttypid, atttypmod), attndims FROM pg_attribute WHERE attrelid = 'arr_t'::regclass AND attnum > 0 ORDER BY attnum;
CREATE TABLE arr_chk (a int[] CHECK (cardinality(a) <= 2), b text[] DEFAULT ARRAY['x', 'y'], c int[] DEFAULT '{1,2}'::int[] NOT NULL);
INSERT INTO arr_chk (a) VALUES ('{1,2}') RETURNING *;
SELECT pg_get_expr(adbin, adrelid) FROM pg_attrdef WHERE adrelid = 'arr_chk'::regclass ORDER BY adnum;
ALTER TABLE arr_chk ADD COLUMN d bigint[] DEFAULT '{5}';
ALTER TABLE arr_chk ALTER COLUMN c TYPE bigint[];
SELECT * FROM arr_chk;
-- Errors.
INSERT INTO arr_chk (a) VALUES ('{1,2,3}');
INSERT INTO arr_chk (c) VALUES (NULL);
INSERT INTO arr_t (id, names) VALUES (10, '{abcdefgh}');
INSERT INTO arr_t (id, amounts) VALUES (10, '{12345.678}');
INSERT INTO arr_t (id, nums) VALUES (10, '{a}');
INSERT INTO arr_t (id, nums) VALUES (10, ARRAY['a', 'b']);
INSERT INTO arr_t (id, tags) VALUES (10, NULL);
-- Cleanup.
DROP TABLE arr_t, arr_chk;
