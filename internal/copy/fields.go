package copy

import (
	"bytes"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

// Field is one field of a line: NULL, or the de-escaped value.
type Field struct {
	Val  []byte
	Null bool
}

// Splitter cuts a line into fields (CopyReadAttributesText, copyfromparse.c:1580-1810).
type Splitter struct {
	delim  byte
	null   []byte
	buf    []byte
	fields []Field
}

// NewSplitter returns a Splitter for the delimiter and null marker of o.
func NewSplitter(o *Options) *Splitter {
	return &Splitter{delim: o.Delim, null: []byte(o.Null)}
}

// Split cuts line at the unescaped delimiters and de-escapes each field: \b \f \n \r \t \v, \ and up
// to three octal digits, \x and up to two hex digits, and any other character after a backslash is
// itself. A field whose raw text is the null marker is NULL: the comparison comes before de-escaping,
// so \N is NULL and \\N is not. A backslash at the end of the line is dropped, and then does not count
// in the comparison. A field with a byte 0 or a byte of 0x80 and above made by an escape is checked for
// UTF8. The line has at least one field. The fields are valid until the next call.
func (s *Splitter) Split(line []byte) ([]Field, error) {
	// The de-escaped fields are never longer than the line, so out never moves and the fields can
	// point into it.
	if cap(s.buf) < len(line) {
		s.buf = make([]byte, 0, len(line))
	}
	out := s.buf[:0]
	s.fields = s.fields[:0]
	cur := 0
	for {
		foundDelim, sawNonASCII := false, false
		start, outStart := cur, len(out)
		var end int
		for {
			end = cur
			if cur >= len(line) {
				break
			}
			c := line[cur]
			cur++
			if c == s.delim {
				foundDelim = true
				break
			}
			if c == '\\' {
				if cur >= len(line) {
					break
				}
				c = line[cur]
				cur++
				switch c {
				case '0', '1', '2', '3', '4', '5', '6', '7':
					val := int(c - '0')
					for n := 0; n < 2 && cur < len(line) && line[cur] >= '0' && line[cur] <= '7'; n++ {
						val = val<<3 + int(line[cur]-'0')
						cur++
					}
					c = byte(val)
					if c == 0 || c >= 0x80 {
						sawNonASCII = true
					}
				case 'x':
					if cur < len(line) && isHex(line[cur]) {
						val := hexValue(line[cur])
						cur++
						if cur < len(line) && isHex(line[cur]) {
							val = val<<4 + hexValue(line[cur])
							cur++
						}
						c = byte(val)
						if c == 0 || c >= 0x80 {
							sawNonASCII = true
						}
					}
				case 'b':
					c = '\b'
				case 'f':
					c = '\f'
				case 'n':
					c = '\n'
				case 'r':
					c = '\r'
				case 't':
					c = '\t'
				case 'v':
					c = '\v'
				}
			}
			out = append(out, c)
		}
		if bytes.Equal(line[start:end], s.null) {
			out = out[:outStart]
			s.fields = append(s.fields, Field{Null: true})
		} else {
			if sawNonASCII {
				if err := pgtypes.VerifyUTF8(string(out[outStart:])); err != nil {
					return nil, err
				}
			}
			s.fields = append(s.fields, Field{Val: out[outStart:len(out):len(out)]})
		}
		if !foundDelim {
			return s.fields, nil
		}
	}
}

func isHex(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F'
}

// hexValue is GetDecimalFromHex (copyfromparse.c:1566).
func hexValue(c byte) int {
	if c >= '0' && c <= '9' {
		return int(c - '0')
	}
	return int(c|0x20) - 'a' + 10
}

// CheckExtra is the first check of a line against the columns of the statement
// (CopyFromTextLikeOneRow, copyfromparse.c:931-935): n fields were read for ncols columns. PostgreSQL
// makes it before it converts any field.
func CheckExtra(n, ncols int) error {
	if ncols > 0 && n > ncols {
		return pgerr.New(pgerr.BadCopyFileFormat, "extra data after last expected column")
	}
	return nil
}

// CheckMissing is the second check (copyfromparse.c:945-950): n fields were read for the columns cols.
// PostgreSQL finds a missing field only when its loop gets to the column, after it has converted the
// fields before, so a bad value in an earlier column is the error of the line: call CheckMissing after
// converting the n fields that are there.
func CheckMissing(n int, cols []string) error {
	if n < len(cols) {
		return pgerr.New(pgerr.BadCopyFileFormat, "missing data for column \"%s\"", cols[n])
	}
	return nil
}

// CheckHeader is the check of HEADER MATCH (copyfromparse.c:787-826): the fields of the header line
// must be the names of cols.
func (o *Options) CheckHeader(fields []Field, cols []string) error {
	if len(fields) != len(cols) {
		return pgerr.New(pgerr.BadCopyFileFormat, "wrong number of fields in header line: got %d, expected %d", len(fields), len(cols))
	}
	for i, f := range fields {
		if f.Null {
			return pgerr.New(pgerr.BadCopyFileFormat, "column name mismatch in header line field %d: got null value (\"%s\"), expected \"%s\"", i+1, o.Null, cols[i])
		}
		if string(f.Val) != cols[i] {
			return pgerr.New(pgerr.BadCopyFileFormat, "column name mismatch in header line field %d: got \"%s\", expected \"%s\"", i+1, f.Val, cols[i])
		}
	}
	return nil
}
