package pgdt

// Tm is struct pg_tm (pgtime.h:34) with the conventions of datetime.c: Year is the full year, with 1
// BC as 0, and Mon is 1 to 12. Isdst is -1 when no zone was applied. GmtOff is the offset in
// seconds east of Greenwich, which is the sign of tm_gmtoff and the opposite of the offsets that
// the Zone methods return.
type Tm struct {
	Sec, Min, Hour, Mday, Mon, Year int
	Wday                            int // day of the week, only set by a day name in the input
	Yday                            int // day of the year, only for DOY input
	Isdst                           int
	GmtOff                          int
	Zone                            string
}

// Dt2Time is dt2time (timestamp.c:1887): the hour, minute, second and microseconds of a time of day
// in microseconds.
func Dt2Time(jd int64) (hour, min, sec int, fsec int64) {
	t := jd
	h := t / UsecsPerHour
	t -= h * UsecsPerHour
	m := t / UsecsPerMinute
	t -= m * UsecsPerMinute
	s := t / UsecsPerSec
	return int(h), int(m), int(s), t - s*UsecsPerSec
}

// Time2Tm is time2tm (date.c:1553): the fields of a time of day in microseconds, in tm and fsec.
func Time2Tm(time int64, tm *Tm) (fsec int64) {
	tm.Hour, tm.Min, tm.Sec, fsec = Dt2Time(time)
	return
}

// Time2T is time2t (timestamp.c:2132): a time of day in microseconds.
func Time2T(hour, min, sec int, fsec int64) int64 {
	return (int64(hour*MinsPerHour+min)*SecsPerMinute+int64(sec))*UsecsPerSec + fsec
}

// Timestamp2Tm is timestamp2tm (timestamp.c:1914): the fields of a timestamp in microseconds since
// 2000-01-01. With a zone the fields are those of its local time, GmtOff and Zone are set, and Isdst
// is its DST flag; without one the fields are UTC and Isdst is -1. ok is false when the timestamp
// is outside the Julian day range.
func Timestamp2Tm(dt int64, z *Zone) (tm Tm, fsec int64, ok bool) {
	t := dt
	date := t / UsecsPerDay // TMODULO
	if date != 0 {
		t -= date * UsecsPerDay
	}
	if t < 0 {
		t += UsecsPerDay
		date--
	}
	date += PostgresEpochJDate
	if date < 0 || date > 0x7fffffff {
		return tm, 0, false
	}
	tm.Year, tm.Mon, tm.Mday = J2Date(int(date))
	tm.Hour, tm.Min, tm.Sec, fsec = Dt2Time(t)
	tm.Isdst = -1
	if z == nil {
		return tm, fsec, true
	}
	// Rotate to the local time of the zone as pg_localtime does, from whole seconds since 1970.
	utime := (dt-fsec)/UsecsPerSec + (PostgresEpochJDate-UnixEpochJDate)*SecsPerDay
	off := z.OffsetAt(utime)
	local := utime - int64(off.West)
	days, secs := local/SecsPerDay, local%SecsPerDay
	if secs < 0 {
		secs += SecsPerDay
		days--
	}
	tm.Year, tm.Mon, tm.Mday = J2Date(int(days) + UnixEpochJDate)
	tm.Hour, tm.Min, tm.Sec = int(secs/SecsPerHour), int(secs/SecsPerMinute%MinsPerHour), int(secs%SecsPerMinute)
	tm.Isdst = 0
	if off.DST {
		tm.Isdst = 1
	}
	tm.GmtOff = -off.West
	tm.Zone = off.Abbrev
	return tm, fsec, true
}

// Tm2Timestamp is tm2timestamp (timestamp.c:2010): the timestamp of a broken-down time. If west is
// not nil it is the offset of the time from UTC in seconds west of Greenwich. ok is false when the
// result is outside the range of timestamps.
func Tm2Timestamp(tm *Tm, fsec int64, west *int) (result int64, ok bool) {
	if !IsValidJulian(tm.Year, tm.Mon, tm.Mday) {
		return 0, false
	}
	date := int64(Date2J(tm.Year, tm.Mon, tm.Mday) - PostgresEpochJDate)
	time := Time2T(tm.Hour, tm.Min, tm.Sec, fsec)
	if date > (1<<63-1)/UsecsPerDay || date < (-1<<63)/UsecsPerDay { // pg_mul_s64_overflow
		return 0, false
	}
	result = date * UsecsPerDay
	if time > 0 && result > 1<<63-1-time || time < 0 && result < -1<<63-time { // pg_add_s64_overflow
		return 0, false
	}
	result += time
	if west != nil {
		result += int64(*west) * UsecsPerSec // dt2local(result, -west)
	}
	if !IsValidTimestamp(result) {
		return 0, false
	}
	return result, true
}
