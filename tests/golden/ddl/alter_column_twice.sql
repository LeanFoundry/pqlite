-- ALTER COLUMN TYPE twice on one column is refused only when the first has changed the type or its modifier
CREATE TABLE tw (a int, b varchar(5), c int);
INSERT INTO tw VALUES (1, 'ab', 3), (2, 'cd', 4);
ALTER TABLE tw ALTER a TYPE int, ALTER a TYPE bigint;
ALTER TABLE tw ALTER b TYPE varchar(5), ALTER b TYPE text;
ALTER TABLE tw ALTER c TYPE bigint, ALTER c TYPE int;
ALTER TABLE tw ALTER c TYPE bigint, ALTER c TYPE bigint;
ALTER TABLE tw ALTER b TYPE varchar(6), ALTER b TYPE varchar(7);
SELECT a, pg_typeof(a), b, pg_typeof(b), c, pg_typeof(c) FROM tw ORDER BY a;
SELECT attname, atttypid::regtype, atttypmod FROM pg_attribute WHERE attrelid = 'tw'::regclass AND attnum > 0 ORDER BY attnum;
DROP TABLE tw;
