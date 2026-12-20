package pgdt

import (
	"encoding/hex"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// TestDeltaTokenTable is CheckDateTokenTable (datetime.c:4901) for deltatktbl: strictly ordered, in lower
// case, and its tokens fit TokMaxLen.
func TestDeltaTokenTable(t *testing.T) {
	for i, e := range deltatktbl {
		if len(e.token) > TokMaxLen || e.token != strings.ToLower(e.token) {
			t.Errorf("token %q is too long or not in lower case", e.token)
		}
		if i > 0 && strncmp(deltatktbl[i-1].token, e.token, TokMaxLen) >= 0 {
			t.Errorf("token %q is not ordered after %q", e.token, deltatktbl[i-1].token)
		}
	}
	if len(deltatktbl) != 61 {
		t.Errorf("%d tokens, datetime.c has 61", len(deltatktbl))
	}
}

func TestDecodeUnits(t *testing.T) {
	for _, c := range []struct {
		token    string
		typ, val int
	}{
		{"days", Units, DtkDay},
		{"microseconds", Units, DtkMicrosec}, // cut to "microsecon"
		{"millisecondsxyz", Units, DtkMillisec},
		{"ago", Ago, 0},
		{"@", IgnoreDTF, 0},
		{"decs", Units, DtkDecade},
		{"timezone_h", Units, DtkTZHour},
		{"infinity", UnknownField, 0},
		{"", UnknownField, 0},
	} {
		if typ, val := DecodeUnits(c.token); typ != c.typ || val != c.val {
			t.Errorf("DecodeUnits(%q) = %d %d, want %d %d", c.token, typ, val, c.typ, c.val)
		}
	}
}

// intervalCorpusTypmod is the typmod of a corpus row.
func intervalCorpusTypmod(t *testing.T, s string) int32 {
	t.Helper()
	v, err := strconv.ParseInt(s, 10, 32)
	if err != nil {
		t.Fatalf("typmod %q: %v", s, err)
	}
	return int32(v)
}

// TestCorpusInterval runs every interval row of the blocks core and style of the corpus through
// IntervalIn and compares the send bytes of the reference server, or its error code and message, exactly;
// it prints the bytes with IntervalOut in the IntervalStyle of the row and compares the recorded text;
// and it reads the bytes back with IntervalRecv, for the typmod of the row and for none.
func TestCorpusInterval(t *testing.T) {
	counts := map[string]int{}
	failed := 0
	fail := func(format string, args ...any) {
		if failed++; failed <= 30 {
			t.Errorf(format, args...)
		}
	}
	rows := readCorpus(t, []string{"core", "style"}, []string{"interval"})
	for _, r := range rows {
		typmod := intervalCorpusTypmod(t, r.typmod)
		style := IntervalStyleOf(r.intervalstyle)
		if r.intervalstyle != [...]string{"postgres", "postgres_verbose", "sql_standard", "iso_8601"}[style] {
			t.Fatalf("interval style %q of the corpus is not known", r.intervalstyle)
		}
		got, err := IntervalIn(r.input, typmod, style)
		if !r.ok {
			if err == nil || err.Code != r.sqlstate || err.Message != r.msg {
				fail("%s %q (typmod %d, %s): got %v %v, recorded error %s %s", r.block, r.input, typmod, r.intervalstyle, got, err, r.sqlstate, r.msg)
				continue
			}
			counts["err "+r.block]++
			continue
		}
		if err != nil || !slices.Equal(IntervalSend(got), r.send) {
			fail("%s %q (typmod %d, %s): got %x %v, recorded %x", r.block, r.input, typmod, r.intervalstyle, IntervalSend(got), err, r.send)
			continue
		}
		counts["in "+r.block]++
		back, err := IntervalRecv(r.send, -1)
		if err != nil || back != got {
			fail("%s %q: recv of %x = %v %v", r.block, r.input, r.send, back, err)
			continue
		}
		if again, err := IntervalRecv(r.send, typmod); err != nil || again != got {
			fail("%s %q: recv of %x with typmod %d = %v %v", r.block, r.input, r.send, typmod, again, err)
			continue
		}
		if out := IntervalOut(back, style); out != r.output {
			fail("%s %x (%s): out %q, recorded %q", r.block, r.send, r.intervalstyle, out, r.output)
			continue
		}
		counts["out "+r.block]++
	}
	t.Logf("%d rows %v", len(rows), counts)
	want := map[string]int{"in core": 699, "out core": 699, "err core": 168, "in style": 1376, "out style": 1376, "err style": 4}
	if !maps.Equal(counts, want) {
		t.Errorf("rows covered %v, want %v", counts, want)
	}
}

// ivl builds an Interval from the months, days and microseconds.
func ivl(month, day int32, time int64) Interval { return Interval{Time: time, Day: day, Month: month} }

// TestIntervalIn is interval_in on inputs that the corpus does not hold: the edges of ParseFraction and of
// ParseISO8601Number, the overflow of every field, and the paths of DecodeInterval that only some forms
// take. Each row was run on the reference server (PostgreSQL 18.7).
func TestIntervalIn(t *testing.T) {
	const day = UsecsPerDay
	for _, c := range []struct {
		in    string
		style int
		want  Interval
		err   string // sqlstate and message, "" for none
	}{
		// ParseFraction: a lone "." is zero, the fraction rounds away from zero at a half
		{"1. day", IntstylePostgres, ivl(0, 1, 0), ""},
		{"1.5 day", IntstylePostgres, ivl(0, 1, day/2), ""},
		{"-1.5 day", IntstylePostgres, ivl(0, -1, -day/2), ""},
		{".5 sec", IntstylePostgres, ivl(0, 0, 500000), ""},
		{"0.0000005 sec", IntstylePostgres, ivl(0, 0, 0), ""}, // 0.5 is not above the half
		{"0.0000006 sec", IntstylePostgres, ivl(0, 0, 1), ""},
		{"-0.0000006 sec", IntstylePostgres, ivl(0, 0, -1), ""},
		{"0.0000004999 sec", IntstylePostgres, ivl(0, 0, 0), ""},
		{"1.5 mon", IntstylePostgres, ivl(1, 15, 0), ""},
		{"1.5 year", IntstylePostgres, ivl(18, 0, 0), ""},
		{"0.04 year", IntstylePostgres, ivl(0, 0, 0), ""},
		{"0.05 year", IntstylePostgres, ivl(1, 0, 0), ""},
		{"1.5 week", IntstylePostgres, ivl(0, 10, 12*UsecsPerHour), ""},
		{"1.25 decade", IntstylePostgres, ivl(150, 0, 0), ""},
		{"0.5 century", IntstylePostgres, ivl(600, 0, 0), ""},
		{"0.001 millennium", IntstylePostgres, ivl(12, 0, 0), ""},
		{"1.5.5 day", IntstylePostgres, Interval{}, "22007 invalid input syntax for type interval: \"1.5.5 day\""},
		// units: the value attaches to the unit that follows it, "d" and "m" are short forms, "@" is ignored
		{"@ 1 d 2 m", IntstylePostgres, ivl(0, 1, 2*UsecsPerMinute), ""},
		{"1 usec 1 msec", IntstylePostgres, ivl(0, 0, 1001), ""},
		{"1 qtr", IntstylePostgres, Interval{}, "22007 invalid input syntax for type interval: \"1 qtr\""},
		{"1 day ago", IntstylePostgres, ivl(0, -1, 0), ""},
		{"1 day 2 hours ago", IntstylePostgres, ivl(0, -1, -2*UsecsPerHour), ""},
		{"ago 1 day", IntstylePostgres, Interval{}, "22007 invalid input syntax for type interval: \"ago 1 day\""},
		{"1 sec 2", IntstylePostgres, Interval{}, "22007 invalid input syntax for type interval: \"1 sec 2\""},
		{"1 day 2", IntstylePostgres, ivl(0, 1, 2*UsecsPerSec), ""}, // a number with no unit is seconds
		{"1 day 02:03", IntstylePostgres, ivl(0, 1, 2*UsecsPerHour+3*UsecsPerMinute), ""},
		{"1 +02:03", IntstylePostgres, ivl(0, 1, 2*UsecsPerHour+3*UsecsPerMinute), ""},
		{"1 -02:03", IntstylePostgres, ivl(0, 1, -2*UsecsPerHour-3*UsecsPerMinute), ""},
		{"02:03.5", IntstylePostgres, ivl(0, 0, 2*UsecsPerMinute+3500000), ""},
		{"1-2", IntstylePostgres, ivl(14, 0, 0), ""},
		{"-1-2", IntstylePostgres, ivl(-14, 0, 0), ""},
		{"1-12", IntstylePostgres, Interval{}, "22015 interval field value out of range: \"1-12\""},
		{"1-2-3", IntstylePostgres, Interval{}, "22007 invalid input syntax for type interval: \"1-2-3\""},
		// SQL standard: the leading sign applies to all fields unless another sign is explicit
		{"-1 2:03:04", IntstyleSQLStandard, ivl(0, -1, -(2*UsecsPerHour + 3*UsecsPerMinute + 4*UsecsPerSec)), ""},
		{"-1 2:03:04", IntstylePostgres, ivl(0, -1, 2*UsecsPerHour+3*UsecsPerMinute+4*UsecsPerSec), ""},
		{"-1 +2:03:04", IntstyleSQLStandard, ivl(0, -1, 2*UsecsPerHour+3*UsecsPerMinute+4*UsecsPerSec), ""},
		{"-1-2", IntstyleSQLStandard, ivl(-14, 0, 0), ""},
		// infinity
		{"infinity", IntstylePostgres, IntervalNoEnd, ""},
		{"-infinity", IntstylePostgres, IntervalNoBegin, ""},
		{"+infinity", IntstylePostgres, IntervalNoEnd, ""},
		{"infinity ago", IntstylePostgres, Interval{}, "22007 invalid input syntax for type interval: \"infinity ago\""},
		{"1 day infinity", IntstylePostgres, Interval{}, "22007 invalid input syntax for type interval: \"1 day infinity\""},
		{"epoch", IntstylePostgres, Interval{}, "22007 invalid input syntax for type interval: \"epoch\""},
		// overflow of each field
		{"2147483647 day", IntstylePostgres, ivl(0, math.MaxInt32, 0), ""},
		{"2147483648 day", IntstylePostgres, Interval{}, "22015 interval field value out of range: \"2147483648 day\""},
		{"1 day 2147483647 day", IntstylePostgres, Interval{}, "22015 interval field value out of range: \"1 day 2147483647 day\""},
		{"2147483647 day 1 week", IntstylePostgres, Interval{}, "22015 interval field value out of range: \"2147483647 day 1 week\""},
		{"2147483647 mon", IntstylePostgres, ivl(math.MaxInt32, 0, 0), ""},
		{"2147483647 mon 1 year", IntstylePostgres, Interval{}, "22008 interval out of range"},
		{"-2147483648 mon", IntstylePostgres, ivl(math.MinInt32, 0, 0), ""},
		{"178956970 year 7 mon", IntstylePostgres, ivl(math.MaxInt32, 0, 0), ""},
		{"178956970 year 8 mon", IntstylePostgres, Interval{}, "22008 interval out of range"},
		{"9223372036854775807 usec", IntstylePostgres, ivl(0, 0, math.MaxInt64), ""},
		{"9223372036854775807 usec 1 usec", IntstylePostgres, Interval{}, "22015 interval field value out of range: \"9223372036854775807 usec 1 usec\""},
		{"9223372036854775807 usec 1 msec", IntstylePostgres, Interval{}, "22015 interval field value out of range: \"9223372036854775807 usec 1 msec\""},
		{"9223372036854775808 usec", IntstylePostgres, Interval{}, "22015 interval field value out of range: \"9223372036854775808 usec\""},
		{"2562047788 hour 54.775807 sec", IntstylePostgres, ivl(0, 0, math.MaxInt64), ""},
		{"2562047788 hour 54.775808 sec", IntstylePostgres, Interval{}, "22015 interval field value out of range: \"2562047788 hour 54.775808 sec\""},
		{"2562047788:00:54.775807", IntstylePostgres, ivl(0, 0, math.MaxInt64), ""},
		{"2562047788:00:54.775808", IntstylePostgres, Interval{}, "22015 interval field value out of range: \"2562047788:00:54.775808\""},
		{"99999999999999999999 hour", IntstylePostgres, Interval{}, "22015 interval field value out of range: \"99999999999999999999 hour\""},
		{"-9223372036854775808 usec ago", IntstylePostgres, Interval{}, "22015 interval field value out of range: \"-9223372036854775808 usec ago\""},
		{"-2147483648 day ago", IntstylePostgres, Interval{}, "22015 interval field value out of range: \"-2147483648 day ago\""},
		{"2147483647 day ago", IntstylePostgres, ivl(0, -math.MaxInt32, 0), ""},
		{"1 year 2147483647 year", IntstylePostgres, Interval{}, "22015 interval field value out of range: \"1 year 2147483647 year\""},
		{"2147483647 year", IntstylePostgres, Interval{}, "22008 interval out of range"},
		{"2147483648 year", IntstylePostgres, Interval{}, "22015 interval field value out of range: \"2147483648 year\""},
		{"2147483647 century", IntstylePostgres, Interval{}, "22015 interval field value out of range: \"2147483647 century\""},
		{"2147483647 millennium", IntstylePostgres, Interval{}, "22015 interval field value out of range: \"2147483647 millennium\""},
		{"3000000 day 0.9 week", IntstylePostgres, ivl(0, 3000006, 7*day*9/10-6*day), ""},
		// ISO 8601
		{"P1Y2M3DT4H5M6S", IntstylePostgres, ivl(14, 3, 4*UsecsPerHour+5*UsecsPerMinute+6*UsecsPerSec), ""},
		{"P1.5Y", IntstylePostgres, ivl(18, 0, 0), ""},
		{"P1.5M", IntstylePostgres, ivl(1, 15, 0), ""},
		{"P1.5W", IntstylePostgres, ivl(0, 10, 12*UsecsPerHour), ""},
		{"P1.5D", IntstylePostgres, ivl(0, 1, 12*UsecsPerHour), ""},
		{"PT1.5H", IntstylePostgres, ivl(0, 0, 90*UsecsPerMinute), ""},
		{"PT1.0000005S", IntstylePostgres, ivl(0, 0, 1000001), ""},
		{"P1W2D", IntstylePostgres, ivl(0, 9, 0), ""},
		{"P1e0Y", IntstylePostgres, ivl(12, 0, 0), ""},
		{"P1e1D", IntstylePostgres, ivl(0, 10, 0), ""},
		{"P.5D", IntstylePostgres, ivl(0, 0, 12*UsecsPerHour), ""},
		{"P-1D", IntstylePostgres, ivl(0, -1, 0), ""},
		{"P0x10Y", IntstylePostgres, ivl(192, 0, 0), ""},  // strtod takes hexadecimal
		{"P0x10D", IntstylePostgres, ivl(3228, 0, 0), ""}, // 0x10D years
		{"P0e-999D", IntstylePostgres, ivl(0, 0, 0), ""},
		{"P1e-999D", IntstylePostgres, Interval{}, "22007 invalid input syntax for type interval: \"P1e-999D\""},
		{"P1e-308D", IntstylePostgres, Interval{}, "22007 invalid input syntax for type interval: \"P1e-308D\""},
		{"P0x1p-1030D", IntstylePostgres, ivl(0, 0, 0), ""}, // an exact subnormal is no underflow
		{"P+1D", IntstylePostgres, Interval{}, "22007 invalid input syntax for type interval: \"P+1D\""},
		{"P1_000D", IntstylePostgres, Interval{}, "22007 invalid input syntax for type interval: \"P1_000D\""},
		{"P", IntstylePostgres, Interval{}, "22007 invalid input syntax for type interval: \"P\""},
		{"P1", IntstylePostgres, ivl(12, 0, 0), ""},
		{"PT", IntstylePostgres, ivl(0, 0, 0), ""},
		{"P1D2D", IntstylePostgres, ivl(0, 3, 0), ""},
		{"P1X", IntstylePostgres, Interval{}, "22007 invalid input syntax for type interval: \"P1X\""},
		{"PT1D", IntstylePostgres, Interval{}, "22007 invalid input syntax for type interval: \"PT1D\""},
		{"P1H", IntstylePostgres, Interval{}, "22007 invalid input syntax for type interval: \"P1H\""},
		{"P1e15D", IntstylePostgres, Interval{}, "22015 interval field value out of range: \"P1e15D\""},
		{"P1e16D", IntstylePostgres, Interval{}, "22015 interval field value out of range: \"P1e16D\""},
		{"P1e999D", IntstylePostgres, Interval{}, "22007 invalid input syntax for type interval: \"P1e999D\""},
		{"P-infD", IntstylePostgres, Interval{}, "22015 interval field value out of range: \"P-infD\""},
		{"P-nanD", IntstylePostgres, Interval{}, "22015 interval field value out of range: \"P-nanD\""},
		{"P-D", IntstylePostgres, Interval{}, "22007 invalid input syntax for type interval: \"P-D\""},
		{"P2147483648D", IntstylePostgres, Interval{}, "22015 interval field value out of range: \"P2147483648D\""},
		{"P178956971Y", IntstylePostgres, Interval{}, "22008 interval out of range"},
		// ISO 8601 alternative formats
		{"P0002-06-07T01:30:00", IntstylePostgres, ivl(30, 7, 90*UsecsPerMinute), ""},
		{"P0002-06-07", IntstylePostgres, ivl(30, 7, 0), ""},
		{"P0002-06", IntstylePostgres, ivl(30, 0, 0), ""},
		{"P0002-06T01", IntstylePostgres, ivl(30, 0, UsecsPerHour), ""},
		{"P00020607T013000", IntstylePostgres, ivl(30, 7, 90*UsecsPerMinute), ""},
		{"P00020607", IntstylePostgres, ivl(30, 7, 0), ""},
		{"P1Y00020607", IntstylePostgres, Interval{}, "22007 invalid input syntax for type interval: \"P1Y00020607\""},
		{"P00020607T01:30", IntstylePostgres, ivl(30, 7, 90*UsecsPerMinute), ""},
		{"P0002-06-07-08", IntstylePostgres, Interval{}, "22007 invalid input syntax for type interval: \"P0002-06-07-08\""},
		{"P0002-06-07T01:30:00:00", IntstylePostgres, Interval{}, "22007 invalid input syntax for type interval: \"P0002-06-07T01:30:00:00\""},
		{"PT013000", IntstylePostgres, ivl(0, 0, 90*UsecsPerMinute), ""},
		{"PT013000.5", IntstylePostgres, ivl(0, 0, 90*UsecsPerMinute), ""}, // the fraction of hhmmss is dropped
		{"PT01:30:00.5", IntstylePostgres, ivl(0, 0, 90*UsecsPerMinute+500000), ""},
		{"PT1H30", IntstylePostgres, Interval{}, "22007 invalid input syntax for type interval: \"PT1H30\""},
		{"PT30", IntstylePostgres, ivl(0, 0, 30*UsecsPerHour), ""},
	} {
		got, err := IntervalIn(c.in, -1, c.style)
		switch {
		case c.err != "":
			if err == nil || err.Code+" "+err.Message != c.err {
				t.Errorf("IntervalIn(%q) = %v %v, want error %s", c.in, got, err, c.err)
			}
		case err != nil || got != c.want:
			t.Errorf("IntervalIn(%q) = %v %v, want %v", c.in, got, err, c.want)
		}
	}
}

// TestIntervalInTypmod is interval_in with a typmod: the range decides what a bare number means, and
// AdjustIntervalForTypmod truncates and rounds. Each row except the last two was run on the reference server.
func TestIntervalInTypmod(t *testing.T) {
	typmod := func(rng, precision int) int32 { return int32(rng<<16 | precision) }
	const full = IntervalFullPrecision
	ym := IntervalMask(Year) | IntervalMask(Month)
	dtos := IntervalMask(Day) | IntervalMask(Hour) | IntervalMask(Minute) | IntervalMask(Second)
	for _, c := range []struct {
		in     string
		typmod int32
		want   Interval
		err    string
	}{
		{"1", typmod(IntervalMask(Year), full), ivl(12, 0, 0), ""},
		{"1", typmod(IntervalMask(Month), full), ivl(1, 0, 0), ""},
		{"1", typmod(ym, full), ivl(1, 0, 0), ""},
		{"1", typmod(IntervalMask(Day), full), ivl(0, 1, 0), ""},
		{"1", typmod(IntervalMask(Hour), full), ivl(0, 0, UsecsPerHour), ""},
		{"1", typmod(IntervalMask(Day)|IntervalMask(Hour), full), ivl(0, 0, UsecsPerHour), ""},
		{"1", typmod(IntervalMask(Minute), full), ivl(0, 0, UsecsPerMinute), ""},
		{"1", typmod(IntervalMask(Hour)|IntervalMask(Minute), full), ivl(0, 0, UsecsPerMinute), ""},
		{"1", typmod(IntervalMask(Second), full), ivl(0, 0, UsecsPerSec), ""},
		{"1", typmod(dtos, full), ivl(0, 0, UsecsPerSec), ""},
		{"1:2", typmod(IntervalMask(Minute)|IntervalMask(Second), full), ivl(0, 0, UsecsPerMinute+2*UsecsPerSec), ""},
		{"1:2", typmod(IntervalMask(Hour)|IntervalMask(Minute), full), ivl(0, 0, UsecsPerHour+2*UsecsPerMinute), ""},
		{"1 year 2 mon 3 day", typmod(IntervalMask(Year), full), ivl(12, 0, 0), ""},
		{"1 year 5 mon 3 day", typmod(IntervalMask(Year), full), ivl(12, 0, 0), ""},
		{"-1 year -5 mon", typmod(IntervalMask(Year), full), ivl(-12, 0, 0), ""},
		{"1 year 2 mon 3 day 04:05:06", typmod(ym, full), ivl(14, 0, 0), ""},
		{"1 day 04:05:06.789", typmod(IntervalMask(Day), full), ivl(0, 1, 0), ""},
		{"1 day 04:35:06.789", typmod(IntervalMask(Hour), full), ivl(0, 1, 4*UsecsPerHour), ""},
		{"-1 day -04:35:06.789", typmod(IntervalMask(Hour), full), ivl(0, -1, -4*UsecsPerHour), ""},
		{"04:35:06.789", typmod(IntervalMask(Minute), full), ivl(0, 0, 4*UsecsPerHour+35*UsecsPerMinute), ""},
		// the precision rounds away from zero at a half
		{"1.5 sec", typmod(IntervalMask(Second), 0), ivl(0, 0, 2*UsecsPerSec), ""},
		{"-1.5 sec", typmod(IntervalMask(Second), 0), ivl(0, 0, -2*UsecsPerSec), ""},
		{"0.4999999 sec", typmod(IntervalMask(Second), 0), ivl(0, 0, UsecsPerSec), ""}, // 499999.9 rounds to 500000 first
		{"1.2345675 sec", typmod(dtos, 6), ivl(0, 0, 1234567), ""},
		{"1.2345675 sec", typmod(IntervalFullRange, 3), ivl(0, 0, 1235000), ""},
		{"-1.2345675 sec", typmod(IntervalFullRange, 3), ivl(0, 0, -1235000), ""},
		{"1.2345675 sec", typmod(IntervalFullRange, full), ivl(0, 0, 1234567), ""},
		{"infinity", typmod(IntervalMask(Second), 0), IntervalNoEnd, ""},
		{"9223372036854775807 usec", typmod(IntervalFullRange, 0), Interval{}, "22008 interval out of range"},
		{"-9223372036854775808 usec", typmod(IntervalFullRange, 0), Interval{}, "22008 interval out of range"},
		{"9223372036854775807 usec", typmod(IntervalFullRange, 6), ivl(0, 0, math.MaxInt64), ""},
		// not reachable from SQL (intervaltypmodin reduces the precision to 6 and rejects such a range),
		// so from the C code only
		{"1 sec", typmod(IntervalFullRange, 7), Interval{}, "22023 interval(7) precision must be between 0 and 6"},
		{"1 sec", typmod(IntervalMask(Year)|IntervalMask(Day), full), Interval{}, "XX000 unrecognized interval typmod: 851967"},
	} {
		got, err := IntervalIn(c.in, c.typmod, IntstylePostgres)
		switch {
		case c.err != "":
			if err == nil || err.Code+" "+err.Message != c.err {
				t.Errorf("IntervalIn(%q, %#x) = %v %v, want error %s", c.in, c.typmod, got, err, c.err)
			}
		case err != nil || got != c.want:
			t.Errorf("IntervalIn(%q, %#x) = %v %v, want %v", c.in, c.typmod, got, err, c.want)
		}
	}
}

func TestIntervalRecv(t *testing.T) {
	// interval_recv adjusts for the typmod and checks nothing else; the send bytes are time, day, month.
	b, _ := hex.DecodeString("000000000f4240ff" + "00000003" + "fffffffe")
	got, err := IntervalRecv(b, int32(IntervalMask(Day)<<16|IntervalFullPrecision))
	if err != nil || got != ivl(-2, 3, 0) {
		t.Errorf("recv = %v %v", got, err)
	}
	for n := range 16 {
		if _, err := IntervalRecv(b[:n], -1); err == nil || err.Code != pgerr.ProtocolViolation || err.Message != "insufficient data left in message" {
			t.Errorf("recv of %d bytes: %v", n, err)
		}
	}
	if got, err := IntervalRecv(IntervalSend(IntervalNoBegin), 0); err != nil || got != IntervalNoBegin {
		t.Errorf("recv of -infinity with a typmod = %v %v", got, err)
	}
	if _, err := IntervalRecv(IntervalSend(ivl(0, 0, math.MaxInt64)), int32(IntervalFullRange<<16)); err == nil || err.Message != "interval out of range" {
		t.Errorf("recv at the edge of precision 0: %v", err)
	}
}

func TestIntervalItm(t *testing.T) {
	for _, c := range []struct {
		span Interval
		itm  Itm
	}{
		{ivl(0, 0, 0), Itm{}},
		{ivl(14, 3, 4*UsecsPerHour+5*UsecsPerMinute+6*UsecsPerSec+7), Itm{Usec: 7, Sec: 6, Min: 5, Hour: 4, Mday: 3, Mon: 2, Year: 1}},
		{ivl(-14, -3, -(4*UsecsPerHour + 5*UsecsPerMinute + 6*UsecsPerSec + 7)), Itm{Usec: -7, Sec: -6, Min: -5, Hour: -4, Mday: -3, Mon: -2, Year: -1}},
		{ivl(math.MaxInt32-1, math.MinInt32, math.MaxInt64-1), Itm{Usec: 775806, Sec: 54, Min: 0, Hour: 2562047788, Mday: math.MinInt32, Mon: 6, Year: 178956970}},
	} {
		if got := Interval2Itm(c.span); got != c.itm {
			t.Errorf("Interval2Itm(%v) = %+v, want %+v", c.span, got, c.itm)
		}
		if back, ok := Itm2Interval(&c.itm); !ok || back != c.span {
			t.Errorf("Itm2Interval(%+v) = %v %v, want %v", c.itm, back, ok, c.span)
		}
	}
	// overflow: the months, the hours, the sum, and an infinite result
	for _, itm := range []Itm{
		{Year: 178956971},
		{Year: -178956971},
		{Hour: 2562047789},
		{Hour: 2562047788, Min: 60},
		{Hour: math.MaxInt64},
		{Min: 1 << 32},
		{Sec: 1 << 32},
		{Year: 178956970, Mon: 7, Mday: math.MaxInt32, Hour: 2562047788, Min: 0, Sec: 54, Usec: 775807},
		{Year: -178956970, Mon: -8, Mday: math.MinInt32, Hour: -2562047788, Min: 0, Sec: -54, Usec: -775808},
	} {
		if got, ok := Itm2Interval(&itm); ok {
			t.Errorf("Itm2Interval(%+v) = %v, want overflow", itm, got)
		}
	}
	// itmin2interval: months overflow is an error, an infinite result is not
	if got, ok := Itmin2Interval(&ItmIn{Usec: math.MaxInt64, Mday: math.MaxInt32, Year: 178956970, Mon: 7}); !ok || got != IntervalNoEnd {
		t.Errorf("Itmin2Interval of the largest fields = %v %v", got, ok)
	}
	if _, ok := Itmin2Interval(&ItmIn{Year: 178956970, Mon: 8}); ok {
		t.Error("Itmin2Interval of 2147483648 months did not overflow")
	}
}

// TestEncodeInterval is EncodeInterval on values that the corpus cannot hold because IntervalIn cannot
// make them in the styles of the corpus: the extreme values of every field, and zero. Each row was run on the
// reference server.
func TestEncodeInterval(t *testing.T) {
	for _, c := range []struct {
		span                        Interval
		postgres, verbose, sql, iso string
	}{
		{ivl(0, 0, 0), "00:00:00", "@ 0", "0", "PT0S"},
		{ivl(0, math.MinInt32, 0), "-2147483648 days", "@ 2147483648 days ago", "-2147483648 0:00:00", "P-2147483648D"},
		{ivl(0, math.MaxInt32, math.MaxInt64), "2147483647 days 2562047788:00:54.775807", "@ 2147483647 days 2562047788 hours 54.775807 secs", "2147483647 2562047788:00:54.775807", "P2147483647DT2562047788H54.775807S"},
		{ivl(math.MinInt32+1, 0, 0), "-178956970 years -7 mons", "@ 178956970 years 7 mons ago", "-178956970-7", "P-178956970Y-7M"},
		{ivl(0, 0, math.MinInt64+1), "-2562047788:00:54.775807", "@ 2562047788 hours 54.775807 secs ago", "-2562047788:00:54.775807", "PT-2562047788H-54.775807S"},
	} {
		itm := Interval2Itm(c.span)
		for style, want := range [...]string{c.postgres, c.verbose, c.sql, c.iso} {
			if got := EncodeInterval(&itm, [...]int{IntstylePostgres, IntstylePostgresVerbose, IntstyleSQLStandard, IntstyleISO8601}[style]); got != want {
				t.Errorf("EncodeInterval(%v, %d) = %q, want %q", c.span, style, got, want)
			}
		}
	}
	for _, c := range []struct {
		span  Interval
		style int
		want  string
	}{
		{IntervalNoBegin, IntstyleSQLStandard, "-infinity"},
		{IntervalNoEnd, IntstyleISO8601, "infinity"},
	} {
		if got := IntervalOut(c.span, c.style); got != c.want {
			t.Errorf("IntervalOut(%v) = %q, want %q", c.span, got, c.want)
		}
	}
}

func TestStrtod(t *testing.T) {
	for _, c := range []struct {
		in     string
		val    float64
		n      int
		erange bool
	}{
		{"1", 1, 1, false}, {"-1.5x", -1.5, 4, false}, {".5", .5, 2, false}, {"5.", 5, 2, false},
		{"1e2", 100, 3, false}, {"1e", 1, 1, false}, {"1e+", 1, 1, false}, {"1E-2D", .01, 4, false},
		{".", 0, 0, false}, {"-", 0, 0, false}, {"", 0, 0, false}, {"x", 0, 0, false}, {"-.e1", 0, 0, false},
		{"0x10", 16, 4, false}, {"0x1p4", 16, 5, false}, {"0x.8", .5, 4, false}, {"0x", 0, 1, false}, {"0xg", 0, 1, false},
		{"-inf", math.Inf(-1), 4, false}, {"-Infinity", math.Inf(-1), 9, false}, {"-infinit", math.Inf(-1), 4, false},
		{"1e999", math.Inf(1), 5, true}, {"1e-999", 0, 6, true}, {"0e-999", 0, 6, false},
		{"1e-310", 1e-310, 6, true}, {"0x1p-1030", 0x1p-1030, 9, false}, {"0x1p-1100", 0, 9, true}, {"2.2250738585072014e-308", 0x1p-1022, 23, false},
		{"  2", 2, 3, false}, {"+2", 2, 2, false},
	} {
		val, n, erange := strtod(c.in)
		if val != c.val || n != c.n || erange != c.erange {
			t.Errorf("strtod(%q) = %v %d %v, want %v %d %v", c.in, val, n, erange, c.val, c.n, c.erange)
		}
	}
	if v, n, _ := strtod("-nan(x)y"); !math.IsNaN(v) || n != 7 {
		t.Errorf("strtod(-nan(x)y) = %v %d", v, n)
	}
}

// TestIntervalInHuge is the inputs that once panicked or took quadratic time, and the inputs over the 256
// bytes of the work buffer of ParseDateTime, which fall to the ISO 8601 decoder. Each was run on the
// reference server.
func TestIntervalInHuge(t *testing.T) {
	zeros := strings.Repeat("0", 1000001)
	for _, c := range []struct {
		in   string
		want Interval
		err  string // sqlstate, "" for none
	}{
		// the decimal exponent of this subnormal is past what big.Rat takes
		{"P0.4" + zeros + "e-323D", Interval{}, "22007"},
		{"P0e-323D", Interval{}, ""},
		{"P" + strings.Repeat("0D", 100000), Interval{}, ""},
		{"P" + strings.Repeat("1D", 200), ivl(0, 200, 0), ""},                    // 401 bytes
		{"P" + strings.Repeat("1D", 200) + "T1H", ivl(0, 200, UsecsPerHour), ""}, // 404 bytes
		{"P" + strings.Repeat("1", 300) + "D", Interval{}, "22015"},
		{strings.Repeat("1 day ", 50), Interval{}, "22007"},       // more than 25 fields
		{strings.Repeat("0", 300) + "1 day", Interval{}, "22007"}, // more than 256 bytes in a field
		{strings.Repeat("0", 250) + "1 day", ivl(0, 1, 0), ""},    // under the buffer
	} {
		got, err := IntervalIn(c.in, -1, IntstylePostgres)
		switch {
		case c.err != "":
			if err == nil || err.Code != c.err {
				t.Errorf("IntervalIn(%.20q, %d bytes) = %v %v, want error %s", c.in, len(c.in), got, err, c.err)
			}
		case err != nil || got != c.want:
			t.Errorf("IntervalIn(%.20q, %d bytes) = %v %v, want %v", c.in, len(c.in), got, err, c.want)
		}
	}
	// strtod looks at a short prefix only, so it takes no time and no memory on a long rest of the input
	long := "1D" + strings.Repeat("x", 1<<20)
	if allocs := testing.AllocsPerRun(10, func() { strtod(long) }); allocs != 0 {
		t.Errorf("strtod allocates %v times on a long input", allocs)
	}
}

func TestInt64Overflow(t *testing.T) {
	for _, c := range []struct {
		a, b          int64
		add, sub, mul bool // overflow
	}{
		{1, 2, false, false, false},
		{math.MaxInt64, 1, true, false, false},
		{math.MaxInt64, -1, false, true, false},
		{math.MinInt64, -1, true, false, true},
		{math.MinInt64, 1, false, true, false},
		{math.MinInt64, 0, false, false, false},
		{0, math.MinInt64, false, true, false},
		{3037000500, 3037000500, false, false, true},
		{3037000499, 3037000499, false, false, false},
		{-3037000500, 3037000500, false, false, true},
		{math.MinInt64 / 2, 2, false, false, false},
		{math.MinInt64/2 - 1, 2, false, false, true},
		{2562047788, UsecsPerHour, false, false, false},
		{2562047789, UsecsPerHour, false, false, true},
	} {
		if _, ovf := addOverflow64(c.a, c.b); ovf != c.add {
			t.Errorf("add %d %d overflow = %v", c.a, c.b, ovf)
		}
		if _, ovf := subOverflow64(c.a, c.b); ovf != c.sub {
			t.Errorf("sub %d %d overflow = %v", c.a, c.b, ovf)
		}
		if _, ovf := mulOverflow64(c.a, c.b); ovf != c.mul {
			t.Errorf("mul %d %d overflow = %v", c.a, c.b, ovf)
		}
	}
}

// TestIntervalTypmodIn is intervaltypmodin (timestamp.c:1047): the typmod is range<<16 | precision, a lone full
// range is -1, and a precision above 6 is reduced with a warning for the caller.
func TestIntervalTypmodIn(t *testing.T) {
	year, second := int32(IntervalMask(Year)), int32(IntervalMask(Second))
	full := int32(IntervalFullRange)
	for _, c := range []struct {
		tl      []int32
		typmod  int32
		reduced bool
		err     string
	}{
		{nil, 0, false, "22023 invalid INTERVAL type modifier"},
		{[]int32{full}, -1, false, ""},
		{[]int32{year}, year<<16 | IntervalFullPrecision, false, ""},
		{[]int32{full, 3}, full<<16 | 3, false, ""},
		{[]int32{second, 0}, second<<16 | 0, false, ""},
		{[]int32{full, 6}, full<<16 | 6, false, ""},
		{[]int32{full, 7}, full<<16 | 6, true, ""},
		{[]int32{second, 100}, second<<16 | 6, true, ""},
		{[]int32{full, -1}, 0, false, "22023 INTERVAL(-1) precision must not be negative"},
		{[]int32{year | second}, 0, false, "22023 invalid INTERVAL type modifier"},
		{[]int32{1000}, 0, false, "22023 invalid INTERVAL type modifier"},
		{[]int32{full, 1, 2}, 0, false, "22023 invalid INTERVAL type modifier"},
	} {
		got, reduced, err := IntervalTypmodIn(c.tl)
		switch {
		case c.err != "":
			if err == nil || err.Code+" "+err.Message != c.err {
				t.Errorf("IntervalTypmodIn(%v) = %d, %v, %v; want error %s", c.tl, got, reduced, err, c.err)
			}
		case err != nil || got != c.typmod || reduced != c.reduced:
			t.Errorf("IntervalTypmodIn(%v) = %d, %v, %v; want %d, %v", c.tl, got, reduced, err, c.typmod, c.reduced)
		}
	}
}

// TestIntervalCmpKey checks interval_cmp_internal (timestamp.c:2568) on the cases where the fields trade
// against each other, and that IntervalKey orders as IntervalCmp does.
func TestIntervalCmpKey(t *testing.T) {
	vals := []Interval{
		IntervalNoBegin, ivl(math.MinInt32, math.MinInt32, math.MinInt64), ivl(-1, 0, 0), ivl(0, -30, 0), ivl(0, 0, -1), ivl(0, 0, 0),
		ivl(0, 0, 1), ivl(0, 1, 0), ivl(0, 0, UsecsPerDay), ivl(0, 29, UsecsPerDay), ivl(0, 30, 0), ivl(1, 0, 0), ivl(1, 0, 1),
		ivl(math.MaxInt32-1, math.MaxInt32, math.MaxInt64), IntervalNoEnd,
	}
	for i, a := range vals {
		for j, b := range vals {
			// vals ascend; the equal spans in it are 1 day = 24:00:00 and 1 mon = 30 days
			got := IntervalCmp(a, b)
			if (i < j && got > 0) || (i > j && got < 0) || (i == j && got != 0) {
				t.Errorf("IntervalCmp(%v, %v) = %d, want the sign of %d-%d", a, b, got, i, j)
			}
			if k := strings.Compare(string(IntervalKey(a)), string(IntervalKey(b))); k != got {
				t.Errorf("IntervalKey order of %v, %v = %d, IntervalCmp = %d", a, b, k, got)
			}
		}
	}
	for _, p := range [][2]Interval{{ivl(1, 0, 0), ivl(0, 30, 0)}, {ivl(0, 1, 0), ivl(0, 0, UsecsPerDay)}, {ivl(-1, 0, 0), ivl(0, -30, 0)}} {
		if IntervalCmp(p[0], p[1]) != 0 || string(IntervalKey(p[0])) != string(IntervalKey(p[1])) {
			t.Errorf("%v and %v should compare and key equal", p[0], p[1])
		}
	}
}
