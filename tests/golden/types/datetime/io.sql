-- date input in many forms; output in the session's DateStyle (Postgres, MDY)
SELECT '2024-02-29'::date, '1999-01-08'::date, 'January 8, 1999'::date, '1/8/1999'::date, '1999-Jan-08'::date, '08-Jan-1999'::date, '19990108'::date, '990108'::date;
SELECT '1999.008'::date, 'J2451187'::date, 'Jan 8 99 BC'::date, '0001-01-01'::date, '0001-12-31 BC'::date, '4714-11-24 BC'::date, '5874897-12-31'::date;
SELECT 'infinity'::date, '-infinity'::date, 'epoch'::date, ' 2024-01-02 '::date, pg_typeof('2024-01-01'::date);
-- dates out of range or malformed
SELECT '4714-11-23 BC'::date;
SELECT '5874898-01-01'::date;
SELECT '2023-02-29'::date;
SELECT '1999-13-01'::date;
SELECT '18/1/1999'::date;
SELECT ''::date;
SELECT 'garbage'::date;
SELECT '2024-01-01 junk'::date;
-- timestamp without time zone
SELECT '2024-02-29 13:45:01.123456'::timestamp, '1999-01-08 04:05:06'::timestamp, 'Jan 8 1999 4:05:06 PM'::timestamp, '1999-01-08T04:05:06'::timestamp;
SELECT '1999-01-08 04:05:06.1234567'::timestamp, '1999-01-08 24:00:00'::timestamp, '1999-01-08 04:05:06+02'::timestamp, '1999-01-08 04:05'::timestamp, '1999-01-08'::timestamp;
SELECT 'infinity'::timestamp, '-infinity'::timestamp, 'epoch'::timestamp, '4714-11-24 00:00:00 BC'::timestamp, '294276-12-31 23:59:59.999999'::timestamp, pg_typeof('2024-01-01'::timestamp);
SELECT '294277-01-01 00:00:00'::timestamp;
SELECT '4714-11-23 23:59:59 BC'::timestamp;
SELECT '1999-01-08 25:00:00'::timestamp;
SELECT '1999-01-08 04:60:00'::timestamp;
SELECT '1999-01-08 04:05:06 garbage'::timestamp;
-- timestamp with time zone, shown in America/Los_Angeles
SELECT '2024-07-01 12:00:00+00'::timestamptz, '2024-01-01 12:00:00 UTC'::timestamptz, '2024-07-01 12:00:00-05:30'::timestamptz, '2024-07-01 12:00:00 Europe/Berlin'::timestamptz;
SELECT '2024-07-01 12:00:00 EST'::timestamptz, '2024-07-01 12:00:00 PDT'::timestamptz, '2024-07-01 12:00:00 z'::timestamptz, '2024-07-01 12:00:00 +0930'::timestamptz;
-- the daylight-saving gap and overlap, and local mean time before 1883
SELECT '2024-03-10 02:30:00'::timestamptz, '2024-11-03 01:30:00'::timestamptz, '1883-11-18 12:00:00'::timestamptz, '1850-01-01 00:00:00'::timestamptz;
SELECT 'infinity'::timestamptz, '-infinity'::timestamptz, 'epoch'::timestamptz, '294276-12-31 23:59:59.999999+00'::timestamptz, pg_typeof('2024-01-01'::timestamptz);
SELECT '2024-07-01 12:00 Mars/Olympus'::timestamptz;
SELECT '2024-07-01 12:00 XYZ'::timestamptz;
SELECT '2024-07-01 12:00+25'::timestamptz;
-- other DateStyle and TimeZone settings
SET DateStyle = ISO, YMD;
SELECT '2024-02-29'::date, '24-02-29'::date, '2024-02-29 13:45:01.5'::timestamp, '2024-07-01 12:00:00+00'::timestamptz, '0044-03-15 BC'::date;
SET DateStyle = SQL, DMY;
SELECT '29/02/2024'::date, '1/2/2024'::date, '2024-02-29 13:45:01.5'::timestamp, '2024-07-01 12:00:00+00'::timestamptz;
SET DateStyle = German;
SELECT '29.02.2024'::date, '2024-02-29 13:45:01.5'::timestamp, '2024-07-01 12:00:00+00'::timestamptz;
SET DateStyle = Postgres, DMY;
SELECT '1/2/2024'::date, '2024-02-29 13:45:01.5'::timestamp;
SET TimeZone = 'Asia/Kolkata';
SELECT '2024-07-01 12:00:00+00'::timestamptz, '2024-07-01 12:00:00'::timestamptz;
SET TimeZone = 'UTC';
SELECT '2024-07-01 12:00:00 America/New_York'::timestamptz, '1999-01-08 04:05:06'::timestamptz;
SET TimeZone = -8;
SELECT '2024-07-01 12:00:00+00'::timestamptz;
SET TimeZone = '<+0330>-03:30';
SELECT '2024-07-01 12:00:00+00'::timestamptz;
RESET DateStyle;
RESET TimeZone;
-- columns: storage, ORDER BY, DISTINCT, GROUP BY, keys
CREATE TABLE dt (id int PRIMARY KEY, d date, ts timestamp, tz timestamptz);
INSERT INTO dt VALUES
  (1, '2024-02-29', '2024-02-29 13:45:01.123456', '2024-07-01 12:00:00+00'),
  (2, '1999-01-08', '1999-01-08 04:05:06', '1999-01-08 04:05:06 EST'),
  (3, 'infinity', 'infinity', 'infinity'),
  (4, '-infinity', '-infinity', '-infinity'),
  (5, '0044-03-15 BC', '0044-03-15 12:00:00 BC', '0044-03-15 12:00:00+00 BC'),
  (6, NULL, NULL, NULL),
  (7, '2024-02-29', '2024-02-29 13:45:01.123457', '2024-07-01 05:00:00-07');
