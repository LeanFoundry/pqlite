package pgfmt

import (
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgdt"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// The inputs and errors are those of the datetime methods of jsonpath in expected/jsonb_jsonpath.out of
// PostgreSQL 18.7 (the standard mode of the formats) and of tests/golden/types/json/jsonpath_datetime.out.
func TestParseDatetimeStd(t *testing.T) {
	for _, c := range []struct {
		format, in string
		kind       DatetimeKind
		value      int64
		tz         int
		err        string // the message of the error; "format:" before it for one of the format
	}{
		{"dd-mm-yyyy", "10-03-2017", DatetimeDate, 6278, 0, ""},
		{"dd-mm-yyyy HH24:MI", "10-03-2017 12:34", DatetimeTimestamp, 6278*86400e6 + (12*60+34)*60e6, 0, ""},
		{"HH24:MI:SS", "12:34:56", DatetimeTime, (12*3600 + 34*60 + 56) * 1e6, 0, ""},
		// the zone is seconds west of Greenwich: +05:20 is -19200
		{"HH24:MI:SS TZH:TZM", "12:34:56 +05:20", DatetimeTimeTz, (12*3600 + 34*60 + 56) * 1e6, -(5*3600 + 20*60), ""},
		{"dd-mm-yyyy HH24:MI TZH:TZM", "10-03-2017 12:34 +05:20", DatetimeTimestampTz, 6278*86400e6 + (12*60+34)*60e6 + (5*3600+20*60)*-1e6, -(5*3600 + 20*60), ""},
		{"dd-mm-yyyy HH24:MI TZH", "10-03-2017 12:34 -05", DatetimeTimestampTz, 6278*86400e6 + (12*60+34)*60e6 + 5*3600e6, 5 * 3600, ""},
		{`dd-mm-yyyy"T"HH24:MI:SS`, "10-03-2017T12:34:56", DatetimeTimestamp, 6278*86400e6 + (12*3600+34*60+56)*1e6, 0, ""},
		// HH24:MI:SS.US reads the fraction
		{"HH24:MI:SS.US", "12:34:56.789", DatetimeTime, (12*3600+34*60+56)*1e6 + 789000, 0, ""},
		// FF2 sets the precision, which rounds the fraction that the last pattern reads whole
		{"HH24:MI:SS.FF2", "12:34:56.789", DatetimeTime, (12*3600+34*60+56)*1e6 + 790000, 0, ""},

		{`dd-mm-yyyy"T"HH24:MI:SS`, "10-03-2017t12:34:56", 0, 0, 0, `unmatched format character "T"`},
		{"dd-mm-yyyy", "10-03-2017 12:34", 0, 0, 0, "trailing characters remain in input string after datetime format"},
		{"dd-mm-yyyy HH24:MI", "10-03-2017", 0, 0, 0, "input string is too short for datetime format"},
		{"dd-mm-yyyy", "10/03/2017", 0, 0, 0, `unmatched format separator "-"`},
		{"dd mm", "10-03", 0, 0, 0, `unmatched format separator " "`},
		{"HH24", "aaaa", 0, 0, 0, `invalid value "aa" for "HH24"`},
		{"aaa", "12:34", 0, 0, 0, `format:invalid datetime format separator: "a"`},
		{"HH24:MI_SS", "12:34", 0, 0, 0, `format:invalid datetime format separator: "_"`},
		{"yyyy-mm-dd TZH", "2017-03-10 +05", 0, 0, 0, "datetime format is zoned but not timed"},
		{"TZH", "+05", 0, 0, 0, "datetime format is not dated and not timed"},
		{"", "2017-03-10", 0, 0, 0, "datetime format is not dated and not timed"}, // an empty format reads nothing
		{"HH24:MI", "24:00", 0, 0, 0, `date/time field value out of range: "24:00"`},
		{"yyyy-mm-dd", "2017-02-30", 0, 0, 0, `date/time field value out of range: "2017-02-30"`},
	} {
		nodes, err := ParseDatetimeFormat(c.format, true)
		if err == nil {
			var got Datetime
			got, err = ParseDatetime(c.in, nodes, true, pgdt.UTC, "")
			if err == nil && c.err == "" {
				if got != (Datetime{c.kind, c.value, c.tz}) {
					t.Errorf("%q %q: got %+v, want kind %d value %d tz %d", c.format, c.in, got, c.kind, c.value, c.tz)
				}
				continue
			}
		} else {
			err = &formatErr{err}
		}
		want := c.err
		if len(want) > 7 && want[:7] == "format:" {
			want = "format:" + want[7:]
		}
		got := ""
		if pe, ok := err.(*pgerr.Error); ok {
			got = pe.Message
		} else if fe, ok := err.(*formatErr); ok {
			got = "format:" + fe.err.(*pgerr.Error).Message
		}
		if got != want {
			t.Errorf("%q %q: error %q, want %q", c.format, c.in, got, want)
		}
	}
}

// formatErr marks an error of ParseDatetimeFormat in the table of the test.
type formatErr struct{ err error }

func (e *formatErr) Error() string { return e.err.Error() }

// A format that the standard mode refuses is fine for the other mode.
func TestParseDatetimeFormatModes(t *testing.T) {
	if _, err := ParseDatetimeFormat("YYYY_MM", false); err != nil {
		t.Errorf("non-standard mode: %v", err)
	}
	if _, err := ParseDatetimeFormat("YYYY_MM", true); err == nil {
		t.Errorf("standard mode accepted _")
	}
	for fmt, want := range map[string]bool{"HH24:MI TZH": true, "HH24:MI": false, "TZ": true, "yyyy-mm-dd": false} {
		got, err := DatetimeFormatHasTZ(fmt)
		if err != nil || got != want {
			t.Errorf("DatetimeFormatHasTZ(%q) = %v, %v; want %v", fmt, got, err, want)
		}
	}
}
