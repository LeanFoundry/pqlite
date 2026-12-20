-- date_trunc on timestamp
SELECT date_trunc('year', '2024-08-15 13:45:01.123456'::timestamp), date_trunc('quarter', '2024-08-15 13:45'::timestamp), date_trunc('month', '2024-08-15 13:45'::timestamp), date_trunc('week', '2024-08-15 13:45'::timestamp), date_trunc('day', '2024-08-15 13:45'::timestamp);
SELECT date_trunc('hour', '2024-08-15 13:45:01.5'::timestamp), date_trunc('minute', '2024-08-15 13:45:01.5'::timestamp), date_trunc('second', '2024-08-15 13:45:01.5'::timestamp), date_trunc('milliseconds', '2024-08-15 13:45:01.123456'::timestamp), date_trunc('microseconds', '2024-08-15 13:45:01.123456'::timestamp);
SELECT date_trunc('decade', '2024-08-15'::timestamp), date_trunc('century', '2024-08-15'::timestamp), date_trunc('millennium', '2024-08-15'::timestamp), date_trunc('century', '0044-03-15 BC'::timestamp), date_trunc('decade', '0044-03-15 BC'::timestamp), date_trunc('YEAR', 'infinity'::timestamp);
SELECT date_trunc('timezone', '2024-08-15'::timestamp);
SELECT date_trunc('fortnight', '2024-08-15'::timestamp);
-- date_trunc on timestamptz: in the session zone, or in a named zone
SELECT date_trunc('day', '2024-03-10 12:00'::timestamptz), date_trunc('day', '2024-11-03 12:00'::timestamptz), date_trunc('hour', '2024-11-03 01:30 PST'::timestamptz), date_trunc('month', '2024-07-01 02:00+00'::timestamptz), date_trunc('week', '2024-07-01 12:00+00'::timestamptz);
SELECT date_trunc('day', '2024-07-01 02:00+00'::timestamptz, 'Asia/Tokyo'), date_trunc('month', '2024-07-01 02:00+00'::timestamptz, 'UTC'), date_trunc('day', '2024-03-31 12:00+00'::timestamptz, 'Europe/London'), date_trunc('hour', 'infinity'::timestamptz, 'UTC');
SELECT date_trunc('day', '2024-07-01'::timestamptz, 'Mars/Olympus');
-- date_trunc on interval
SELECT date_trunc('year', '3 years 14 mons 40 days 25:59:59.5'::interval), date_trunc('month', '3 years 14 mons 40 days'::interval), date_trunc('day', '40 days 25:00'::interval), date_trunc('hour', '25:59:59.5'::interval), date_trunc('minute', '-25:59:59.5'::interval), date_trunc('second', '1.5 sec'::interval), date_trunc('decade', '25 years'::interval), date_trunc('hour', 'infinity'::interval);
SELECT date_trunc('week', '15 days'::interval);
-- date_bin
SELECT date_bin('15 minutes', '2024-08-15 13:47:11'::timestamp, '2024-01-01'::timestamp), date_bin('1 hour', '2024-08-15 13:47'::timestamp, '2024-01-01 00:30'::timestamp), date_bin('1 day', '2024-08-15 13:47'::timestamp, '2030-01-01'::timestamp), date_bin('10 seconds', '1999-12-31 23:59:59.5'::timestamp, '2000-01-01'::timestamp);
SELECT date_bin('1 day', '2024-07-01 02:00+00'::timestamptz, '2024-01-01 00:00+00'::timestamptz), date_bin('6 hours', '2024-03-10 12:00'::timestamptz, '2001-01-01'::timestamptz);
SELECT date_bin('1 mon', '2024-08-15'::timestamp, '2024-01-01'::timestamp);
SELECT date_bin('0 days', '2024-08-15'::timestamp, '2024-01-01'::timestamp);
SELECT date_bin('-1 hour', '2024-08-15'::timestamp, '2024-01-01'::timestamp);
SELECT date_bin('1 hour', 'infinity'::timestamp, '2024-01-01'::timestamp);
-- AT TIME ZONE and timezone()
SELECT '2024-07-01 12:00'::timestamp AT TIME ZONE 'UTC', '2024-07-01 12:00'::timestamp AT TIME ZONE 'Asia/Tokyo', '2024-07-01 12:00+00'::timestamptz AT TIME ZONE 'Asia/Tokyo', '2024-07-01 12:00+00'::timestamptz AT TIME ZONE 'EST';
SELECT '2024-03-10 02:30'::timestamp AT TIME ZONE 'America/New_York', '2024-11-03 01:30'::timestamp AT TIME ZONE 'America/New_York', '2024-07-01 12:00'::timestamp AT TIME ZONE '+05', '2024-07-01 12:00'::timestamp AT TIME ZONE '<+0330>-03:30';
SELECT '2024-07-01 12:00'::timestamp AT TIME ZONE INTERVAL '05:30', '2024-07-01 12:00+00'::timestamptz AT TIME ZONE INTERVAL '-08:00', timezone('UTC', '2024-07-01 12:00'::timestamp), timezone(INTERVAL '1 hour', '2024-07-01 12:00+00'::timestamptz);
SELECT 'infinity'::timestamp AT TIME ZONE 'UTC', '-infinity'::timestamptz AT TIME ZONE 'UTC';
SELECT '2024-07-01 12:00'::timestamp AT TIME ZONE 'Mars/Olympus';
SELECT '2024-07-01 12:00'::timestamp AT TIME ZONE INTERVAL '1 day';
SELECT '2024-07-01 12:00'::timestamp AT LOCAL, '2024-07-01 12:00+00'::timestamptz AT LOCAL;
SET TimeZone = 'Asia/Kolkata';
SELECT '2024-07-01 12:00'::timestamp AT LOCAL, '2024-07-01 12:00+00'::timestamptz AT LOCAL, pg_typeof('2024-07-01 12:00+00'::timestamptz AT LOCAL);
RESET TimeZone;
-- over columns
CREATE TABLE tz (id int, ts timestamp, tz timestamptz);
INSERT INTO tz VALUES (1, '2024-03-10 01:59:59', '2024-03-10 09:59:59+00'), (2, '2024-03-10 03:00', '2024-03-10 10:00+00'), (3, '2024-11-03 01:30', '2024-11-03 08:30+00'), (4, '2024-11-03 01:30', '2024-11-03 09:30+00');
SELECT id, date_trunc('hour', tz), tz AT TIME ZONE 'UTC', ts AT TIME ZONE 'America/Los_Angeles', date_bin('30 minutes', ts, '2024-01-01') FROM tz ORDER BY id;
SELECT date_trunc('day', tz) AS d, count(*) FROM tz GROUP BY 1 ORDER BY 1;
DROP TABLE tz;
