-- timestamp and date with intervals: months first, then days, then time
SELECT '2024-01-31 10:00'::timestamp + '1 mon'::interval, '2024-02-29'::timestamp + '1 year'::interval, '2024-03-31'::timestamp - '1 mon'::interval, '2024-01-01'::timestamp + '1 mon 1 day 01:00'::interval;
SELECT '2024-01-01'::date + '1 day 02:00'::interval, '2024-01-01'::date - '1 mon'::interval, '1 hour'::interval + '2024-01-01'::date, '1 day'::interval + '2024-01-01 00:00'::timestamp;
SELECT 'infinity'::timestamp + '1 day'::interval, '2024-01-01'::timestamp + 'infinity'::interval, '-infinity'::timestamp - '1 day'::interval;
SELECT 'infinity'::timestamp + '-infinity'::interval;
SELECT '294276-12-31'::timestamp + '1 day'::interval;
SELECT '2024-01-01'::timestamp + '-178000000 years'::interval;
-- timestamptz arithmetic follows the session time zone across daylight-saving changes
SELECT '2024-03-09 12:00:00'::timestamptz + '1 day'::interval, '2024-03-09 12:00:00'::timestamptz + '24 hours'::interval, '2024-11-02 12:00'::timestamptz + '1 day'::interval, '2024-03-10 01:30'::timestamptz + '1 hour'::interval;
SELECT '2024-01-31 12:00+00'::timestamptz + '1 mon'::interval, '2024-07-01 12:00+00'::timestamptz - '6 mons'::interval;
SET TimeZone = 'UTC';
SELECT '2024-03-09 12:00:00'::timestamptz + '1 day'::interval;
RESET TimeZone;
-- differences
SELECT '2024-03-01'::timestamp - '2024-02-28'::timestamp, '2024-03-01 12:00'::timestamp - '2023-01-01'::timestamp, '2024-03-11 00:00'::timestamptz - '2024-03-10 00:00'::timestamptz, '2024-01-01'::timestamp - '2024-01-01 00:00:00.5'::timestamp;
SELECT 'infinity'::timestamp - '2024-01-01'::timestamp, '2024-01-01'::timestamptz - '-infinity'::timestamptz;
SELECT 'infinity'::timestamp - 'infinity'::timestamp;
SELECT '294276-01-01'::timestamp - '4714-11-24 BC'::timestamp;
-- interval arithmetic
SELECT '1 day'::interval + '2 hours'::interval, '1 mon'::interval - '1 day'::interval, -'1 year 2 days 03:00'::interval, '1 day 12:00'::interval * 1.5, '1 mon'::interval / 3, 2 * '1 mon 1 day'::interval;
SELECT '1 mon'::interval * 0.5, '1 year'::interval / 7, '1 day'::interval * 1e-6, '10 days'::interval / 0.5, 'infinity'::interval * 2, 'infinity'::interval * -1, '1 day'::interval * 'infinity'::float8;
SELECT '1 day'::interval / 0;
SELECT 'infinity'::interval * 0;
SELECT 'infinity'::interval + '-infinity'::interval;
SELECT '178000000 years'::interval + '1000000 years'::interval;
SELECT -'-2147483648 days'::interval;
-- justify and age
SELECT justify_hours('1 day 50:00'::interval), justify_days('1 year 65 days'::interval), justify_interval('1 mon -1 hour'::interval), justify_interval('-1 mon 31 days'::interval), justify_hours('-27 hours'::interval);
SELECT age('2024-03-31'::timestamp, '2024-02-29'::timestamp), age('2024-01-01'::timestamp, '2024-03-31 12:00'::timestamp), age('2024-03-10 12:00'::timestamptz, '2024-03-09 12:00'::timestamptz), age('2000-02-29'::timestamp, '1999-12-31 23:59:59.5'::timestamp);
SELECT age('infinity'::timestamp, '2024-01-01'::timestamp), age('2024-01-01'::timestamptz, 'infinity'::timestamptz);
SELECT age('infinity'::timestamp, 'infinity'::timestamp);
-- constructors
SELECT make_date(2024, 2, 29), make_date(-44, 3, 15), make_timestamp(2024, 2, 29, 13, 45, 1.5), make_timestamptz(2024, 7, 1, 12, 0, 0), make_timestamptz(2024, 7, 1, 12, 0, 0, 'Europe/Berlin'), make_timestamptz(2024, 7, 1, 12, 0, 0, '+05:30');
SELECT make_interval(1, 2, 3, 4, 5, 6, 7.5), make_interval(), make_interval(years => 2), make_interval(secs => 1.25, days => 3);
SELECT make_date(2023, 2, 29);
SELECT make_date(0, 1, 1);
SELECT make_timestamp(2024, 1, 1, 24, 0, 1);
SELECT make_interval(years => 178956971);
SELECT to_timestamp(0), to_timestamp(1719835200.5), to_timestamp(-1e9), to_timestamp('infinity'), to_timestamp('-infinity');
SELECT to_timestamp('NaN');
SELECT to_timestamp(1e20);
-- columns
CREATE TABLE ar (id int, ts timestamp, tz timestamptz, d date, iv interval);
INSERT INTO ar VALUES (1, '2024-01-31 10:00', '2024-03-09 12:00', '2024-02-29', '1 mon'), (2, '2024-12-31 23:59:59.999999', '2024-11-02 12:00', '2024-12-31', '-1 day 01:00'), (3, 'infinity', 'infinity', 'infinity', '1 day');
SELECT id, ts + iv, tz + iv, d + iv, d - iv FROM ar ORDER BY id;
SELECT id FROM ar WHERE ts + iv > '2024-03-01'::timestamp ORDER BY id;
DROP TABLE ar;
