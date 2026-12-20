-- to_char(date/time): FM, TH, th, SP, TM, FX, text, intervals, settings
SET TimeZone = 'America/New_York';
-- FM
SELECT to_char('2024-08-05 03:04:05.012345'::timestamp, 'FMHH|FMHH12|FMHH24|FMMI|FMSS|FMMS|FMUS|FMSSSS|');
SELECT to_char('0044-03-05 03:04:05'::timestamp, 'FMYYYY|FMYYY|FMYY|FMY|FMY,YYY|FMIYYY|FMIYY|FMIY|FMI|');
SELECT to_char('2024-02-05 03:04:05'::timestamp, 'FMMM|FMDD|FMDDD|FMD|FMWW|FMW|FMCC|FMJ|FMQ|FMIW|FMIDDD|FMID|');
SELECT to_char('2024-05-05 03:04:05'::timestamp, 'FMMonth|FMMONTH|FMmonth|FMDay|FMDAY|FMday|FMMon|FMDy|FMRM|FMrm|');
SELECT to_char('2024-05-05 03:04:05'::timestamp, 'Month|MONTH|month|Day|DAY|day|RM|rm|');
SELECT to_char('2024-08-05 03:04:05'::timestamp, 'FMDD FMMM DD MM'), to_char('2024-08-05 03:04:05'::timestamp, 'FMDD MM DD'), to_char('2024-08-05 03:04:05'::timestamp, 'FMFMDD');
SELECT to_char('2024-08-05 03:04:05.5'::timestamp, 'FMFF1|FMFF3|FMFF6|');
-- TH and th
SELECT to_char('2024-01-01'::timestamp, 'DDTH DDth'), to_char('2024-01-02'::timestamp, 'DDTH DDth'), to_char('2024-01-03'::timestamp, 'DDTH DDth'), to_char('2024-01-04'::timestamp, 'DDTH DDth'), to_char('2024-01-11'::timestamp, 'DDTH DDth'), to_char('2024-01-12'::timestamp, 'DDTH DDth'), to_char('2024-01-13'::timestamp, 'DDTH DDth');
SELECT to_char('2024-01-21'::timestamp, 'FMDDTH FMDDth'), to_char('2024-01-22'::timestamp, 'FMDDTH FMDDth'), to_char('2024-01-23'::timestamp, 'FMDDTH FMDDth'), to_char('2024-01-30'::timestamp, 'FMDDTH FMDDth'), to_char('2024-01-31'::timestamp, 'FMDDTH FMDDth');
SELECT to_char('2024-04-20'::timestamp, 'DDDTH DDDth'), to_char('2024-04-21'::timestamp, 'DDDTH DDDth'), to_char('2024-04-22'::timestamp, 'DDDTH DDDth'), to_char('2024-04-23'::timestamp, 'DDDTH DDDth');
SELECT to_char('2024-08-05 13:02:03.011012'::timestamp, 'HHTH HH12th HH24TH MIth SSTH MSth USTH SSSSth');
SELECT to_char('2024-08-05 13:02:03.011012'::timestamp, 'YYYYTH YYYth YYTH Yth Y,YYYTH CCth JTH Qth');
SELECT to_char('2024-08-05 13:02:03.011012'::timestamp, 'MMTH WWth WTH IWth IDTH IDDDth Dth IYYYTH IYYth IYTH Ith');
SELECT to_char('2024-08-05 13:02:03.011012'::timestamp, 'FF1TH FF2th FF3TH FF4th FF5TH FF6th');
SELECT to_char('2024-08-05 13:02:03'::timestamp, 'MonthTH DayTH MonTH AMTH TZTH RMth');
-- SP is accepted and ignored
SELECT to_char('2024-08-05 13:02:03'::timestamp, 'DDSP|DDSPTH|FMDDSP|HH24SP|YYYYSPth|');
-- TM
SELECT to_char('2024-05-05 03:04:05'::timestamp, 'TMMonth|TMMONTH|TMmonth|TMMon|TMMON|TMmon|TMDay|TMDAY|TMday|TMDy|TMDY|TMdy|');
SELECT to_char('2024-09-04 03:04:05'::timestamp, 'TMMonth TMDay TMDD TMYYYY FMTMMonth TMFMDay');
-- FX has no effect on output
SELECT to_char('2024-08-05 13:02:03'::timestamp, 'FXYYYY  MM  DD'), to_char('2024-08-05 13:02:03'::timestamp, 'FX FMDD');
-- text in the template
SELECT to_char('2024-08-05 13:02:03'::timestamp, '"Year:" YYYY "Month:" MM "HH24 DD Day"');
SELECT to_char('2024-08-05 13:02:03'::timestamp, 'YYYY-MM-DD"T"HH24:MI:SS"Z"');
SELECT to_char('2024-08-05 13:02:03'::timestamp, '\"YYYY\" "a \"quoted\" word" \\ MM');
SELECT to_char('2024-08-05 13:02:03'::timestamp, '"unterminated YYYY');
SELECT to_char('2024-08-05 13:02:03'::timestamp, 'YYYY年MM月DD日 "時刻" HH24時');
SELECT to_char('2024-08-05 13:02:03'::timestamp, 'xyz efg kln 123 !@#$%^&*()_+ YYYY');
SELECT to_char('2024-08-05 13:02:03'::timestamp, 'YYYYMMDDHH24MISS'), to_char('2024-08-05 13:02:03'::timestamp, 'yyyymmdd'), to_char('2024-08-05 13:02:03'::timestamp, 'YyYy mM Dd'), to_char('2024-08-05 13:02:03'::timestamp, 'DAy MOnth');
SELECT to_char('2024-08-05 13:02:03'::timestamp, 'YYYY  MM' || E'\t' || 'DD' || E'\n' || 'HH24');
SELECT to_char('2024-08-05 13:02:03'::timestamp, 'YYYY MM DD HH24 MI SS YYYY MM DD HH24 MI SS YYYY MM DD HH24 MI SS YYYY MM DD HH24 MI SS YYYY MM DD HH24 MI SS YYYY MM DD HH24 MI SS YYYY MM DD HH24 MI SS YYYY MM DD HH24 MI SS');
-- NULL, empty template, infinity
SELECT to_char('2024-08-05'::timestamp, '') IS NULL, to_char('2024-08-05'::timestamptz, '') IS NULL, to_char('1 day'::interval, '') IS NULL, to_char(NULL::timestamp, 'YYYY') IS NULL, to_char('2024-08-05'::timestamp, NULL) IS NULL;
SELECT to_char('infinity'::timestamp, 'YYYY') IS NULL, to_char('-infinity'::timestamptz, 'YYYY') IS NULL, to_char('infinity'::interval, 'HH24') IS NULL, to_char('-infinity'::interval, 'HH24') IS NULL;
-- intervals
SELECT to_char('1 year 2 mons 3 days 04:05:06.789012'::interval, 'YYYY MM DD HH HH12 HH24 MI SS MS US SSSS');
SELECT to_char('1 year 2 mons 3 days 04:05:06.789012'::interval, 'Y,YYY YYY YY Y DDD FF1 FF3 FF6 AM PM');
SELECT to_char('-1 year -2 mons -3 days -04:05:06.789012'::interval, 'YYYY MM DD HH HH12 HH24 MI SS MS US SSSS DDD');
SELECT to_char('100000 hours 59 minutes'::interval, 'HH HH12 HH24:MI:SS'), to_char('0'::interval, 'HH HH12 HH24:MI:SS'), to_char('12:00'::interval, 'HH HH12 HH24 AM'), to_char('15 days'::interval, 'DD DDD HH24');
SELECT to_char('3 days 04:05:06'::interval, 'FMDD FMHH24 FMMI FMSS DDth HH24TH'), to_char('30 hours'::interval, '"hours:" HH24 "text"');
SELECT to_char('1 year 2 mons'::interval, 'Q'), to_char('1 year'::interval, 'Q|'), to_char('14 mons'::interval, 'YYYY MM');
SELECT to_char('13:45:10.5'::time, 'HH12:MI:SS.MS AM'), to_char('00:00:00'::time, 'HH HH12 HH24 a.m.');
SELECT to_char('1 day'::interval, 'Month');
SELECT to_char('1 day'::interval, 'Mon');
SELECT to_char('1 day'::interval, 'Day');
SELECT to_char('1 day'::interval, 'Dy');
SELECT to_char('1 day'::interval, 'D');
SELECT to_char('1 day'::interval, 'TZ');
SELECT to_char('1 day'::interval, 'OF');
SELECT to_char('1 day'::interval, 'BC');
SELECT to_char('1 day'::interval, 'WW'), to_char('40 days'::interval, 'W');
SELECT to_char('1 day'::interval, 'IW');
SELECT to_char('1 day'::interval, 'J');
SELECT to_char('1 day'::interval, 'CC');
SELECT to_char('1 day'::interval, 'RM');
SELECT to_char('1 day'::interval, 'IYYY');
-- DateStyle and IntervalStyle do not change the result
SET DateStyle = 'German, DMY';
SET IntervalStyle = 'iso_8601';
SELECT to_char('2024-08-05 13:02:03'::timestamp, 'YYYY-MM-DD HH24:MI:SS Mon Dy'), to_char('2024-08-05 13:02:03-04'::timestamptz, 'DD.MM.YYYY HH24:MI:SS TZ'), to_char('1 year 2 mons 3 days 04:05:06'::interval, 'YYYY MM DD HH24:MI:SS');
RESET DateStyle;
RESET IntervalStyle;
