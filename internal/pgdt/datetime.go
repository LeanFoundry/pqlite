package pgdt

import "strings"

// DateTimeEnv is the session state that DecodeDateTime reads.
type DateTimeEnv struct {
	DateOrder int    // the field order of DateStyle
	Zone      *Zone  // session_timezone
	Abbrevs   string // timezone_abbreviations
	Clock     *Clock // for now, today, tomorrow and yesterday; nil takes the current time
}

// DateTimeFields is what DecodeDateTime returns: the dtype, the fields, the fractional seconds and the
// offset of the time zone in seconds west of Greenwich.
type DateTimeFields struct {
	Dtype int // DtkDate, or DtkEpoch, DtkLate or DtkEarly for the special values
	Tm    Tm
	Fsec  int64
	Tz    int
}

// current is GetCurrentTimeUsec (datetime.c:365) in the zone of the session: the transaction start.
func (env *DateTimeEnv) current(tm *Tm, fsec *int64, tzp *int) {
	cur := Now()
	if env.Clock != nil {
		cur = env.Clock.Xact
		env.Clock.Used = true
	}
	*tm, *fsec, _ = Timestamp2Tm(cur, env.Zone)
	if tzp != nil {
		*tzp = -tm.GmtOff
	}
}

// DecodeDateTime is DecodeDateTime (datetime.c:997): it interprets the fields of ParseDateTime as a date
// and time of the types date, timestamp and timestamptz, which all pass an offset pointer. It returns
// dterr 0 if okay, a DTERR code if bogus input is detected, or 1 for the input of a time without a date;
// the callers treat 1 as a bad format. extra is filled as needed.
//
// pg_tzset (pgtz.c:239) is LookupZone.
//
// Where C writes a NUL into a field and reads the field again, the shortened field is passed.
// Deviation: tzp is never NULL, so those checks are left out.
func DecodeDateTime(field []string, ftype []int, env *DateTimeEnv, extra *DateTimeErrorExtra) (r DateTimeFields, dterr int) {
	var (
		fmask, tmask, typ int
		ptype             int // "prefix type" for ISO and Julian formats
		val               int
		valtz             *Zone
		mer               = HR24
		haveTextMonth     bool
		isjulian          bool
		is2digits         bool
		bc                bool
		namedTz           *Zone
		abbrevTz          *Zone // the zone of a dynamic abbreviation, resolved when the date is known
		abbrev            string
	)
	tm, fsec, tzp := &r.Tm, &r.Fsec, &r.Tz

	// We'll insist on at least all of the date fields, but initialize the remaining fields in case they
	// are not set later...
	r.Dtype = DtkDate
	tm.Hour, tm.Min, tm.Sec = 0, 0, 0
	*fsec = 0
	// don't know daylight savings time status apriori
	tm.Isdst = -1
	*tzp = 0

	for i := range field {
		switch ftype[i] {
		case DtkDate:
			// Integral julian day with attached time zone? All other forms with JD will be separated into
			// distinct fields, so we handle just this case here.
			if ptype == DtkJulian {
				jday, n, erange := strtoint(field[i])
				if erange || jday < 0 {
					return r, DtErrFieldOverflow
				}
				tm.Year, tm.Mon, tm.Mday = J2Date(jday)
				isjulian = true

				// Get the time zone from the end of the string
				*tzp, dterr = DecodeTimezone(field[i][n:])
				if dterr != 0 {
					return r, dterr
				}
				tmask = DtkDateM | DtkTimeM | DtkM(TZ)
				ptype = 0
				break
			}
			// Already have a date? Then this might be a time zone name with embedded punctuation (e.g.
			// "America/New_York") or a run-together time with trailing time zone (e.g. hhmmss-zz).
			//
			// We consider it a time zone if we already have month & day. This is to allow the form "mmm dd
			// hhmmss tz year", which we've historically accepted.
			if ptype != 0 || fmask&(DtkM(Month)|DtkM(Day)) == DtkM(Month)|DtkM(Day) {
				if ptype != 0 || (field[i] != "" && isDigit(field[i][0])) {
					// Allow a preceding "t" field, but no other units.
					if ptype != 0 {
						// Sanity check; should not fail this test
						if ptype != DtkTime {
							return r, DtErrBadFormat
						}
						ptype = 0
					}
					// Starts with a digit but we already have a time field? Then we are in trouble with a
					// date and time already...
					if fmask&DtkTimeM == DtkTimeM {
						return r, DtErrBadFormat
					}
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
					tmask, ret = DecodeNumberField(cp, field[i][:cp], fmask, tm, fsec, &is2digits)
					if ret < 0 {
						return r, ret
					}
					// modify tmask after returning from DecodeNumberField()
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
			} else {
				tmask, dterr = DecodeDate(field[i], fmask, &is2digits, tm, env.DateOrder)
				if dterr != 0 {
					return r, dterr
				}
			}

		case DtkTime:
			// This might be an ISO time following a "t" field.
			if ptype != 0 {
				// Sanity check; should not fail this test
				if ptype != DtkTime {
					return r, DtErrBadFormat
				}
				ptype = 0
			}
			tmask, *fsec, dterr = DecodeTime(field[i], fmask, IntervalFullRange, tm)
			if dterr != 0 {
				return r, dterr
			}
			// check for time overflow
			if TimeOverflows(tm.Hour, tm.Min, tm.Sec, *fsec) {
				return r, DtErrFieldOverflow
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

					// fractional Julian Day?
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
				case cp >= 0 && fmask&DtkDateM == 0:
					// Embedded decimal and no date yet?
					tmask, dterr = DecodeDate(field[i], fmask, &is2digits, tm, env.DateOrder)
					if dterr != 0 {
						return r, dterr
					}
				case cp >= 0 && cp > 2:
					// embedded decimal and several digits before? Interpret as a concatenated date or
					// time. Set the type field to allow decoding other fields later. Example: 20011223 or
					// 040506
					var ret int
					tmask, ret = DecodeNumberField(flen, field[i], fmask, tm, fsec, &is2digits)
					if ret < 0 {
						return r, ret
					}
				case flen >= 6 && (fmask&DtkDateM == 0 || fmask&DtkTimeM == 0):
					// Is this a YMD or HMS specification, or a year number? YMD and HMS are required to be
					// six digits or more, so if it is 5 digits, it is a year. If it is six or more digits,
					// we assume it is YMD or HMS unless no date and no time values have been specified.
					// This forces 6+ digit years to be at the end of the string, or to use the ISO date
					// specification.
					var ret int
					tmask, ret = DecodeNumberField(flen, field[i], fmask, tm, fsec, &is2digits)
					if ret < 0 {
						return r, ret
					}
				default:
					// otherwise it is a single date/time field...
					tmask, dterr = DecodeNumber(flen, field[i], haveTextMonth, fmask, tm, fsec, &is2digits, env.DateOrder)
					if dterr != 0 {
						return r, dterr
					}
				}
			}

		case DtkString, DtkSpecial:
			// timezone abbrevs take precedence over built-in tokens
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
					tmask = DtkDateM | DtkTimeM | DtkM(TZ)
					r.Dtype = DtkDate
					env.current(tm, fsec, tzp)
				case DtkYesterday, DtkToday, DtkTomorrow:
					tmask = DtkDateM
					r.Dtype = DtkDate
					var cur Tm
					var f int64
					env.current(&cur, &f, nil)
					day := Date2J(cur.Year, cur.Mon, cur.Mday)
					switch val {
					case DtkYesterday:
						day--
					case DtkTomorrow:
						day++
					}
					tm.Year, tm.Mon, tm.Mday = J2Date(day)
				case DtkZulu:
					tmask = DtkTimeM | DtkM(TZ)
					r.Dtype = DtkDate
					tm.Hour, tm.Min, tm.Sec = 0, 0, 0
					*tzp = 0
				case DtkEpoch, DtkLate, DtkEarly:
					tmask = DtkDateM | DtkTimeM | DtkM(TZ)
					r.Dtype = val
					// caller ignores tm for these dtype codes
				default:
					panic("unrecognized RESERV datetime token")
				}
			case Month:
				// already have a (numeric) month? then see if we can substitute...
				if fmask&DtkM(Month) != 0 && !haveTextMonth && fmask&DtkM(Day) == 0 && tm.Mon >= 1 && tm.Mon <= 31 {
					tm.Mday = tm.Mon
					tmask = DtkM(Day)
				}
				haveTextMonth = true
				tm.Mon = val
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
			case DOW:
				tm.Wday = val
			case Units:
				tmask = 0
				// reject consecutive unhandled units
				if ptype != 0 {
					return r, DtErrBadFormat
				}
				ptype = val
			case ISOTime:
				// This is a filler field "t" indicating that the next field is time. Try to verify that this
				// is sensible.
				tmask = 0
				// No preceding date? Then quit...
				if fmask&DtkDateM != DtkDateM {
					return r, DtErrBadFormat
				}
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

	// do additional checking for normal date specs (but not "infinity" etc)
	if r.Dtype == DtkDate {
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

		// check for incomplete input
		if fmask&DtkDateM != DtkDateM {
			if fmask&DtkTimeM == DtkTimeM {
				return r, 1
			}
			return r, DtErrBadFormat
		}

		// If we had a full timezone spec, compute the offset (we could not do it before, because we need the
		// date to resolve DST status).
		if namedTz != nil {
			// daylight savings time modifier disallowed with full TZ
			if fmask&DtkM(DTZMod) != 0 {
				return r, DtErrBadFormat
			}
			*tzp, _ = namedTz.DetermineOffset(tm)
		}

		// Likewise, if we had a dynamic timezone abbreviation, resolve it now.
		if abbrevTz != nil {
			// daylight savings time modifier disallowed with dynamic TZ
			if fmask&DtkM(DTZMod) != 0 {
				return r, DtErrBadFormat
			}
			*tzp = ResolveDynamicAbbrev(tm, abbrev, abbrevTz)
		}

		// timezone not specified? then use session timezone
		if fmask&DtkM(TZ) == 0 {
			// daylight savings time modifier but no standard timezone? then error
			if fmask&DtkM(DTZMod) != 0 {
				return r, DtErrBadFormat
			}
			*tzp, _ = env.Zone.DetermineOffset(tm)
		}
	}
	return r, 0
}