SELECT * FROM dt ORDER BY id;
SELECT id, d FROM dt ORDER BY d, id;
SELECT id, ts FROM dt ORDER BY ts DESC NULLS LAST, id;
SELECT id, tz FROM dt ORDER BY tz NULLS FIRST, id;
SELECT DISTINCT d FROM dt ORDER BY d;
SELECT tz, count(*) FROM dt GROUP BY tz ORDER BY tz;
SELECT count(DISTINCT ts) FROM dt;
CREATE TABLE ud (d date PRIMARY KEY);
INSERT INTO ud VALUES ('2024-02-29'), ('Feb 29 2024');
CREATE TABLE utz (tz timestamptz UNIQUE);
INSERT INTO utz VALUES ('2024-07-01 12:00:00+00');
INSERT INTO utz VALUES ('2024-07-01 05:00:00-07');
INSERT INTO utz VALUES ('2024-07-01 12:00:00.000001+00');
CREATE INDEX dt_ts ON dt (ts);
SELECT id, ts FROM dt ORDER BY ts, id;
-- the same stored instants in another zone and style
SET TimeZone = 'UTC';
SET DateStyle = ISO;
SELECT * FROM dt ORDER BY id;
RESET TimeZone;
RESET DateStyle;
-- COPY in text form
COPY dt TO stdout;
CREATE TABLE dt2 (id int, d date, ts timestamp, tz timestamptz);
COPY dt2 FROM stdin;
1	2024-02-29	2024-02-29 13:45:01.5	2024-07-01 12:00:00+00
2	Jan 8 1999	1999-01-08 04:05:06	1999-01-08 04:05:06 Europe/Paris
3	infinity	-infinity	epoch
4	\N	\N	\N
\.
SELECT * FROM dt2 ORDER BY id;
COPY dt2 FROM stdin;
5	2024-02-30	2024-01-01	2024-01-01
\.
SET DateStyle = ISO, DMY;
COPY dt2 TO stdout;
RESET DateStyle;
DROP TABLE dt, dt2, ud, utz;
