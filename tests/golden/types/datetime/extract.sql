-- extract returns numeric, date_part float8
SELECT extract(year FROM '2024-02-29 13:45:01.123456'::timestamp), extract(month FROM '2024-02-29'::timestamp), extract(day FROM '2024-02-29'::timestamp), extract(hour FROM '2024-02-29 13:45'::timestamp), extract(minute FROM '2024-02-29 13:45'::timestamp), extract(second FROM '2024-02-29 13:45:01.123456'::timestamp);
SELECT extract(microseconds FROM '2024-02-29 13:45:01.123456'::timestamp), extract(milliseconds FROM '2024-02-29 13:45:01.123456'::timestamp), extract(epoch FROM '2024-02-29 13:45:01.123456'::timestamp), extract(julian FROM '2024-02-29 13:45:01.123456'::timestamp);
SELECT extract(dow FROM '2024-03-03'::timestamp), extract(isodow FROM '2024-03-03'::timestamp), extract(doy FROM '2024-12-31'::timestamp), extract(week FROM '2024-12-30'::timestamp), extract(isoyear FROM '2024-12-30'::timestamp), extract(week FROM '2021-01-01'::timestamp), extract(isoyear FROM '2021-01-01'::timestamp);
SELECT extract(quarter FROM '2024-08-01'::timestamp), extract(decade FROM '2024-01-01'::timestamp), extract(century FROM '2000-01-01'::timestamp), extract(century FROM '2001-01-01'::timestamp), extract(millennium FROM '2000-12-31'::timestamp), extract(millennium FROM '2001-01-01'::timestamp);
SELECT extract(year FROM '0044-03-15 BC'::timestamp), extract(decade FROM '0044-03-15 BC'::timestamp), extract(century FROM '0044-03-15 BC'::timestamp), extract(millennium FROM '0044-03-15 BC'::timestamp), extract(epoch FROM '0044-03-15 BC'::timestamp);
SELECT extract(year FROM 'infinity'::timestamp), extract(epoch FROM '-infinity'::timestamp), extract(month FROM 'infinity'::timestamp), extract(epoch FROM 'infinity'::timestamptz);
SELECT extract(timezone FROM '2024-02-29'::timestamp);
SELECT extract(foo FROM '2024-02-29'::timestamp);
-- timestamptz: fields in the session time zone
SELECT extract(hour FROM '2024-07-01 12:00+00'::timestamptz), extract(timezone FROM '2024-07-01 12:00+00'::timestamptz), extract(timezone_hour FROM '2024-01-01 12:00+00'::timestamptz), extract(timezone_minute FROM '2024-01-01 12:00+00'::timestamptz), extract(epoch FROM '2024-07-01 12:00+00'::timestamptz), extract(day FROM '2024-07-01 02:00+00'::timestamptz);
SET TimeZone = 'Asia/Kolkata';
SELECT extract(hour FROM '2024-07-01 12:00+00'::timestamptz), extract(minute FROM '2024-07-01 12:00+00'::timestamptz), extract(timezone FROM '2024-07-01 12:00+00'::timestamptz), extract(timezone_minute FROM '2024-07-01 12:00+00'::timestamptz);
RESET TimeZone;
-- date
SELECT extract(year FROM '2024-02-29'::date), extract(doy FROM '2024-02-29'::date), extract(epoch FROM '2024-02-29'::date), extract(dow FROM '2024-02-29'::date), extract(julian FROM '2024-02-29'::date), extract(century FROM '0001-01-01 BC'::date), extract(epoch FROM 'infinity'::date);
SELECT extract(hour FROM '2024-02-29'::date);
SELECT extract(timezone FROM '2024-02-29'::date);
-- interval
SELECT extract(year FROM '2 years 14 mons 40 days 25:59:59.5'::interval), extract(month FROM '2 years 14 mons'::interval), extract(day FROM '40 days'::interval), extract(hour FROM '25:59:59.5'::interval), extract(minute FROM '25:59:59.5'::interval), extract(second FROM '25:59:59.5'::interval);
SELECT extract(epoch FROM '1 year 1 mon 1 day 01:00:00.5'::interval), extract(epoch FROM '-1 day'::interval), extract(quarter FROM '7 mons'::interval), extract(decade FROM '-25 years'::interval), extract(century FROM '250 years'::interval), extract(millennium FROM '2500 years'::interval), extract(microseconds FROM '1.5 sec'::interval);
SELECT extract(epoch FROM 'infinity'::interval), extract(year FROM '-infinity'::interval), extract(hour FROM 'infinity'::interval);
SELECT extract(dow FROM '1 day'::interval);
-- date_part gives float8
SELECT date_part('year', '2024-02-29 13:45:01.5'::timestamp), date_part('second', '2024-02-29 13:45:01.5'::timestamp), date_part('epoch', '2024-02-29 13:45:01.123456'::timestamp), date_part('epoch', '2024-07-01 12:00+00'::timestamptz), date_part('day', '40 days 1 hour'::interval), date_part('epoch', '1.5 sec'::interval), date_part('dow', '2024-02-29'::date), pg_typeof(date_part('year', '2024-01-01'::date));
SELECT date_part('year', 'infinity'::timestamp), date_part('hour', '-infinity'::timestamptz), date_part('epoch', 'infinity'::interval);
SELECT date_part('timezone', '2024-01-01 12:00+00'::timestamptz), date_part('isoyear', '2021-01-01'::date);
