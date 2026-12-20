-- dynamic abbreviations: the offset depends on the date
SET DateStyle = 'ISO, MDY';
SET TimeZone = 'UTC';
SELECT '2010-07-01 12:00 MSK'::timestamptz, '2012-07-01 12:00 MSK'::timestamptz, '2015-07-01 12:00 MSK'::timestamptz, '1990-07-01 12:00 MSK'::timestamptz;
SELECT '2010-01-01 12:00 VET'::timestamptz, '2017-01-01 12:00 VET'::timestamptz, '2024-01-01 12:00 YAKT'::timestamptz, '2010-01-01 12:00 MSD'::timestamptz;
SELECT '2024-07-01 12:00 msk'::timestamptz, '12:00 MSK'::timetz;
SELECT '2024-07-01 12:00 MSK'::timestamp;
-- abbreviations the session zone defines come first
SET TimeZone = 'Europe/London';
SELECT '2024-07-01 12:00 BST'::timestamptz, '2024-01-01 12:00 GMT'::timestamptz, '1850-01-01 12:00 LMT'::timestamptz;
SET TimeZone = 'Asia/Kolkata';
SELECT '2024-07-01 12:00 IST'::timestamptz, '1940-07-01 12:00 IST'::timestamptz, '1940-07-01 12:00 +0630'::timestamptz;
SET TimeZone = 'America/New_York';
SELECT '1850-01-01 12:00 LMT'::timestamptz, '2024-07-01 12:00 EST'::timestamptz, '2024-01-01 12:00 EDT'::timestamptz;
SET TimeZone = 'UTC';
SELECT '1850-01-01 12:00 LMT'::timestamptz;
-- abbreviation sets
SET timezone_abbreviations = 'Australia';
SELECT '2024-07-01 12:00 EST'::timestamptz, '2024-07-01 12:00 CST'::timestamptz, '2024-07-01 12:00 SAT'::timestamptz, '2024-07-01 12:00 AEST'::timestamptz;
SET timezone_abbreviations = 'India';
SELECT '2024-07-01 12:00 IST'::timestamptz, '2024-07-01 12:00 EST'::timestamptz;
RESET timezone_abbreviations;
SELECT '2024-07-01 12:00 IST'::timestamptz, '2024-07-01 12:00 EST'::timestamptz, '2024-07-01 12:00 CST'::timestamptz;
SELECT '2024-07-01 12:00 XYZ'::timestamptz;
-- output abbreviations in the Postgres style
SET DateStyle = 'Postgres, MDY';
SET TimeZone = 'Europe/Moscow';
SELECT '2010-07-01 12:00+00'::timestamptz, '2012-07-01 12:00+00'::timestamptz, '2015-07-01 12:00+00'::timestamptz;
SET TimeZone = 'Asia/Jakarta';
SELECT '1940-07-01 12:00+00'::timestamptz, '1943-07-01 12:00+00'::timestamptz, '2024-07-01 12:00+00'::timestamptz;
-- POSIX zone specifications
SET TimeZone = 'EST5EDT';
SELECT '2024-01-01 12:00+00'::timestamptz, '2024-07-01 12:00+00'::timestamptz;
SET TimeZone = 'XXX3YYY,M3.2.0,M11.1.0';
SHOW TimeZone;
SELECT '2024-01-01 12:00+00'::timestamptz, '2024-07-01 12:00+00'::timestamptz, '2024-03-10 01:59:59+00'::timestamptz, '2024-03-10 05:00:00+00'::timestamptz;
SELECT '2024-03-10 02:30'::timestamptz, '2024-11-03 01:30'::timestamptz, '2024-07-01 12:00'::timestamp AT TIME ZONE 'XXX3YYY,M3.2.0,M11.1.0';
SET TimeZone = 'ABC-5:30';
SELECT '2024-07-01 12:00+00'::timestamptz, '2024-07-01 12:00'::timestamptz;
SET TimeZone = '<+0330>-3:30<+0430>,J79/24,J263/24';
SELECT '2024-01-01 12:00+00'::timestamptz, '2024-07-01 12:00+00'::timestamptz;
SET TimeZone = 'XXX3YYY,M3.2.0,M14.1.0';
SET TimeZone = 'UTC';
SELECT '2024-07-01 12:00'::timestamp AT TIME ZONE 'PST8PDT', '2024-07-01 12:00'::timestamp AT TIME ZONE 'AAA-2BBB,M3.5.0,M10.5.0/3', '2024-01-01 12:00+00'::timestamptz AT TIME ZONE 'AAA-2BBB,M3.5.0,M10.5.0/3';
SELECT date_trunc('day', '2024-03-31 12:00+00'::timestamptz, 'AAA-2BBB,M3.5.0,M10.5.0/3'), '2024-03-30 12:00+00'::timestamptz + '1 day'::interval;
-- fixed offsets as zones
SET TimeZone = '+5';
SHOW TimeZone;
SELECT '2024-07-01 12:00+00'::timestamptz;
SET TimeZone = -3.5;
SHOW TimeZone;
SELECT '2024-07-01 12:00+00'::timestamptz;
SET TIME ZONE INTERVAL '+02:30' HOUR TO MINUTE;
SHOW TimeZone;
SELECT '2024-07-01 12:00+00'::timestamptz;
SET TimeZone = 'Etc/GMT+3';
SELECT '2024-07-01 12:00+00'::timestamptz;
-- zones far from the present: the POSIX rule past the last transition, LMT before the first
SET TimeZone = 'Europe/Berlin';
SELECT '2200-07-01 12:00+00'::timestamptz, '2200-01-01 12:00+00'::timestamptz, '1850-01-01 12:00+00'::timestamptz, '294276-07-01 12:00+00'::timestamptz;
SELECT '2200-03-30 02:30'::timestamptz, '2200-10-26 02:30'::timestamptz;
SET TimeZone = 'Australia/Lord_Howe';
SELECT '2024-01-01 12:00+00'::timestamptz, '2024-07-01 12:00+00'::timestamptz, '2024-04-07 01:45'::timestamptz;
SET TimeZone = 'Pacific/Chatham';
SELECT '2024-01-01 12:00+00'::timestamptz, '2024-07-01 12:00+00'::timestamptz;
RESET TimeZone;
RESET DateStyle;
