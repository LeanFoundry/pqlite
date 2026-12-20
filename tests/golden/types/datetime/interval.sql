-- interval input; output in the session's IntervalStyle (postgres_verbose)
SELECT '1 day'::interval, '1 year 2 mons 3 days 04:05:06.789'::interval, '-1 day +02:03'::interval, '@ 1 hour ago'::interval, '1.5 weeks'::interval, '10000 years'::interval;
SELECT 'P1Y2M3DT4H5M6S'::interval, 'P0.5Y'::interval, 'PT36H'::interval, 'P0001-02-03T04:05:06'::interval, '1-2'::interval, '3 4:05:06'::interval;
SELECT 'infinity'::interval, '-infinity'::interval, '00:00:00'::interval, '-00:00:01.5'::interval, '178000000 years'::interval, pg_typeof('1 day'::interval);
SELECT ''::interval;
SELECT 'garbage'::interval;
SELECT '1 day 1 day'::interval;
SELECT '2147483648 days'::interval;
SELECT '178956971 years'::interval;
SELECT 'P1.5'::interval;
-- the four IntervalStyles
SET IntervalStyle = postgres;
SELECT '1 year 2 mons -3 days 04:05:06.5'::interval, '-1 day'::interval, '1 mon -1 sec'::interval, 'infinity'::interval;
SET IntervalStyle = sql_standard;
SELECT '1 year 2 mons'::interval, '3 days 04:05:06'::interval, '1 year 2 mons -3 days 04:05:06.5'::interval, '-1 year -2 mons'::interval, '-3 4:05:06'::interval;
SET IntervalStyle = iso_8601;
SELECT '1 year 2 mons -3 days 04:05:06.5'::interval, '0'::interval, '-1.5 sec'::interval;
RESET IntervalStyle;
-- precision and field restrictions
SELECT '1 year 2 mons 3 days 04:05:06.789'::interval year, '1 year 2 mons 3 days 04:05:06.789'::interval month, '1 year 2 mons 3 days 04:05:06.789'::interval day to hour;
SELECT '1 year 2 mons 3 days 04:05:06.789'::interval hour to minute, '1 year 2 mons 3 days 04:05:06.789'::interval second(1), '04:05:06.789'::interval(2), '04:05:06.789'::interval minute to second(0);
SELECT interval '1' year, interval '1' month, interval '1' day, interval '1' hour, interval '1' minute, interval '1' second, interval '1:2' hour to minute, interval '1 2:03' day to minute;
SELECT interval(3) '1.23456 sec', '1.23456 sec'::interval(7);
SELECT '1 sec'::interval(-1);
CREATE TABLE ti (a interval, b interval year to month, c interval(2), d interval day to second(0));
INSERT INTO ti VALUES ('1 year 2 mons 3 days 04:05:06.789', '1 year 2 mons 3 days 04:05:06.789', '1 year 2 mons 3 days 04:05:06.789', '1 year 2 mons 3 days 04:05:06.789');
SELECT * FROM ti;
SELECT format_type(atttypid, atttypmod) FROM pg_attribute WHERE attrelid = 'ti'::regclass AND attnum > 0 ORDER BY attnum;
DROP TABLE ti;
-- comparisons: 30 days equal 1 month, 24 hours equal 1 day
SELECT '1 mon'::interval = '30 days'::interval, '1 day'::interval = '24 hours'::interval, '1 year'::interval = '360 days'::interval, '1 mon'::interval < '31 days'::interval;
SELECT '-infinity'::interval < '-178000000 years'::interval, 'infinity'::interval > '178000000 years'::interval, 'infinity'::interval = 'infinity'::interval;
SELECT interval_cmp('1 mon', '30 days'), interval_cmp('1 mon', '29 days'), interval_cmp('-1 sec', '0'), interval_larger('1 mon', '31 days'), interval_smaller('1 mon', '30 days'), interval_larger('30 days', '1 mon');
-- casts to and from text
SELECT '1 day 02:03'::interval::text, '1 day'::text::interval, '1 day'::varchar::interval, 'P1D'::text::interval;
-- columns: storage, keys, ORDER BY, DISTINCT, GROUP BY, min, max
CREATE TABLE iv (id int PRIMARY KEY, v interval);
INSERT INTO iv VALUES (1, '1 mon'), (2, '30 days'), (3, '720 hours'), (4, '1 day'), (5, '-1 day'), (6, 'infinity'), (7, '-infinity'), (8, NULL), (9, '24:00:00');
SELECT id, v FROM iv ORDER BY v, id;
SELECT id, v FROM iv ORDER BY v DESC NULLS LAST, id;
SELECT count(DISTINCT v) FROM iv;
SELECT count(*) FROM (SELECT v FROM iv GROUP BY v) s;
SELECT min(v), max(v) FROM iv WHERE id < 6;
SELECT min(v), max(v) FROM iv;
SELECT id FROM iv WHERE v = '30 days' ORDER BY id;
SELECT id FROM iv WHERE v > '1 day' ORDER BY id;
SELECT id FROM iv WHERE v BETWEEN '-1 day' AND '1 day' ORDER BY id;
CREATE TABLE ivu (v interval UNIQUE);
INSERT INTO ivu VALUES ('1 mon');
INSERT INTO ivu VALUES ('30 days');
INSERT INTO ivu VALUES ('1 mon 1 sec');
CREATE INDEX iv_v ON iv (v);
SELECT id FROM iv WHERE v >= '1 mon' ORDER BY v, id;
COPY iv TO stdout;
SET IntervalStyle = iso_8601;
COPY iv TO stdout;
RESET IntervalStyle;
DROP TABLE iv, ivu;
-- SET TIME ZONE with an interval
SET TIME ZONE INTERVAL '+05:30' HOUR TO MINUTE;
SHOW TimeZone;
SELECT '2024-07-01 12:00:00+00'::timestamptz;
SET TIME ZONE INTERVAL '1 day';
RESET TimeZone;
