package pgdt

// The C character classes, for the bytes of an input string. Bytes above 127 belong to none of
// them, as in a UTF-8 database.
func isDigit(c byte) bool { return '0' <= c && c <= '9' }
func isAlpha(c byte) bool { return 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' }
func isAlnum(c byte) bool { return isDigit(c) || isAlpha(c) }
func isSpace(c byte) bool { return c == ' ' || '\t' <= c && c <= '\r' }
func isPunct(c byte) bool { return 0x21 <= c && c <= 0x7e && !isAlnum(c) }

// pgTolower is pg_tolower: ASCII only.
func pgTolower(c byte) byte {
	if 'A' <= c && c <= 'Z' {
		return c + 'a' - 'A'
	}
	return c
}

// ParseDateTime is ParseDateTime (datetime.c:773): it breaks a string into tokens based on a
// date/time context. It returns dterr 0 if successful, a DTERR code if bogus input is detected.
//
// buflen is the size of the C work buffer, which limits the total length of the fields, and
// maxfields the number of fields. The fields come back as separate strings, any text converted to
// lower case, with their types:
//
//	DtkNumber - digits and (possibly) a decimal point
//	DtkDate - digits and two delimiters, or digits and text
//	DtkTime - digits, colon delimiters, and possibly a decimal point
//	DtkString - text (no digits or punctuation)
//	DtkSpecial - leading "+" or "-" followed by text
//	DtkTZ - leading "+" or "-" followed by digits (also eats ':', '.', '-')
//
// Some field types can hold unexpected items: DtkNumber can hold date fields (yy.ddd), DtkString
// can hold months (January) and time zones (PST), DtkDate can hold time zone names
// (America/New_York, GMT-8).
//
// Deviation: C returns at the first character that does not fit the buffer; here the character is
// left out and the parse goes on, and the result is the same DTERR_BAD_FORMAT at the end, which is
// the only error that ParseDateTime has.
func ParseDateTime(timestr string, buflen, maxfields int) (field []string, ftype []int, dterr int) {
	var buf []byte // workbuf, each field NUL-terminated
	full := false
	cp := 0
	peek := func() byte {
		if cp < len(timestr) {
			return timestr[cp]
		}
		return 0
	}
	// APPEND_CHAR: the character at cp goes to the buffer, converted by conv, unless there is no
	// space left for it and a terminating NUL.
	appendCh := func(conv func(byte) byte) {
		if len(buf)+1 >= buflen {
			full = true
		} else {
			buf = append(buf, conv(peek()))
		}
		cp++
	}
	same := func(c byte) byte { return c }

	// outer loop through fields
	for peek() != 0 {
		// Ignore spaces between fields
		if isSpace(peek()) {
			cp++
			continue
		}

		// Record start of current field
		if len(field) >= maxfields {
			return nil, nil, DtErrBadFormat
		}
		start := len(buf)
		var ft int

		switch c := peek(); {
		// leading digit? then date or time
		case isDigit(c):
			appendCh(same)
			for isDigit(peek()) {
				appendCh(same)
			}

			if peek() == ':' { // time field?
				ft = DtkTime
				appendCh(same)
				for isDigit(peek()) || peek() == ':' || peek() == '.' {
					appendCh(same)
				}
			} else if peek() == '-' || peek() == '/' || peek() == '.' {
				// date field? allow embedded text month
				// save delimiting character to use later
				delim := peek()

				appendCh(same)
				// second field is all digits? then no embedded text month
				if isDigit(peek()) {
					if delim == '.' {
						ft = DtkNumber
					} else {
						ft = DtkDate
					}
					for isDigit(peek()) {
						appendCh(same)
					}

					// insist that the delimiters match to get a three-field date.
					if peek() == delim {
						ft = DtkDate
						appendCh(same)
						for isDigit(peek()) || peek() == delim {
							appendCh(same)
						}
					}
				} else {
					ft = DtkDate
					for isAlnum(peek()) || peek() == delim {
						appendCh(pgTolower)
					}
				}
			} else {
				// otherwise, number only and will determine year, month, day, or concatenated
				// fields later...
				ft = DtkNumber
			}

		// Leading decimal point? Then fractional seconds...
		case c == '.':
			appendCh(same)
			for isDigit(peek()) {
				appendCh(same)
			}
			ft = DtkNumber

		// text? then date string, month, day of week, special, or timezone
		case isAlpha(c):
			ft = DtkString
			appendCh(pgTolower)
			for isAlpha(peek()) {
				appendCh(pgTolower)
			}

			// Dates can have embedded '-', '/', or '.' separators.  It could also be a timezone name
			// containing embedded '/', '+', '-', '_', or ':' (but '_' or ':' can't be the first
			// punctuation). If the next character is a digit or '+', we need to check whether what we
			// have so far is a recognized non-timezone keyword --- if so, don't believe that this is
			// the start of a timezone.
			isDate := false
			if peek() == '-' || peek() == '/' || peek() == '.' {
				isDate = true
			} else if peek() == '+' || isDigit(peek()) {
				// we need search only the core token table, not TZ names
				if datebsearch(string(buf[start:]), datetktbl) == nil {
					isDate = true
				}
			}
			if isDate {
				ft = DtkDate
				for {
					appendCh(pgTolower)
					if c := peek(); !(c == '+' || c == '-' || c == '/' || c == '_' || c == '.' || c == ':' || isAlnum(c)) {
						break
					}
				}
			}

		// sign? then special or numeric timezone
		case c == '+' || c == '-':
			appendCh(same)
			// soak up leading whitespace
			for isSpace(peek()) {
				cp++
			}
			if isDigit(peek()) {
				// numeric timezone?
				// note that "DtkTZ" could also be a signed float or yyyy-mm
				ft = DtkTZ
				appendCh(same)
				for isDigit(peek()) || peek() == ':' || peek() == '.' || peek() == '-' {
					appendCh(same)
				}
			} else if isAlpha(peek()) {
				// special?
				ft = DtkSpecial
				appendCh(pgTolower)
				for isAlpha(peek()) {
					appendCh(pgTolower)
				}
			} else {
				// otherwise something wrong...
				return nil, nil, DtErrBadFormat
			}

		// ignore other punctuation but use as delimiter
		case isPunct(c):
			cp++
			continue

		// otherwise, something is not right...
		default:
			return nil, nil, DtErrBadFormat
		}

		// force in a delimiter after each field
		field = append(field, string(buf[start:]))
		ftype = append(ftype, ft)
		buf = append(buf, 0)
	}
	if full {
		return nil, nil, DtErrBadFormat
	}
	return field, ftype, 0
}
