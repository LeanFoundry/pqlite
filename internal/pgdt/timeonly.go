package pgdt

import (
	"encoding/binary"
	"strings"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// MaxTimePrecision is MAX_TIME_PRECISION (date.h:45).
const MaxTimePrecision = 6

// TzDispLimit is TZDISP_LIMIT (timestamp.h:155): the time zone displacements of a timetz are within
// +-16 hours, exclusive.
const TzDispLimit = 16 * SecsPerHour

// singleOffset is pg_get_timezone_offset (localtime.c:1979): whether the zone uses only one GMT offset,
// and if so that offset in seconds west of Greenwich.
func (z *Zone) singleOffset() (west int, ok bool) {
	ttis := z.state().ttis
	if len(ttis) == 0 {
		return 0, false
	}
	for _, t := range ttis[1:] {
		if t.utoff != ttis[0].utoff {
			return 0, false
		}
	}
	return -ttis[0].utoff, true
}

// DecodeTimeOnly is DecodeTimeOnly (datetime.c:1917): it interprets the fields of ParseDateTime as a time of
// day, with a time zone for the type timetz, and a date that may give the zone its DST status. It returns
// dterr 0 if okay or a DTERR code. The offset of the zone goes to r.Tz in seconds west of Greenwich;
// r.Dtype is DtkTime or DtkDate.
//
// Where C writes a NUL into a field and reads the field again, the shortened field is passed. tzp is
// never NULL, as time_in and timetz_in pass one, so those checks are left out.
//
// Deviations: needTz is false when the caller drops the zone (time_in): the session zone is then not
// resolved for an input without a zone, which in C reads the clock when there is no date, so the input
// does not make a plan uncacheable; the errors are the same.
func DecodeTimeOnly(field []string, ftype []int, env *DateTimeEnv, needTz bool, extra *DateTimeErrorExtra) (r DateTimeFields, dterr int) {
	var (
		fmask, tmask, typ int
		ptype             int // "prefix type" for ISO and Julian formats
		val               int
		mer               = HR24
		isjulian          bool
		is2digits         bool
		bc                bool
		namedTz           *Zone
		abbrevTz          *Zone // the zone of a dynamic abbreviation, resolved when the date is known
		abbrev            string
	)
	tm, fsec, tzp := &r.Tm, &r.Fsec, &r.Tz
	nf := len(field)

	r.Dtype = DtkTime
	tm.Hour, tm.Min, tm.Sec = 0, 0, 0
	*fsec = 0
	// don't know daylight savings time status apriori
	tm.Isdst = -1
	*tzp = 0

	for i := range field {
		switch ftype[i] {
		case DtkDate:
			// Under limited circumstances, we will accept a date...
			if i == 0 && nf >= 2 && (ftype[nf-1] == DtkDate || ftype[1] == DtkTime) {
				tmask, dterr = DecodeDate(field[i], fmask, &is2digits, tm, env.DateOrder)
				if dterr != 0 {
					return r, dterr
				}
			} else if field[i] != "" && isDigit(field[i][0]) {
				// otherwise, this is a time and/or time zone. Starts with a digit but we already have a
				// time field? Then we are in trouble with time already...
				if fmask&DtkTimeM == DtkTimeM {
					return r, DtErrBadFormat
				}
				// Should not get here and fail. Sanity check only...
				cp := strings.IndexByte(field[i], '-')
				if cp < 0 {
					return r, DtErrBadFormat
				}
				// Get the time zone from the end of the string
				*tzp, dterr = DecodeTimezone(field[i][cp:])
				if dterr != 0 {
					return r, dterr
				}
				// Then read the rest of the field as a concatenated time
				var ret int
				tmask, ret = DecodeNumberField(cp, field[i][:cp], fmask|DtkDateM, tm, fsec, &is2digits)
				if ret < 0 {
					return r, ret
				}
				tmask |= DtkM(TZ)
			} else {
				var ok bool
				namedTz, ok = LookupZone(field[i])
				if !ok {
					extra.Timezone = field[i]
					return r, DtErrBadTimezone
				}
				// we'll apply the zone setting below
				tmask = DtkM(TZ)
			}

		case DtkTime:
			// This might be an ISO time following a "t" field.
			if ptype != 0 {
				if ptype != DtkTime {
					return r, DtErrBadFormat
				}
				ptype = 0
			}
			tmask, *fsec, dterr = DecodeTime(field[i], fmask|DtkDateM, IntervalFullRange, tm)
			if dterr != 0 {
				return r, dterr
			}

		case DtkTZ:
			*tzp, dterr = DecodeTimezone(field[i])
			if dterr != 0 {
				return r, dterr
			}
			tmask = DtkM(TZ)

		case DtkNumber:
			// Deal with cases where previous field labeled this one
			if ptype != 0 {
				value, n, erange := strtoint(field[i])
				if erange {
					return r, DtErrFieldOverflow
				}
				cp := field[i][n:]
				if cp != "" && cp[0] != '.' {
					return r, DtErrBadFormat
				}
				switch ptype {
				case DtkJulian:
					// previous field was a label for "julian date"
					if value < 0 {
						return r, DtErrFieldOverflow
					}
					tmask = DtkDateM
					tm.Year, tm.Mon, tm.Mday = J2Date(value)
					isjulian = true

					if cp != "" {
						frac, dterr := ParseFraction(cp)
						if dterr != 0 {
							return r, dterr
						}
						frac *= UsecsPerDay
						tm.Hour, tm.Min, tm.Sec, *fsec = Dt2Time(int64(frac))
						tmask |= DtkTimeM
					}
				case DtkTime:
					// previous field was "t" for ISO time
					var ret int
					tmask, ret = DecodeNumberField(len(field[i]), field[i], fmask|DtkDateM, tm, fsec, &is2digits)
					if ret < 0 {
						return r, ret
					}
					if tmask != DtkTimeM {
						return r, DtErrBadFormat
					}
				default:
					return r, DtErrBadFormat
				}
				ptype = 0
				r.Dtype = DtkDate
			} else {
				flen := len(field[i])
				cp := strings.IndexByte(field[i], '.')

				switch {
				case cp >= 0 && i == 0 && nf >= 2 && ftype[nf-1] == DtkDate:
					// Embedded decimal: under limited circumstances, we will accept a date...
					tmask, dterr = DecodeDate(field[i], fmask, &is2digits, tm, env.DateOrder)
					if dterr != 0 {
						return r, dterr
					}
				case cp >= 0 && cp > 2:
					// embedded decimal and several digits before? Interpret as a concatenated date or
					// time. Example: 20011223 or 040506
					var ret int
					tmask, ret = DecodeNumberField(flen, field[i], fmask|DtkDateM, tm, fsec, &is2digits)
					if ret < 0 {
						return r, ret
					}
				case cp >= 0:
					return r, DtErrBadFormat
				case flen > 4:
					var ret int
					tmask, ret = DecodeNumberField(flen, field[i], fmask|DtkDateM, tm, fsec, &is2digits)
					if ret < 0 {
						return r, ret
					}
				default:
					// otherwise it is a single date/time field...
					tmask, dterr = DecodeNumber(flen, field[i], false, fmask|DtkDateM, tm, fsec, &is2digits, env.DateOrder)
					if dterr != 0 {
						return r, dterr
					}
				}
			}

		case DtkString, DtkSpecial:
			// timezone abbrevs take precedence over built-in tokens
			var valtz *Zone
			typ, val, valtz, dterr = DecodeTimezoneAbbrev(field[i], env.Zone, env.Abbrevs, extra)
			if dterr != 0 {
				return r, dterr
			}
			if typ == UnknownField {
				typ, val = DecodeSpecial(field[i])
			}
			if typ == IgnoreDTF {
				continue
			}
			tmask = DtkM(typ)
			switch typ {
			case Reserv:
				switch val {
				case DtkNow:
					tmask = DtkTimeM
					r.Dtype = DtkTime
					env.current(tm, fsec, nil)
				case DtkZulu:
					tmask = DtkTimeM | DtkM(TZ)
					r.Dtype = DtkTime
					tm.Hour, tm.Min, tm.Sec = 0, 0, 0
					tm.Isdst = 0
				default:
					return r, DtErrBadFormat
				}
			case DTZMod:
				// daylight savings time modifier (solves "MET DST" syntax)
				tmask |= DtkM(DTZ)
				tm.Isdst = 1
				*tzp -= val
			case DTZ:
				// set mask for TZ here _or_ check for DTZ later when getting default timezone
				tmask |= DtkM(TZ)
				tm.Isdst = 1
				*tzp = -val
			case TZ:
				tm.Isdst = 0
				*tzp = -val
			case DynTZ:
				tmask |= DtkM(TZ)
				// we'll determine the actual offset later
				abbrevTz = valtz
				abbrev = field[i]
			case AMPM:
				mer = val
			case ADBC:
				bc = val == BC
			case Units:
				tmask = 0
				// reject consecutive unhandled units
				if ptype != 0 {
					return r, DtErrBadFormat
				}
				ptype = val
			case ISOTime:
				tmask = 0
				// reject consecutive unhandled units
				if ptype != 0 {
					return r, DtErrBadFormat
				}
				ptype = val
			case UnknownField:
				// Before giving up and declaring error, check to see if it is an all-alpha timezone name.
				var ok bool
				namedTz, ok = LookupZone(field[i])
				if !ok {
					return r, DtErrBadFormat
				}
				// we'll apply the zone setting below
				tmask = DtkM(TZ)
			default:
				return r, DtErrBadFormat
			}

		default:
			return r, DtErrBadFormat
		}

		if tmask&fmask != 0 {
			return r, DtErrBadFormat
		}
		fmask |= tmask
	} // end loop over fields

	// reject if prefix type appeared and was never handled
	if ptype != 0 {
		return r, DtErrBadFormat
	}

	// do final checking/adjustment of Y/M/D fields
	if dterr = ValidateDate(fmask, isjulian, is2digits, bc, tm); dterr != 0 {
		return r, dterr
	}

	// handle AM/PM
	if mer != HR24 && tm.Hour > HoursPerDay/2 {
		return r, DtErrFieldOverflow
	}
	if mer == AM && tm.Hour == HoursPerDay/2 {
		tm.Hour = 0
	} else if mer == PM && tm.Hour != HoursPerDay/2 {
		tm.Hour += HoursPerDay / 2
	}

	// check for time overflow
	if TimeOverflows(tm.Hour, tm.Min, tm.Sec, *fsec) {
		return r, DtErrFieldOverflow
	}

	if fmask&DtkTimeM != DtkTimeM {
		return r, DtErrBadFormat
	}

	// If we had a full timezone spec, compute the offset (we could not do it before, because we may need
	// the date to resolve DST status).
	if namedTz != nil {
		// daylight savings time modifier disallowed with full TZ
		if fmask&DtkM(DTZMod) != 0 {
			return r, DtErrBadFormat
		}
		// if non-DST zone, we do not need to know the date
		if west, ok := namedTz.singleOffset(); ok {
			*tzp = west
		} else {
			// a date has to be specified
			if fmask&DtkDateM != DtkDateM {
				return r, DtErrBadFormat
			}
			*tzp, _ = namedTz.DetermineOffset(tm)
		}
	}

	// Likewise, if we had a dynamic timezone abbreviation, resolve it now.
	if abbrevTz != nil {
		// daylight savings time modifier but no standard timezone? then error
		if fmask&DtkM(DTZMod) != 0 {
			return r, DtErrBadFormat
		}
		var tmp Tm
		switch {
		case fmask&DtkDateM == 0:
			if !needTz {
				return r, 0
			}
			var f int64
			env.current(&tmp, &f, nil)
		case fmask&DtkDateM != DtkDateM:
			// a date has to be specified
			return r, DtErrBadFormat
		default:
			tmp.Year, tmp.Mon, tmp.Mday = tm.Year, tm.Mon, tm.Mday
		}
		tmp.Hour, tmp.Min, tmp.Sec = tm.Hour, tm.Min, tm.Sec
		*tzp = ResolveDynamicAbbrev(&tmp, abbrev, abbrevTz)
		tm.Isdst = tmp.Isdst
	}

	// timezone not specified? then use session timezone
	if fmask&DtkM(TZ) == 0 {
		// daylight savings time modifier but no standard timezone? then error
		if fmask&DtkM(DTZMod) != 0 {
			return r, DtErrBadFormat
		}
		var tmp Tm
		switch {
		case fmask&DtkDateM == 0:
			if !needTz {
				return r, 0
			}
			var f int64
			env.current(&tmp, &f, nil)
		case fmask&DtkDateM != DtkDateM:
			// a date has to be specified
			return r, DtErrBadFormat
		default:
			tmp.Year, tmp.Mon, tmp.Mday = tm.Year, tm.Mon, tm.Mday
		}
		tmp.Hour, tmp.Min, tmp.Sec = tm.Hour, tm.Min, tm.Sec
		*tzp, _ = env.Zone.DetermineOffset(&tmp)
		tm.Isdst = tmp.Isdst
	}
	return r, 0
}

// EncodeTimeOnly is EncodeTimeOnly (datetime.c:4434): a time of day as hh:mm:ss[.ffffff], followed by the
// offset tz in seconds west of Greenwich if printTz.
func EncodeTimeOnly(tm *Tm, fsec int64, printTz bool, tz, style int) string {
	b := appendZeroPad(nil, uint32(tm.Hour), 2)
	b = append(b, ':')
	b = appendZeroPad(b, uint32(tm.Min), 2)
	b = append(b, ':')
	b = AppendSeconds(b, tm.Sec, fsec, MaxTimePrecision, true)
	if printTz {
		b = AppendTimezone(b, tz, style)
	}
	return string(b)
}

// AdjustTimeForTypmod is AdjustTimeForTypmod (date.c:1710): it rounds a time of day in microseconds to
// the precision of the type modifier, away from zero at a tie. A typmod outside 0 to 6 leaves it alone.
func AdjustTimeForTypmod(t int64, typmod int32) int64 {
	if typmod < 0 || typmod > MaxTimePrecision {
		return t
	}
	if t >= 0 {
		return (t + timestampOffsets[typmod]) / timestampScales[typmod] * timestampScales[typmod]
	}
	return -((-t + timestampOffsets[typmod]) / timestampScales[typmod] * timestampScales[typmod])
}

// The stored form of a timetz (S1) is 12 bytes: the instant time + zone * 10^6 and then the zone, each as
// a big-endian integer with the sign bit flipped, so that comparing the bytes is timetz_cmp_internal
// (date.c:2508).

// TimeTzPack is the stored form of a timetz of time microseconds since midnight in zone zone seconds west
// of Greenwich.
func TimeTzPack(time int64, zone int32) []byte {
	b := binary.BigEndian.AppendUint64(nil, uint64(time+int64(zone)*UsecsPerSec)^1<<63)
	return binary.BigEndian.AppendUint32(b, uint32(zone)^1<<31)
}

// TimeTzUnpack reads the stored form of a timetz; ok is false if b is not 12 bytes.
func TimeTzUnpack(b []byte) (time int64, zone int32, ok bool) {
	if len(b) != 12 {
		return 0, 0, false
	}
	zone = int32(binary.BigEndian.Uint32(b[8:]) ^ 1<<31)
	time = int64(binary.BigEndian.Uint64(b)^1<<63) - int64(zone)*UsecsPerSec
	return time, zone, true
}

// ErrTimeRange is the error of a time that is not within 0 to 24 hours (date.c:1604).
func ErrTimeRange() *pgerr.Error {
	return pgerr.New(pgerr.DatetimeFieldOverflow, "time out of range")
}

// ErrTimeZoneDisplacement is the error of a timetz zone outside +-16 hours (date.c:2425).
func ErrTimeZoneDisplacement() *pgerr.Error {
	return pgerr.New(pgerr.InvalidTimeZoneDisplacementValue, "time zone displacement out of range")
}
