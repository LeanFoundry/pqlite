package pgfunc

import (
	"strings"
	"sync"

	"github.com/LeanFoundry/pqlite/internal/pgdt"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgfmt"
	"github.com/LeanFoundry/pqlite/internal/pgjsonpath"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

// jvDT is the jbvDatetime of PostgreSQL: the value of a date, time, timetz, timestamp or timestamptz in the Datum
// that the type has, and the zone that the item was made in (seconds west of Greenwich), which only a timestamptz
// uses. The text of the item is made when the item is: it does not depend on the zone of the session.
type jvDT struct {
	typid uint32
	value pgtypes.Datum
	tz    int
}

// isoFormats are the formats of .datetime() without a template, in the order that executeDateTimeMethod tries them
// (jsonpath_exec.c:2397): date, timetz, time, timestamptz and timestamp, with the "T" of ISO 8601 that to_json uses.
var isoFormats = [...]string{
	"yyyy-mm-dd",
	"HH24:MI:SS.USTZ",
	"HH24:MI:SSTZ",
	"HH24:MI:SS.US",
	"HH24:MI:SS",
	"yyyy-mm-dd HH24:MI:SS.USTZ",
	"yyyy-mm-dd HH24:MI:SSTZ",
	"yyyy-mm-dd\"T\"HH24:MI:SS.USTZ",
	"yyyy-mm-dd\"T\"HH24:MI:SSTZ",
	"yyyy-mm-dd HH24:MI:SS.US",
	"yyyy-mm-dd HH24:MI:SS",
	"yyyy-mm-dd\"T\"HH24:MI:SS.US",
	"yyyy-mm-dd\"T\"HH24:MI:SS",
}

var (
	isoOnce  sync.Once
	isoNodes [len(isoFormats)][]pgfmt.FormatNode
)

func isoFormatNodes() *[len(isoFormats)][]pgfmt.FormatNode {
	isoOnce.Do(func() {
		for i, f := range isoFormats {
			n, err := pgfmt.ParseDatetimeFormat(f, true)
			if err != nil {
				panic("pgfunc: the ISO datetime format " + f + " does not parse: " + err.Error())
			}
			isoNodes[i] = n
		}
	})
	return &isoNodes
}

// datetimeOID is the type of a value that parse_datetime makes.
func datetimeOID(k pgfmt.DatetimeKind) uint32 {
	switch k {
	case pgfmt.DatetimeDate:
		return pgoid.DATEOID
	case pgfmt.DatetimeTime:
		return pgoid.TIMEOID
	case pgfmt.DatetimeTimeTz:
		return pgoid.TIMETZOID
	case pgfmt.DatetimeTimestamp:
		return pgoid.TIMESTAMPOID
	}
	return pgoid.TIMESTAMPTZOID
}

// datetimeTypeName is the name that JsonbTypeName gives to a datetime item.
func datetimeTypeName(typid uint32) string {
	switch typid {
	case pgoid.DATEOID:
		return "date"
	case pgoid.TIMEOID:
		return "time without time zone"
	case pgoid.TIMETZOID:
		return "time with time zone"
	case pgoid.TIMESTAMPOID:
		return "timestamp without time zone"
	}
	return "timestamp with time zone"
}

// datetimeCast is the SQL cast from one datetime type to another, which the methods and the comparisons use.
func (x *jpExec) datetimeCast(f Func, v pgtypes.Datum) pgtypes.Datum {
	r, err := f(x.c, []pgtypes.Datum{v})
	if err != nil {
		x.raise(err)
	}
	return r
}

// checkTimezoneIsUsedForCast is checkTimezoneIsUsedForCast (jsonpath_exec.c:3657): a cast that needs the zone of the
// session is an error in the functions that are not _tz, in any context.
func (x *jpExec) checkTimezoneIsUsedForCast(type1, type2 string) {
	if !x.useTz {
		e := pgerr.New(pgerr.FeatureNotSupported, "cannot convert value from %s to %s without time zone usage", type1, type2)
		e.Hint = "Use *_tz() function for time zone support."
		x.raise(e)
	}
}

// datetimeItem is the item that holds a datetime value; a list that holds it counts it with its text, as it does the strings and numbers that the executor makes.
func (x *jpExec) datetimeItem(typid uint32, value pgtypes.Datum, tz int) *jv {
	s, err := pgtypes.JSONEncodeDatetimeItem(typid, value, tz)
	if err != nil {
		x.raise(err)
	}
	size := int64(len(s)) + 64
	x.check(size)
	return &jv{kind: jvDatetime, str: s, size: size, dt: &jvDT{typid: typid, value: value, tz: tz}}
}

// timePrecisionCheck is anytime_typmod_check (date.c:72) and anytimestamp_typmod_check (timestamp.c:112): a
// precision above 6 is a WARNING and the maximum, a negative one is an error.
func (x *jpExec) timePrecisionCheck(isTimestamp, withTz bool, typmod int32) int32 {
	name, max := "TIME", int32(pgdt.MaxTimePrecision)
	if isTimestamp {
		name, max = "TIMESTAMP", pgdt.MaxTimestampPrecision
	}
	zone := ""
	if withTz {
		zone = " WITH TIME ZONE"
	}
	if typmod < 0 {
		x.raise(pgerr.New(pgerr.InvalidParameterValue, "%s(%d)%s precision must not be negative", name, typmod, zone))
	}
	if typmod > max {
		w := pgerr.New(pgerr.InvalidParameterValue, "%s(%d)%s precision reduced to maximum allowed, %d", name, typmod, zone, max)
		w.Severity = "WARNING"
		x.c.Notice(w)
		typmod = max
	}
	return typmod
}

// dateTimeMethod is executeDateTimeMethod (jsonpath_exec.c:2326): .datetime(), with a template or without, and the
// methods .date(), .time(), .time_tz(), .timestamp() and .timestamp_tz(), which convert what parse_datetime found.
func (x *jpExec) dateTimeMethod(jsp *pgjsonpath.Item, jb *jv, found *jvList) jper {
	if jb.kind != jvString {
		return x.fail(pgerr.InvalidArgumentForSqlJsonDatetimeFunction, "jsonpath item method .%s() can only be applied to a string", opName(jsp.Type))
	}
	zone := zoneOf(x.c)
	abbrevs := ""
	if x.c.Env != nil {
		abbrevs = x.c.Env.Abbrevs
	}
	var dt pgfmt.Datetime
	timePrecision := int32(-1)
	if jsp.Type == pgjsonpath.Datetime && jsp.Left != nil {
		// A bad template is an error in any context; bad data is one only where errors are thrown.
		nodes, err := datetimeTemplate(jsp.Left.Str)
		if err != nil {
			x.raise(err)
		}
		if dt, err = pgfmt.ParseDatetime(jb.str, nodes, true, zone, abbrevs); err != nil {
			if x.throw {
				x.raise(err)
			}
			return jperError
		}
	} else {
		// The precision of the methods other than .datetime() and .date().
		if jsp.Type != pgjsonpath.Datetime && jsp.Type != pgjsonpath.Date && jsp.Left != nil {
			p, ok := numericInt4(jsp.Left.Num)
			if !ok {
				return x.fail(pgerr.InvalidArgumentForSqlJsonDatetimeFunction, "time precision of jsonpath item method .%s() is out of range for type integer", opName(jsp.Type))
			}
			timePrecision = int32(p)
		}
		fits := false
		nodes := isoFormatNodes()
		for i := range nodes {
			var err error
			if dt, err = pgfmt.ParseDatetime(jb.str, nodes[i], true, zone, abbrevs); err == nil {
				fits = true
				break
			}
		}
		if !fits {
			if jsp.Type == pgjsonpath.Datetime {
				if !x.throw {
					return jperError
				}
				e := pgerr.New(pgerr.InvalidArgumentForSqlJsonDatetimeFunction, "datetime format is not recognized: \"%s\"", jb.str)
				e.Hint = "Use a datetime template argument to specify the input data format."
				x.raise(e)
			}
			return x.fail(pgerr.InvalidArgumentForSqlJsonDatetimeFunction, "%s format is not recognized: \"%s\"", opName(jsp.Type), jb.str)
		}
	}

	typid := datetimeOID(dt.Kind)
	var value pgtypes.Datum = dt.Value
	if dt.Kind == pgfmt.DatetimeTimeTz {
		value = pgdt.TimeTzPack(dt.Value, int32(dt.Tz))
	}
	tz := dt.Tz
	if dt.Kind != pgfmt.DatetimeTimestampTz {
		tz = 0
	}
	notRecognized := func() jper {
		return x.fail(pgerr.InvalidArgumentForSqlJsonDatetimeFunction, "%s format is not recognized: \"%s\"", opName(jsp.Type), jb.str)
	}
	invalidPrecision := func() jper {
		return x.fail(pgerr.InvalidArgumentForSqlJsonDatetimeFunction, "time precision of jsonpath item method .%s() is invalid", opName(jsp.Type))
	}

	switch jsp.Type {
	case pgjsonpath.Datetime:
		// Nothing to do for DATETIME.

	case pgjsonpath.Date:
		switch typid {
		case pgoid.DATEOID:
		case pgoid.TIMEOID, pgoid.TIMETZOID:
			return notRecognized()
		case pgoid.TIMESTAMPOID:
			value = x.datetimeCast(timestampDate, value)
		case pgoid.TIMESTAMPTZOID:
			x.checkTimezoneIsUsedForCast("timestamptz", "date")
			value = x.datetimeCast(timestamptzDate, value)
		}
		typid = pgoid.DATEOID

	case pgjsonpath.Time:
		switch typid {
		case pgoid.DATEOID:
			return notRecognized()
		case pgoid.TIMEOID:
		case pgoid.TIMETZOID:
			x.checkTimezoneIsUsedForCast("timetz", "time")
			value = x.datetimeCast(timetzTime, value)
		case pgoid.TIMESTAMPOID:
			value = x.datetimeCast(timestampTime(false), value)
		case pgoid.TIMESTAMPTZOID:
			x.checkTimezoneIsUsedForCast("timestamptz", "time")
			value = x.datetimeCast(timestampTime(true), value)
		}
		if timePrecision != -1 {
			// Force the user-given time precision, with a warning when it is reduced.
			timePrecision = x.timePrecisionCheck(false, false, timePrecision)
			value = pgdt.AdjustTimeForTypmod(value.(int64), timePrecision)
		}
		typid = pgoid.TIMEOID

	case pgjsonpath.TimeTz:
		switch typid {
		case pgoid.DATEOID, pgoid.TIMESTAMPOID:
			return notRecognized()
		case pgoid.TIMEOID:
			x.checkTimezoneIsUsedForCast("time", "timetz")
			value = x.datetimeCast(timeTimetz, value)
		case pgoid.TIMETZOID:
		case pgoid.TIMESTAMPTZOID:
			value = x.datetimeCast(timestamptzTimetz, value)
		}
		if timePrecision != -1 {
			timePrecision = x.timePrecisionCheck(false, true, timePrecision)
			t, zone, _ := pgdt.TimeTzUnpack(value.([]byte))
			value = pgdt.TimeTzPack(pgdt.AdjustTimeForTypmod(t, timePrecision), zone)
		}
		typid = pgoid.TIMETZOID

	case pgjsonpath.Timestamp:
		switch typid {
		case pgoid.DATEOID:
			value = x.datetimeCast(dateTimestamp, value)
		case pgoid.TIMEOID, pgoid.TIMETZOID:
			return notRecognized()
		case pgoid.TIMESTAMPOID:
		case pgoid.TIMESTAMPTZOID:
			x.checkTimezoneIsUsedForCast("timestamptz", "timestamp")
			value = x.datetimeCast(timestamptzTimestamp, value)
		}
		if timePrecision != -1 {
			timePrecision = x.timePrecisionCheck(true, false, timePrecision)
			t, perr := pgdt.AdjustTimestampForTypmod(value.(int64), timePrecision)
			if perr != nil { // should not happen
				return invalidPrecision()
			}
			value = t
		}
		typid = pgoid.TIMESTAMPOID

	case pgjsonpath.TimestampTz:
		switch typid {
		case pgoid.DATEOID:
			x.checkTimezoneIsUsedForCast("date", "timestamptz")
			// The zone is kept beside the value.
			var tm pgdt.Tm
			tm.Year, tm.Mon, tm.Mday = pgdt.J2Date(int(value.(int64)) + pgdt.PostgresEpochJDate)
			tz, _ = zone.DetermineOffset(&tm)
			value = x.datetimeCast(dateTimestamptz, value)
		case pgoid.TIMEOID, pgoid.TIMETZOID:
			return notRecognized()
		case pgoid.TIMESTAMPOID:
			x.checkTimezoneIsUsedForCast("timestamp", "timestamptz")
			if tm, _, ok := pgdt.Timestamp2Tm(value.(int64), nil); ok {
				tz, _ = zone.DetermineOffset(&tm)
			}
			value = x.datetimeCast(timestampTimestamptz, value)
		case pgoid.TIMESTAMPTZOID:
		}
		if timePrecision != -1 {
			timePrecision = x.timePrecisionCheck(true, true, timePrecision)
			t, perr := pgdt.AdjustTimestampForTypmod(value.(int64), timePrecision)
			if perr != nil { // should not happen
				return invalidPrecision()
			}
			value = t
		}
		typid = pgoid.TIMESTAMPTZOID
	}

	hasNext := jsp.Next != nil
	if !hasNext && found == nil {
		return jperOk
	}
	return x.next(jsp, x.datetimeItem(typid, value, tz), found)
}

// compareDatetime is compareDatetime (jsonpath_exec.c:3714): the order of two datetime values, which is as the
// comparison operators of their types give it. ok is false for two types that cannot be compared (a date or a
// timestamp with a time), which makes the comparison unknown. A cast that needs the zone of the session is an error
// in the functions that are not _tz.
func (x *jpExec) compareDatetime(a, b *jvDT) (cmp int, ok bool) {
	check := func(r int, err error) int {
		if err != nil {
			x.raise(err)
		}
		return r
	}
	timeLike := func(t uint32) bool { return t == pgoid.TIMEOID || t == pgoid.TIMETZOID }
	switch {
	case a.typid == b.typid:
		if a.typid == pgoid.TIMETZOID {
			return strings.Compare(string(a.value.([]byte)), string(b.value.([]byte))), true
		}
		return cmp3(a.value.(int64), b.value.(int64)), true
	case timeLike(a.typid) != timeLike(b.typid):
		return 0, false // uncomparable types
	case a.typid == pgoid.TIMEOID: // time and timetz
		x.checkTimezoneIsUsedForCast("time", "timetz")
		return strings.Compare(string(x.datetimeCast(timeTimetz, a.value).([]byte)), string(b.value.([]byte))), true
	case a.typid == pgoid.TIMETZOID:
		x.checkTimezoneIsUsedForCast("time", "timetz")
		return strings.Compare(string(a.value.([]byte)), string(x.datetimeCast(timeTimetz, b.value).([]byte))), true
	}
	// A date, a timestamp and a timestamptz are compared in pairs.
	switch {
	case a.typid == pgoid.DATEOID && b.typid == pgoid.TIMESTAMPOID:
		return check(dateCmpTimestamp(x.c, a.value.(int64), b.value.(int64))), true
	case a.typid == pgoid.TIMESTAMPOID && b.typid == pgoid.DATEOID:
		return -check(dateCmpTimestamp(x.c, b.value.(int64), a.value.(int64))), true
	case a.typid == pgoid.DATEOID: // b is a timestamptz
		x.checkTimezoneIsUsedForCast("date", "timestamptz")
		return check(dateCmpTimestamptz(x.c, a.value.(int64), b.value.(int64))), true
	case b.typid == pgoid.DATEOID: // a is a timestamptz
		x.checkTimezoneIsUsedForCast("date", "timestamptz")
		return -check(dateCmpTimestamptz(x.c, b.value.(int64), a.value.(int64))), true
	case a.typid == pgoid.TIMESTAMPOID: // b is a timestamptz
		x.checkTimezoneIsUsedForCast("timestamp", "timestamptz")
		return check(timestampCmpTimestamptz(x.c, a.value.(int64), b.value.(int64))), true
	default: // a is a timestamptz, b a timestamp
		x.checkTimezoneIsUsedForCast("timestamp", "timestamptz")
		return -check(timestampCmpTimestamptz(x.c, b.value.(int64), a.value.(int64))), true
	}
}
