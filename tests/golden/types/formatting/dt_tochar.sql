-- to_char(timestamp) and to_char(timestamptz): every template pattern, upper and lower case
SET TimeZone = 'America/New_York';
CREATE TABLE fmt_ts (id int PRIMARY KEY, ts timestamp, tstz timestamptz);
INSERT INTO fmt_ts VALUES (1, '2024-08-05 03:04:05.012345', '2024-08-05 03:04:05.012345-04');
INSERT INTO fmt_ts VALUES (2, '1999-12-31 23:59:59.999999', '1999-12-31 23:59:59.999999-05');
INSERT INTO fmt_ts VALUES (3, '2000-01-01 00:00:00', '2000-01-01 00:00:00+00');
INSERT INTO fmt_ts VALUES (4, '0044-03-15 12:00:00 BC', '0044-03-15 12:00:00+00 BC');
INSERT INTO fmt_ts VALUES (5, '2021-01-03 12:30:00.5', '2021-01-03 12:30:00.5+05:30');
INSERT INTO fmt_ts VALUES (6, '12345-02-28 13:00:00.000001', '12345-02-28 13:00:00.000001+00');
INSERT INTO fmt_ts VALUES (7, '0001-01-01 00:00:00', '0001-01-01 00:00:00+00');
INSERT INTO fmt_ts VALUES (8, '0001-12-31 23:59:59 BC', '0001-12-31 23:59:59+00 BC');
INSERT INTO fmt_ts VALUES (9, 'infinity', '-infinity');
INSERT INTO fmt_ts VALUES (10, NULL, NULL);
SELECT id, to_char(ts, 'HH HH12 HH24 MI SS SSSS SSSSS') FROM fmt_ts ORDER BY id;
SELECT id, to_char(ts, 'MS US FF1 FF2 FF3 FF4 FF5 FF6') FROM fmt_ts ORDER BY id;
SELECT id, to_char(ts, 'AM PM A.M. P.M. am pm a.m. p.m.') FROM fmt_ts ORDER BY id;
SELECT id, to_char(ts, 'Y,YYY YYYY YYY YY Y') FROM fmt_ts ORDER BY id;
SELECT id, to_char(ts, 'IYYY IYY IY I IW IDDD ID') FROM fmt_ts ORDER BY id;
SELECT id, to_char(ts, 'BC AD B.C. A.D. bc ad b.c. a.d.') FROM fmt_ts ORDER BY id;
SELECT id, to_char(ts, 'MONTH|Month|month|MON|Mon|mon|MM|RM|rm|') FROM fmt_ts ORDER BY id;
SELECT id, to_char(ts, 'DAY|Day|day|DY|Dy|dy|DDD|DD|D|') FROM fmt_ts ORDER BY id;
SELECT id, to_char(ts, 'WW W CC J Q') FROM fmt_ts ORDER BY id;
SELECT id, to_char(ts, 'TZ|tz|TZH|TZM|OF|') FROM fmt_ts ORDER BY id;
SELECT id, to_char(tstz, 'TZ|tz|TZH|TZM|OF|TZH:TZM|') FROM fmt_ts ORDER BY id;
SELECT id, to_char(tstz, 'YYYY-MM-DD HH24:MI:SS.US Dy Mon AD AM') FROM fmt_ts ORDER BY id;
SELECT id, to_char(tstz, 'IYYY-IW-ID DDD J Q CC WW W') FROM fmt_ts ORDER BY id;
SELECT id, to_char(ts, 'hh hh12 hh24 mi ss ssss sssss ms us ff1 ff2 ff3 ff4 ff5 ff6') FROM fmt_ts ORDER BY id;
SELECT id, to_char(ts, 'y,yyy yyyy yyy yy y iyyy iyy iy i iw iddd id') FROM fmt_ts ORDER BY id;
SELECT id, to_char(ts, 'ddd dd d ww w cc j q mm') FROM fmt_ts ORDER BY id;
SELECT id, to_char(tstz, 'tzh tzm of') FROM fmt_ts ORDER BY id;
-- the session zone decides the fields and the zone patterns of a timestamptz
SET TimeZone = 'UTC';
SELECT id, to_char(tstz, 'YYYY-MM-DD HH24:MI:SS TZ tz OF TZH:TZM') FROM fmt_ts ORDER BY id;
SET TimeZone = 'Asia/Kolkata';
SELECT id, to_char(tstz, 'YYYY-MM-DD HH24:MI:SS TZ tz OF TZH:TZM') FROM fmt_ts ORDER BY id;
SET TimeZone = 'America/St_Johns';
SELECT id, to_char(tstz, 'YYYY-MM-DD HH24:MI:SS TZ tz OF TZH:TZM FMOF') FROM fmt_ts ORDER BY id;
SET TimeZone = 'Asia/Kathmandu';
SELECT id, to_char(tstz, 'YYYY-MM-DD HH24:MI:SS TZ tz OF TZH:TZM') FROM fmt_ts ORDER BY id;
SET TimeZone = 'Etc/GMT+12';
SELECT id, to_char(tstz, 'YYYY-MM-DD HH24:MI:SS TZ tz OF TZH:TZM FMOF') FROM fmt_ts ORDER BY id;
SET TimeZone = 'Pacific/Kiritimati';
SELECT id, to_char(tstz, 'YYYY-MM-DD HH24:MI:SS TZ tz OF TZH:TZM') FROM fmt_ts ORDER BY id;
SET TimeZone = 'America/New_York';
-- daylight saving time on both sides of a change
SELECT to_char('2024-03-10 01:59:59-05'::timestamptz, 'HH24:MI TZ OF'), to_char('2024-03-10 03:00:00-04'::timestamptz, 'HH24:MI TZ OF'), to_char('2024-11-03 01:30:00-04'::timestamptz, 'HH24:MI TZ OF'), to_char('2024-11-03 01:30:00-05'::timestamptz, 'HH24:MI TZ OF');
-- ISO year and week at year boundaries
SELECT to_char('2018-12-31'::timestamp, 'YYYY IYYY IW ID IDDD WW DDD'), to_char('2021-01-01'::timestamp, 'YYYY IYYY IW ID IDDD WW DDD'), to_char('2020-12-31'::timestamp, 'YYYY IYYY IW ID IDDD WW DDD'), to_char('2016-01-03'::timestamp, 'YYYY IYYY IW ID IDDD WW DDD'), to_char('2015-12-28'::timestamp, 'YYYY IYYY IW ID IDDD WW DDD');
-- the days of one week, and the hours of the 12-hour clock
SELECT to_char('2024-08-04'::timestamp, 'D ID Dy'), to_char('2024-08-05'::timestamp, 'D ID Dy'), to_char('2024-08-06'::timestamp, 'D ID Dy'), to_char('2024-08-07'::timestamp, 'D ID Dy'), to_char('2024-08-08'::timestamp, 'D ID Dy'), to_char('2024-08-09'::timestamp, 'D ID Dy'), to_char('2024-08-10'::timestamp, 'D ID Dy');
SELECT to_char('2024-08-05 00:00'::timestamp, 'HH HH12 HH24 AM'), to_char('2024-08-05 11:59'::timestamp, 'HH HH12 HH24 AM'), to_char('2024-08-05 12:00'::timestamp, 'HH HH12 HH24 AM'), to_char('2024-08-05 13:00'::timestamp, 'HH HH12 HH24 AM'), to_char('2024-08-05 23:59'::timestamp, 'HH HH12 HH24 AM');
-- a date argument, and the month and quarter of every month
SELECT to_char(DATE '2024-08-05', 'YYYY-MM-DD HH24:MI:SS TZ'), to_char(DATE '2024-02-29', 'Day, DDth Month YYYY');
SELECT to_char('2024-01-31'::timestamp, 'Q RM W WW'), to_char('2024-04-01'::timestamp, 'Q RM W WW'), to_char('2024-07-08'::timestamp, 'Q RM W WW'), to_char('2024-10-29'::timestamp, 'Q RM W WW'), to_char('2024-12-31'::timestamp, 'Q RM W WW');
DROP TABLE fmt_ts;
