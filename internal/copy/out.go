package copy

// AppendField appends s escaped for COPY TO (CopyAttributeOutText, copyto.c:1152-1243): \b \f \n \r \t
// \v as backslash and a letter, any other byte below 0x20 as it is, and the delimiter and the
// backslash after a backslash. It stops at a byte 0, as the C string that PostgreSQL passes does.
func (o *Options) AppendField(dst, s []byte) []byte {
	start, end := 0, len(s)
	for i := 0; i < end; i++ {
		c := s[i]
		if c == 0 {
			end = i
			break
		}
		switch {
		case c < 0x20:
			var esc byte
			switch c {
			case '\b':
				esc = 'b'
			case '\f':
				esc = 'f'
			case '\n':
				esc = 'n'
			case '\r':
				esc = 'r'
			case '\t':
				esc = 't'
			case '\v':
				esc = 'v'
			default:
				if c != o.Delim {
					continue
				}
				// A delimiter below 0x20 is backslashed as it is.
				esc = c
			}
			dst = append(append(dst, s[start:i]...), '\\', esc)
			start = i + 1
		case c == '\\' || c == o.Delim:
			dst = append(append(dst, s[start:i]...), '\\')
			start = i
		}
	}
	return append(dst, s[start:end]...)
}

func indexZero(s []byte) int {
	for i, c := range s {
		if c == 0 {
			return i
		}
	}
	return -1
}

// AppendRow appends one row for COPY TO (CopyToTextLikeOneRow, copyto.c:253-290): the fields escaped
// and separated by the delimiter, a nil field as the null marker, and a newline. A field that is not
// NULL must not be nil, even when it is empty.
func (o *Options) AppendRow(dst []byte, row [][]byte) []byte {
	for i, f := range row {
		if i > 0 {
			dst = append(dst, o.Delim)
		}
		if f == nil {
			dst = append(dst, o.Null...)
		} else {
			dst = o.AppendField(dst, f)
		}
	}
	return append(dst, '\n')
}

// AppendHeader appends the header line of COPY TO (CopyToTextLikeStart, copyto.c:190-226): the column
// names escaped like fields.
func (o *Options) AppendHeader(dst []byte, names []string) []byte {
	for i, n := range names {
		if i > 0 {
			dst = append(dst, o.Delim)
		}
		dst = o.AppendField(dst, []byte(n))
	}
	return append(dst, '\n')
}
