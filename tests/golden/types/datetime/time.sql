-- time input and output
SELECT '13:45:01'::time, '13:45:01.123456'::time, '1:45 PM'::time, '01:45:01 am'::time, '12:00 AM'::time, '12:00 PM'::time, 'allballs'::time, '24:00:00'::time;
SELECT '13:45'::time, '134501'::time, '13:45:01.9999995'::time, '23:59:59.9999995'::time, 'T13:45:01'::time, '2024-02-29 13:45:01'::time, '13:45:01 PST'::time, '13:45:01+05'::time;
SELECT '24:00:01'::time;
SELECT '13:60:00'::time;
SELECT '25:00'::time;
SELECT 'now'::time IS NOT NULL AS has_now;
SELECT 'infinity'::time;
SELECT ''::time;
-- timetz input and output
SELECT '13:45:01+05'::timetz, '13:45:01-08'::timetz, '13:45:01.5+05:30'::timetz, '13:45:01 PST'::timetz, '13:45:01 PDT'::timetz, '13:45:01 UTC'::timetz, '24:00:00+00'::timetz;
SELECT '13:45:01 America/New_York'::timetz;
SELECT '2024-07-01 13:45:01 America/New_York'::timetz, '2024-01-01 13:45:01 America/New_York'::timetz, '13:45:01+15:59'::timetz, '13:45:01-15:59:59'::timetz;
SELECT '13:45:01+16'::timetz;
SELECT '13:45:01 foo'::timetz;
SELECT 'allballs'::timetz;
-- typmods and scale
SELECT '13:45:01.123456'::time(0), '13:45:01.123456'::time(3), '13:45:01.5'::time(0), '23:59:59.5'::time(0), '13:45:01.123456+05'::timetz(2), '23:59:59.99+00'::timetz(1);
SELECT '13:45:01.123456'::time(7);
SELECT '13:45:01'::time(-1);
CREATE TABLE tt (a time(2), b timetz(0), c time without time zone, d time with time zone, e time(6) with time zone);
INSERT INTO tt VALUES ('13:45:01.126', '13:45:01.6+02', '13:45:01.123456', '13:45:01.123456-03', '13:45:01.1234567+00');
SELECT * FROM tt;
SELECT format_type(atttypid, atttypmod) FROM pg_attribute WHERE attrelid = 'tt'::regclass AND attnum > 0 ORDER BY attnum;
DROP TABLE tt;
-- DateStyle does not change time output
SET DateStyle = 'ISO, YMD';
SELECT '13:45:01.5'::time, '13:45:01.5+05:30'::timetz;
SET DateStyle = 'SQL, DMY';
SELECT '13:45:01.5'::time, '13:45:01.5+05:30'::timetz;
SET DateStyle = 'German';
SELECT '13:45:01.5'::time, '13:45:01.5+05:30'::timetz;
RESET DateStyle;
-- casts
SELECT '2024-02-29 13:45:01.5'::timestamp::time, '2024-07-01 12:00+00'::timestamptz::time, '2024-07-01 12:00+00'::timestamptz::timetz, '2024-01-01 12:00+00'::timestamptz::timetz;
SELECT '13:45:01+05'::timetz::time, '01:02:03'::interval::time, '13:45:01'::time::interval, '-01:00'::interval::time, '1 day 01:00'::interval::time;
SELECT '13:45'::time::text, '13:45+01'::timetz::varchar, '13:45'::text::time, '13:45+01'::text::timetz;
SELECT '2024-02-29'::date + '13:45'::time, '13:45'::time + '2024-02-29'::date, '2024-07-01'::date + '13:45+02'::timetz, '13:45+02'::timetz + '2024-07-01'::date;
-- comparisons
SELECT '13:45'::time < '13:46'::time, '13:45'::time = '13:45:00.000000'::time, '24:00'::time > '23:59:59.999999'::time, time_cmp('13:45', '13:44'), time_larger('13:45', '13:46'), time_smaller('13:45', '13:46');
SELECT '13:45+00'::timetz = '14:45+01'::timetz, '13:45+00'::timetz < '14:45+01'::timetz, '14:45+01'::timetz < '13:45+00'::timetz, timetz_cmp('13:45+00', '14:45+01'), timetz_larger('13:45+00', '14:45+01'), timetz_smaller('13:45+00', '14:45+01');
SELECT '13:45-08'::timetz > '20:00+00'::timetz, '23:00-08'::timetz > '06:00+00'::timetz;
-- arithmetic
SELECT '13:45'::time + '01:30'::interval, '01:30'::interval + '13:45'::time, '13:45'::time - '14:00'::interval, '23:00'::time + '2 hours'::interval, '13:45'::time - '12:00'::time, '12:00'::time - '13:45'::time;
SELECT '13:45'::time + '1 day 1 hour'::interval, '13:45'::time + '1 mon'::interval, '24:00'::time + '0'::interval;
SELECT '13:45+05'::timetz + '01:30'::interval, '01:30'::interval + '13:45+05'::timetz, '00:30+05'::timetz - '01:00'::interval, '23:30-02'::timetz + '1 hour'::interval;
SELECT '13:45'::time + 'infinity'::interval;
SELECT '13:45+05'::timetz - '-infinity'::interval;
-- extract and date_part
SELECT extract(hour FROM '13:45:01.5'::time), extract(minute FROM '13:45:01.5'::time), extract(second FROM '13:45:01.5'::time), extract(milliseconds FROM '13:45:01.5'::time), extract(microseconds FROM '13:45:01.5'::time), extract(epoch FROM '13:45:01.5'::time);
SELECT date_part('hour', '13:45:01.5'::time), date_part('epoch', '24:00'::time), date_part('second', '13:45:01.5'::time);
SELECT extract(day FROM '13:45'::time);
SELECT extract(timezone FROM '13:45'::time);
SELECT extract(hour FROM '13:45:01.5+05:30'::timetz), extract(timezone FROM '13:45:01.5+05:30'::timetz), extract(timezone_hour FROM '13:45:01.5-05:30'::timetz), extract(timezone_minute FROM '13:45:01.5-05:30'::timetz), extract(epoch FROM '13:45:01.5+05:30'::timetz);
SELECT date_part('timezone', '13:45+05:30'::timetz), date_part('epoch', '00:00-01'::timetz);
SELECT extract(month FROM '13:45+05'::timetz);
SELECT extract(foo FROM '13:45'::time);
-- AT TIME ZONE and timezone() on timetz
SELECT '13:45+05'::timetz AT TIME ZONE 'UTC', '13:45+05'::timetz AT TIME ZONE '-02:00', '13:45+05'::timetz AT TIME ZONE INTERVAL '03:30', timezone('Asia/Kolkata', '13:45+00'::timetz);
SELECT '13:45+05'::timetz AT TIME ZONE 'America/New_York' IS NOT NULL AS has_value, '13:45+05'::timetz AT LOCAL IS NOT NULL AS has_local;
SELECT '13:45+05'::timetz AT TIME ZONE 'Mars/Olympus';
SELECT '13:45+05'::timetz AT TIME ZONE INTERVAL '1 day';
-- a time without zone takes the session zone's offset of today: a zone without DST keeps it fixed
SET TimeZone = 'Asia/Tokyo';
SELECT '13:45:01'::timetz, '13:45:01'::time::timetz, '13:45'::time AT TIME ZONE 'UTC', '13:45'::time AT LOCAL, CURRENT_TIME::text LIKE '%+09' AS tokyo;
RESET TimeZone;
-- make_time
SELECT make_time(13, 45, 1.5), make_time(0, 0, 0), make_time(24, 0, 0);
SELECT make_time(24, 0, 0.5);
SELECT make_time(13, 60, 0);
-- clock values: only types and relations
SELECT pg_typeof(CURRENT_TIME), pg_typeof(CURRENT_TIME(2)), pg_typeof(LOCALTIME), pg_typeof(LOCALTIME(0));
SELECT CURRENT_TIME = now()::timetz, LOCALTIME = now()::time, LOCALTIME(0) = date_trunc('second', now())::time OR LOCALTIME(0) = date_trunc('second', now() + '0.5 s'::interval)::time;
-- columns, keys, ORDER BY
CREATE TABLE tc (id int PRIMARY KEY, t time UNIQUE, z timetz);
INSERT INTO tc VALUES (1, '13:45', '13:45+00'), (2, '00:00', '14:45+01'), (3, '24:00', '05:00-08'), (4, '23:59:59.999999', '13:44:59.999999+00'), (5, NULL, NULL);
INSERT INTO tc VALUES (6, '13:45:00', '00:00+00');
SELECT id, t FROM tc ORDER BY t, id;
SELECT id, z FROM tc ORDER BY z, id;
SELECT id FROM tc WHERE t BETWEEN '12:00' AND '24:00' ORDER BY id;
SELECT id FROM tc WHERE z = '13:45+00' ORDER BY id;
SELECT min(t), max(t), min(z), max(z) FROM tc;
SELECT DISTINCT z = '13:45+00' AS same FROM tc WHERE id <= 2 ORDER BY 1;
CREATE INDEX tc_z ON tc (z);
SELECT id FROM tc WHERE z > '13:45+00' ORDER BY z;
DROP TABLE tc;
CREATE TABLE pt (t time PRIMARY KEY);
CREATE TABLE ct (t time REFERENCES pt);
INSERT INTO pt VALUES ('13:45');
INSERT INTO ct VALUES ('1:45 PM');
INSERT INTO ct VALUES ('13:46');
DROP TABLE ct, pt;
