-- to_timestamp and to_date: accepted input
SET TimeZone = 'America/New_York';
SELECT to_timestamp('2024-08-05 13:02:03', 'YYYY-MM-DD HH24:MI:SS'), to_date('2024-08-05', 'YYYY-MM-DD'), to_date('20240805', 'YYYYMMDD'), to_timestamp('20240805130203', 'YYYYMMDDHH24MISS');
SELECT to_timestamp('05 Aug 2024', 'DD Mon YYYY'), to_timestamp('05 AUGUST 2024', 'DD MONTH YYYY'), to_timestamp('05 august 2024', 'DD month YYYY'), to_timestamp('5 aUg 2024', 'DD MON YYYY'), to_date('August 5, 2024', 'Month DD, YYYY');
SELECT to_date('Monday 05 08 2024', 'Day DD MM YYYY'), to_date('MON 05 08 2024', 'DY DD MM YYYY'), to_date('tuesday 05 08 2024', 'day DD MM YYYY'), to_date('2 05 08 2024', 'D DD MM YYYY');
SELECT to_timestamp('2024-08-05 01:02:03 PM', 'YYYY-MM-DD HH:MI:SS PM'), to_timestamp('2024-08-05 12:02:03 am', 'YYYY-MM-DD HH12:MI:SS am'), to_timestamp('2024-08-05 12:02:03 P.M.', 'YYYY-MM-DD HH12:MI:SS A.M.'), to_timestamp('2024-08-05 01:02:03 a.m.', 'YYYY-MM-DD HH:MI:SS p.m.');
SELECT to_timestamp('2024-08-05 13:02:03.5', 'YYYY-MM-DD HH24:MI:SS.MS'), to_timestamp('2024-08-05 13:02:03.05', 'YYYY-MM-DD HH24:MI:SS.MS'), to_timestamp('2024-08-05 13:02:03.123456', 'YYYY-MM-DD HH24:MI:SS.US'), to_timestamp('2024-08-05 13:02:03.12', 'YYYY-MM-DD HH24:MI:SS.US');
SELECT to_timestamp('2024-08-05 13:02:03.1', 'YYYY-MM-DD HH24:MI:SS.FF1'), to_timestamp('2024-08-05 13:02:03.12', 'YYYY-MM-DD HH24:MI:SS.FF2'), to_timestamp('2024-08-05 13:02:03.123', 'YYYY-MM-DD HH24:MI:SS.FF3'), to_timestamp('2024-08-05 13:02:03.1234', 'YYYY-MM-DD HH24:MI:SS.FF4');
SELECT to_timestamp('2024-08-05 13:02:03.12345', 'YYYY-MM-DD HH24:MI:SS.FF5'), to_timestamp('2024-08-05 13:02:03.123456', 'YYYY-MM-DD HH24:MI:SS.FF6'), to_timestamp('2024-08-05 13:02:03.123456', 'YYYY-MM-DD HH24:MI:SS.FF3'), to_timestamp('2024-08-05 13:02:03.1', 'YYYY-MM-DD HH24:MI:SS.FF6');
SELECT to_timestamp('2024-08-05 46923', 'YYYY-MM-DD SSSS'), to_timestamp('2024-08-05 46923', 'YYYY-MM-DD SSSSS'), to_timestamp('2024-08-05 0', 'YYYY-MM-DD SSSS');
-- years
SELECT to_date('24-08-05', 'YY-MM-DD'), to_date('69-08-05', 'YY-MM-DD'), to_date('70-08-05', 'YY-MM-DD'), to_date('99-08-05', 'YY-MM-DD'), to_date('00-08-05', 'YY-MM-DD');
SELECT to_date('024-08-05', 'YYY-MM-DD'), to_date('519-08-05', 'YYY-MM-DD'), to_date('520-08-05', 'YYY-MM-DD'), to_date('999-08-05', 'YYY-MM-DD'), to_date('4-08-05', 'Y-MM-DD'), to_date('9-08-05', 'Y-MM-DD');
SELECT to_date('2,024-08-05', 'Y,YYY-MM-DD'), to_date('12,345-08-05', 'Y,YYY-MM-DD'), to_date('1,582nd VIII 21', 'Y,YYYth FMRM DD'), to_date('0,044-03-15', 'Y,YYY-MM-DD');
SELECT to_date('12345-08-05', 'YYYY-MM-DD'), to_date('123-08-05', 'YYYY-MM-DD'), to_date('5-08-05', 'YYYY-MM-DD'), to_date('0000-08-05', 'YYYY-MM-DD'), to_date('-44-03-15', 'YYYY-MM-DD'), to_date('-0044-03-15', 'YYYY-MM-DD');
SELECT to_date('0044-03-15 BC', 'YYYY-MM-DD BC'), to_date('0044-03-15 AD', 'YYYY-MM-DD BC'), to_date('0044-03-15 b.c.', 'YYYY-MM-DD B.C.'), to_date('0044-03-15 a.d.', 'YYYY-MM-DD a.d.'), to_date('44-03-15 bc', 'YYYY-MM-DD ad'), to_date('-44-03-15 BC', 'YYYY-MM-DD BC');
SELECT to_date('21 2024', 'CC YYYY'), to_date('21', 'CC'), to_date('21 24', 'CC YY'), to_date('20 99', 'CC YY'), to_date('-1', 'CC'), to_date('1', 'CC'), to_date('0', 'CC');
-- day of year, weeks, quarter, Julian day, Roman month
SELECT to_date('2024 218', 'YYYY DDD'), to_date('2024 366', 'YYYY DDD'), to_date('2023 001', 'YYYY DDD'), to_date('2024 32', 'YYYY WW'), to_date('2024 08 2', 'YYYY MM W'), to_date('2024 3', 'YYYY Q');
SELECT to_date('2460528', 'J'), to_timestamp('2460528 13', 'J HH24'), to_date('0', 'J'), to_date('1721060', 'J'), to_date('2024 VIII 05', 'YYYY RM DD'), to_date('2024 xii 05', 'YYYY rm DD'), to_date('2024 iv 05', 'YYYY RM DD');
SELECT to_date('2024-32-1', 'IYYY-IW-ID'), to_date('2024-32', 'IYYY-IW'), to_date('2020-53-5', 'IYYY-IW-ID'), to_date('2021-01-1', 'IYYY-IW-ID'), to_date('2024-218', 'IYYY-IDDD'), to_date('024-32-7', 'IYY-IW-ID'), to_date('24-32-7', 'IY-IW-ID'), to_date('4-32-7', 'I-IW-ID');
-- time zones
SELECT to_timestamp('2024-08-05 13:02 +05', 'YYYY-MM-DD HH24:MI TZH'), to_timestamp('2024-08-05 13:02 -05:30', 'YYYY-MM-DD HH24:MI TZH:TZM'), to_timestamp('2024-08-05 13:02 +0530', 'YYYY-MM-DD HH24:MI TZHTZM'), to_timestamp('2024-08-05 13:02 05', 'YYYY-MM-DD HH24:MI TZH');
SELECT to_timestamp('2024-08-05 13:02 -3', 'YYYY-MM-DD HH24:MI TZH'), to_timestamp('2024-08-05 13:02-03', 'YYYY-MM-DD HH24:MITZH'), to_timestamp('2024-08-05 13:02 +15:59', 'YYYY-MM-DD HH24:MI TZH:TZM'), to_timestamp('2024-08-05 13:02 -15:59', 'YYYY-MM-DD HH24:MI TZH:TZM');
SELECT to_timestamp('2024-08-05 13:02 +05', 'YYYY-MM-DD HH24:MI OF'), to_timestamp('2024-08-05 13:02 -05:30', 'YYYY-MM-DD HH24:MI OF'), to_timestamp('2024-08-05 13:02 +05:30', 'YYYY-MM-DD HH24:MI TZ'), to_timestamp('2024-08-05 13:02 -08', 'YYYY-MM-DD HH24:MI TZ');
SELECT to_timestamp('2024-08-05 13:02 EST', 'YYYY-MM-DD HH24:MI TZ'), to_timestamp('2024-08-05 13:02 EDT', 'YYYY-MM-DD HH24:MI TZ'), to_timestamp('2024-01-05 13:02 edt', 'YYYY-MM-DD HH24:MI TZ'), to_timestamp('2024-08-05 13:02 UTC', 'YYYY-MM-DD HH24:MI TZ'), to_timestamp('2024-08-05 13:02 Z', 'YYYY-MM-DD HH24:MI TZ');
SELECT to_timestamp('2024-08-05 13:02 PST', 'YYYY-MM-DD HH24:MI tz'), to_timestamp('2024-08-05 13:02 MSK', 'YYYY-MM-DD HH24:MI TZ'), to_timestamp('1970-08-05 13:02 MSK', 'YYYY-MM-DD HH24:MI TZ'), to_timestamp('2024-08-05 13:02 CEST', 'YYYY-MM-DD HH24:MI TZ'), to_timestamp('2024-08-05 13:02 ESTx', 'YYYY-MM-DD HH24:MI TZ"x"');
SELECT to_timestamp('2024-03-10 02:30', 'YYYY-MM-DD HH24:MI'), to_timestamp('2024-11-03 01:30', 'YYYY-MM-DD HH24:MI'), to_timestamp('2024-08-05', 'YYYY-MM-DD'), to_timestamp('13:02', 'HH24:MI');
SET TimeZone = 'Asia/Kolkata';
SELECT to_timestamp('2024-08-05 13:02', 'YYYY-MM-DD HH24:MI'), to_timestamp('2024-08-05 13:02 IST', 'YYYY-MM-DD HH24:MI TZ'), to_timestamp('2024-08-05 13:02 EST', 'YYYY-MM-DD HH24:MI TZ'), to_timestamp('2024-08-05 13:02 +00', 'YYYY-MM-DD HH24:MI TZH');
SET TimeZone = 'UTC';
SELECT to_timestamp('2024-08-05 13:02', 'YYYY-MM-DD HH24:MI'), to_timestamp('2024-08-05 13:02 IST', 'YYYY-MM-DD HH24:MI TZ'), to_timestamp('2024-08-05 13:02 EDT', 'YYYY-MM-DD HH24:MI TZ');
SET TimeZone = 'America/New_York';
-- separators, spaces, FX, FM, TH
SELECT to_timestamp('2024/08/05', 'YYYY-MM-DD');
SELECT to_timestamp('2024 08 05', 'YYYY-MM-DD');
SELECT to_timestamp('2024-08-05', 'YYYY MM DD');
SELECT to_timestamp('2024.08.05', 'YYYY/MM/DD');
SELECT to_timestamp('2024--08--05', 'YYYY-MM-DD');
SELECT to_timestamp('  2024   08   05  ', 'YYYY MM DD'), to_timestamp('2024-08-05', '  YYYY-MM-DD'), to_timestamp('2024   Aug   05', 'YYYY Mon DD'), to_timestamp('2024Aug05', 'YYYYMonDD'), to_timestamp('2024 - 08 - 05', 'YYYY-MM-DD');
SELECT to_timestamp('2024-08-05', 'FXYYYY-MM-DD'), to_timestamp('2024 08 05', 'FXYYYY MM DD'), to_timestamp('2024-8-5', 'FXYYYY-FMMM-FMDD'), to_timestamp('2024/08/05', 'FXYYYY-MM-DD');
SELECT to_timestamp('2024-8-5 3:2:1', 'YYYY-MM-DD HH24:MI:SS'), to_timestamp('2024-8-5', 'FMYYYY-FMMM-FMDD'), to_date('5th Aug 2024', 'DDth Mon YYYY'), to_date('05TH Aug 2024', 'DDTH Mon YYYY'), to_date('1st January 2024', 'FMDDth Month YYYY');
SELECT to_timestamp('2024 "08" 05', 'YYYY "MM" DD');
SELECT to_timestamp('year 2024 month 08', '"year" YYYY "month" MM');
SELECT to_timestamp('2024T08', 'YYYY"T"MM');
SELECT to_timestamp('2024xx08', 'YYYY"T"MM');
SELECT to_timestamp('2024年08月05日', 'YYYY年MM月DD日');
SELECT to_date('2024-08-05 extra', 'YYYY-MM-DD'), to_date('2024-08', 'YYYY-MM-DD'), to_date('2024', 'YYYY-MM-DD'), to_date('', 'YYYY-MM-DD'), to_date('2024-08-05', '');
SELECT to_date(NULL, 'YYYY') IS NULL, to_date('2024', NULL) IS NULL, to_timestamp(NULL, 'YYYY') IS NULL, to_timestamp('2024', NULL) IS NULL;
-- TM and SP in input, lower-case patterns
SELECT to_date('05 August 2024', 'DD TMMonth YYYY'), to_date('05 AUG 2024', 'DD TMMon YYYY'), to_date('monday 05 08 2024', 'TMDay DD MM YYYY'), to_date('Mon 05 08 2024', 'TMDy DD MM YYYY');
SELECT to_timestamp('2024-08-05 13:02:03', 'yyyy-mm-dd hh24:mi:ss');
SELECT to_date('2024 218', 'yyyy ddd');
SELECT to_date('05SP 08 2024', 'DDSP MM YYYY');
-- values at the edges
SELECT to_timestamp('2024-08-05 24:00:00', 'YYYY-MM-DD HH24:MI:SS');
SELECT to_timestamp('2024-08-05 23:59:59', 'YYYY-MM-DD HH24:MI:SS');
SELECT to_timestamp('2024-02-29', 'YYYY-MM-DD');
SELECT to_timestamp('2024-12-31 23:59:60', 'YYYY-MM-DD HH24:MI:SS');
SELECT to_date('4713-11-24 BC', 'YYYY-MM-DD BC');
SELECT to_date('5874897-12-31', 'YYYY-MM-DD');
SELECT to_timestamp('294276-12-31 23:59:59', 'YYYY-MM-DD HH24:MI:SS');
SELECT to_timestamp('4713-11-24 00:00:00 BC', 'YYYY-MM-DD HH24:MI:SS BC');
SELECT to_timestamp('2024-08-05 13:02:03.9999995', 'YYYY-MM-DD HH24:MI:SS.US');
SELECT to_timestamp('2024-08-05 13:02:03.999', 'YYYY-MM-DD HH24:MI:SS.FF1');
SELECT to_timestamp('2024-08-05 13', 'YYYY-MM-DD HH24');
SELECT to_timestamp('2024', 'YYYY');
-- repeated and overriding fields
SELECT to_date('2024-08-05 08', 'YYYY-MM-DD MM'), to_date('2024 218 08 05', 'YYYY DDD MM DD'), to_date('2024-08-05 Monday', 'YYYY-MM-DD Day'), to_date('2024-08-05 Sunday', 'YYYY-MM-DD Day');
SELECT to_timestamp('13 01 PM', 'HH24 HH12 PM');
SELECT to_timestamp('2024-08-05 13:02 +05 EST', 'YYYY-MM-DD HH24:MI TZH TZ');
SELECT to_timestamp('2024-08-05 13:02 EST +05', 'YYYY-MM-DD HH24:MI TZ TZH');
-- to_char and back
SELECT to_timestamp(to_char('2024-08-05 13:02:03.123456-04'::timestamptz, 'YYYY-MM-DD HH24:MI:SS.US TZH:TZM'), 'YYYY-MM-DD HH24:MI:SS.US TZH:TZM'), to_date(to_char(DATE '0044-03-15 BC', 'YYYY-MM-DD BC'), 'YYYY-MM-DD BC'), to_date(to_char(DATE '2024-08-05', 'IYYY-IW-ID'), 'IYYY-IW-ID');
-- DateStyle changes only how the result prints
SET DateStyle = 'ISO, DMY';
SELECT to_date('08/05/2024', 'MM/DD/YYYY'), to_timestamp('05.08.2024 13:02', 'DD.MM.YYYY HH24:MI'), to_date('2024-08-05', 'YYYY-MM-DD');
SET DateStyle = 'SQL, DMY';
SELECT to_date('08/05/2024', 'MM/DD/YYYY'), to_timestamp('05.08.2024 13:02', 'DD.MM.YYYY HH24:MI');
SET DateStyle = 'German';
SELECT to_date('08/05/2024', 'MM/DD/YYYY'), to_timestamp('05.08.2024 13:02', 'DD.MM.YYYY HH24:MI');
RESET DateStyle;
-- digits that run together: the next pattern decides the field width
SELECT to_date('20240805', 'YYYYMMDD'), to_date('240805', 'YYMMDD'), to_date('2024218', 'YYYYDDD'), to_timestamp('130203', 'HH24MISS'), to_timestamp('1302', 'HH24MI'), to_date('202432', 'IYYYIW');
SELECT to_date('2024Aug05', 'YYYYMonDD'), to_date('12345Aug05', 'YYYYMonDD'), to_date('2024 0805', 'YYYY MMDD'), to_date('0805 2024', 'MMDD YYYY'), to_date('+2024-08-05', 'YYYY-MM-DD'), to_date('2024-+8-+5', 'YYYY-MM-DD');
SELECT to_timestamp('2024-08-05 1:2:3 PM', 'YYYY-MM-DD HH:MI:SS AM'), to_timestamp('2024-08-05 12 AM', 'YYYY-MM-DD HH AM'), to_timestamp('2024-08-05 12 PM', 'YYYY-MM-DD HH PM'), to_timestamp('2024-08-05 11 PM', 'YYYY-MM-DD HH12 PM');
SELECT to_timestamp('05/08/2024 13:02:03', 'DD/MM/YYYY HH24:MI:SS') AT TIME ZONE 'UTC', pg_typeof(to_timestamp('2024', 'YYYY')), pg_typeof(to_date('2024', 'YYYY'));
SELECT to_date('2024-08-05', 'YYYY-MM-DD') + 1, to_timestamp('2024-08-05', 'YYYY-MM-DD') + interval '1 hour', extract(dow FROM to_date('2024-08-05', 'YYYY-MM-DD'));
SELECT to_date('1 2024', 'W YYYY'), to_date('5 2024', 'WW YYYY'), to_date('53 2024', 'WW YYYY'), to_date('2024 1', 'YYYY Q'), to_date('2024 4', 'YYYY Q');
SELECT to_date('Aug', 'Mon');
SELECT to_date('05', 'DD');
SELECT to_date('08', 'MM');
SELECT to_timestamp('03', 'SS');
SELECT to_timestamp('PM', 'PM');
SELECT to_date('BC', 'BC');
SELECT to_date('2024-08-05', 'YYYY-MM-DD"trailing text"'), to_date('2024-08-05', 'YYYY-MM-DD    '), to_date('2024-08-05', 'YYYY-MM-DD--'), to_date('2024-08-05', '"lead"YYYY-MM-DD');
SELECT to_timestamp('2024-08-05 13:02:03.5 ', 'YYYY-MM-DD HH24:MI:SS.MS ');
SELECT to_timestamp('2024-08-05   13:02', 'YYYY-MM-DD HH24:MI');
SELECT to_timestamp('2024-08-05T13:02', 'YYYY-MM-DD"T"HH24:MI');
SELECT to_timestamp('2024-08-05T13:02', 'YYYY-MM-DD HH24:MI');
