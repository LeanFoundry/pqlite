-- the clock: values differ per run, so only their relations and types are shown
SELECT now() = transaction_timestamp(), now() = CURRENT_TIMESTAMP, now() <= statement_timestamp(), statement_timestamp() <= clock_timestamp();
SELECT pg_typeof(now()), pg_typeof(CURRENT_DATE), pg_typeof(LOCALTIMESTAMP), pg_typeof(CURRENT_TIMESTAMP(2)), pg_typeof(timeofday());
SELECT CURRENT_DATE = 'today'::date, 'tomorrow'::date - 'yesterday'::date, 'now'::timestamptz = now(), LOCALTIMESTAMP = now()::timestamp;
BEGIN;
SELECT now() = transaction_timestamp() AS same;
SELECT pg_sleep(0.01);
SELECT now() = transaction_timestamp(), now() < clock_timestamp();
COMMIT;
-- precision modifiers
SELECT '2024-02-29 13:45:01.123456'::timestamp(0), '2024-02-29 13:45:01.123456'::timestamp(3), '2024-02-29 13:45:01.5'::timestamp(0), '2024-02-29 13:45:01.123456+00'::timestamptz(2);
SELECT 'infinity'::timestamp(2), '294276-12-31 23:59:59.999999'::timestamp(5);
SELECT '2024-02-29 13:45:01.123456'::timestamp(7);
SELECT '2024-02-29'::timestamp(-1);
CREATE TABLE tp (a timestamp(3), b timestamptz(0), c timestamp(6) without time zone, d timestamp with time zone);
INSERT INTO tp VALUES ('2024-02-29 13:45:01.123456', '2024-02-29 13:45:01.6+00', '2024-02-29 13:45:01.123456', '2024-02-29 13:45:01.123456+00');
SELECT * FROM tp;
SELECT format_type(atttypid, atttypmod) FROM pg_attribute WHERE attrelid = 'tp'::regclass AND attnum > 0 ORDER BY attnum;
DROP TABLE tp;
-- casts among the three types and text
SELECT '2024-02-29'::date::timestamp, '2024-02-29'::date::timestamptz, '2024-02-29 13:45:01'::timestamp::date, '2024-07-01 02:00:00+00'::timestamptz::date;
SELECT '2024-02-29 13:45:01'::timestamp::timestamptz, '2024-07-01 12:00:00+00'::timestamptz::timestamp, 'infinity'::date::timestamp, '-infinity'::timestamptz::date;
SELECT '2024-02-29'::date::text, '2024-02-29 13:45'::timestamp::varchar, '2024-07-01 12:00+00'::timestamptz::text, 'Feb 29 2024'::text::date, '2024-02-29 13:45'::varchar::timestamp;
SELECT '5874897-12-31'::date::timestamp;
SELECT '294276-12-31 23:00:00'::timestamp::timestamptz;
-- comparisons, same type and across types
SELECT '2024-02-29'::date < '2024-03-01'::date, '2024-02-29'::date = 'Feb 29 2024'::date, 'infinity'::date > '5874897-12-31'::date, '-infinity'::date < '4714-11-24 BC'::date;
SELECT '2024-02-29 00:00'::timestamp = '2024-02-29'::date, '2024-02-29'::date < '2024-02-29 00:00:01'::timestamp, '2024-07-01 12:00+00'::timestamptz = '2024-07-01 05:00-07'::timestamptz;
SELECT '2024-07-01 05:00'::timestamp = '2024-07-01 12:00+00'::timestamptz, '2024-07-01'::date < '2024-07-01 06:00+00'::timestamptz, 'infinity'::date = 'infinity'::timestamp;
SELECT '5874897-12-31'::date > '294276-12-31 23:59:59'::timestamp, '-infinity'::timestamp < '4714-11-24 BC'::date;
SELECT date_cmp('2024-01-01', '2024-01-02'), timestamp_cmp('2024-01-01', '2024-01-01'), timestamptz_cmp('2024-01-01 00:00+00', '2023-12-31 23:00-02'), date_cmp_timestamp('2024-01-01', '2024-01-01 00:00:01');
SELECT date_larger('2024-01-01', '2024-01-02'), date_smaller('2024-01-01', '2024-01-02'), timestamp_larger('2024-01-01', 'infinity'), timestamptz_smaller('2024-01-01 00:00+00', '2024-01-01 00:00+01');
SELECT isfinite('2024-01-01'::date), isfinite('infinity'::date), isfinite('-infinity'::timestamp), isfinite('2024-01-01'::timestamptz);
-- date arithmetic with integers
SELECT '2024-02-28'::date + 1, 1 + '2024-02-28'::date, '2024-03-01'::date - 1, '2024-03-01'::date - '2024-01-01'::date, 'infinity'::date + 1, '-infinity'::date - 5;
SELECT '5874897-12-31'::date + 1;
SELECT 'infinity'::date - '2024-01-01'::date;
-- WHERE, min, max and keys over columns
CREATE TABLE dc (id int PRIMARY KEY, d date, ts timestamp, tz timestamptz);
INSERT INTO dc VALUES (1, '2024-02-29', '2024-02-29 13:45', '2024-07-01 12:00+00'), (2, '1999-01-08', '1999-01-08 04:05', '1999-01-08 04:05 EST'),
  (3, 'infinity', 'infinity', 'infinity'), (4, '-infinity', '-infinity', '-infinity'), (5, NULL, NULL, NULL);
SELECT id FROM dc WHERE d > '2000-01-01' ORDER BY id;
SELECT id FROM dc WHERE ts BETWEEN '1999-01-01' AND '2024-12-31' ORDER BY id;
SELECT id FROM dc WHERE tz = '2024-07-01 05:00-07' ORDER BY id;
SELECT id FROM dc WHERE d = ts ORDER BY id;
SELECT id FROM dc WHERE d < tz ORDER BY id;
SELECT id FROM dc WHERE tz IN ('1999-01-08 09:05+00', 'infinity') ORDER BY id;
SELECT min(d), max(d), min(ts), max(ts), min(tz), max(tz) FROM dc;
SELECT min(d), max(tz) FROM dc WHERE id IN (1, 2);
CREATE INDEX dc_tz ON dc (tz);
SELECT id FROM dc WHERE tz >= '2000-01-01 00:00+00' ORDER BY tz;
DROP TABLE dc;
-- a foreign key between columns of the same type
CREATE TABLE pd (d date PRIMARY KEY);
CREATE TABLE cd (d date REFERENCES pd);
INSERT INTO pd VALUES ('2024-02-29');
INSERT INTO cd VALUES ('Feb 29 2024');
INSERT INTO cd VALUES ('2024-03-01');
DROP TABLE cd, pd;
-- defaults that read the clock
CREATE TABLE dflt (id int, a timestamptz DEFAULT now(), b date DEFAULT CURRENT_DATE, c timestamp DEFAULT LOCALTIMESTAMP(0));
BEGIN;
INSERT INTO dflt (id) VALUES (1);
SELECT a = now(), b = CURRENT_DATE, c = LOCALTIMESTAMP(0) FROM dflt;
COMMIT;
DROP TABLE dflt;
