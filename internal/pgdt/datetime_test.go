package pgdt

import (
	"bufio"
	"encoding/binary"
	"encoding/hex"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// corpusRow is a row of the recorded corpus of dtio.tsv.
type corpusRow struct {
	block, typ, datestyle, intervalstyle, zone, abbrevs, input string
	typmod                                                     string
	ok                                                         bool
	output, sqlstate, msg                                      string
	send                                                       []byte
}

// readCorpus reads the rows of the given blocks and types.
func readCorpus(t *testing.T, blocks, types []string) []corpusRow {
	t.Helper()
	f, err := os.Open("testdata/dtio.tsv")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var rows []corpusRow
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, "#") {
			continue
		}
		c := strings.Split(line, "\t")
		if !slices.Contains(blocks, c[0]) || !slices.Contains(types, c[1]) {
			continue
		}
		in, err := strconv.Unquote(c[7])
		if err != nil {
			t.Fatalf("bad row %q", line)
		}
		r := corpusRow{block: c[0], typ: c[1], typmod: c[2], datestyle: c[3], intervalstyle: c[4], zone: c[5], abbrevs: c[6], input: in}
		switch c[8] {
		case "ok":
			raw, err := hex.DecodeString(c[10])
			out, err2 := strconv.Unquote(c[9])
			if err != nil || err2 != nil || len(c) != 11 {
				t.Fatalf("bad row %q", line)
			}
			r.ok, r.send, r.output = true, raw, out
		case "err":
			msg, err := strconv.Unquote(c[10])
			if err != nil || len(c) != 11 {
				t.Fatalf("bad row %q", line)
			}
			r.sqlstate, r.msg = c[9], msg
		default:
			t.Fatalf("bad row %q", line)
		}
		rows = append(rows, r)
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	return rows
}

// typeIn is date_in (date.c:110), timestamp_in (timestamp.c:165) or timestamptz_in (timestamp.c:410)
// without the typmod: the send bytes of the value, or the error. The nil error and nil bytes together
// are never returned.
func typeIn(typ, str string, env *DateTimeEnv) ([]byte, *pgerr.Error) {
	buflen, datatype := MaxDateLen+MaxDateFields, typ
	if typ == "date" {
		buflen = MaxDateLen + 1
	} else if typ == "timestamptz" {
		datatype = "timestamp with time zone"
	}
	field, ftype, dterr := ParseDateTime(str, buflen, MaxDateFields)
	var r DateTimeFields
	var extra DateTimeErrorExtra
	if dterr == 0 {
		r, dterr = DecodeDateTime(field, ftype, env, &extra)
	}
	if dterr != 0 {
		return nil, DateTimeParseError(dterr, &extra, str, datatype)
	}
	if typ == "date" {
		var date int32
		switch r.Dtype {
		case DtkDate:
		case DtkEpoch:
			r.Tm.Year, r.Tm.Mon, r.Tm.Mday = 1970, 1, 1
		case DtkLate:
			date = DateInfinity
			return binary.BigEndian.AppendUint32(nil, uint32(date)), nil
		case DtkEarly:
			date = DateMinusInfinity
			return binary.BigEndian.AppendUint32(nil, uint32(date)), nil
		default:
			return nil, DateTimeParseError(DtErrBadFormat, &extra, str, "date")
		}
		outOfRange := pgerr.New(pgerr.DatetimeFieldOverflow, "date out of range: \"%s\"", str)
		if !IsValidJulian(r.Tm.Year, r.Tm.Mon, r.Tm.Mday) {
			return nil, outOfRange
		}
		date = int32(Date2J(r.Tm.Year, r.Tm.Mon, r.Tm.Mday) - PostgresEpochJDate)
		if !IsValidDate(date) {
			return nil, outOfRange
		}
		return binary.BigEndian.AppendUint32(nil, uint32(date)), nil
	}
	var ts int64
	switch r.Dtype {
	case DtkDate:
		var west *int
		if typ == "timestamptz" {
			west = &r.Tz
		}
		var ok bool
		if ts, ok = Tm2Timestamp(&r.Tm, r.Fsec, west); !ok {
			return nil, pgerr.New(pgerr.DatetimeFieldOverflow, "timestamp out of range: \"%s\"", str)
		}
	case DtkEpoch:
		ts = -(PostgresEpochJDate - UnixEpochJDate) * UsecsPerDay
	case DtkLate:
		ts = TimestampInfinity
	case DtkEarly:
		ts = TimestampMinusInfinity
	default:
		return nil, pgerr.New(pgerr.InternalError, "unexpected dtype %d while parsing timestamp \"%s\"", r.Dtype, str)
	}
	return binary.BigEndian.AppendUint64(nil, uint64(ts)), nil
}

// TestCorpusDecode runs every date, timestamp and timestamptz row of the blocks core, style, bound,
// zone and abbrev of the corpus through ParseDateTime, DecodeDateTime and the checks of date_in,
// timestamp_in and timestamptz_in, and compares the bytes that the reference server stored, or its error
// code and message, exactly. Rows with a typmod are left to the typmod code.
func TestCorpusDecode(t *testing.T) {
	counts := map[string]int{}
	failed := 0
	rows := readCorpus(t, []string{"core", "style", "bound", "zone", "abbrev"}, []string{"date", "timestamp", "timestamptz"})
	for _, r := range rows {
		if r.typmod != "-1" {
			counts["skipped typmod"]++
			continue
		}
		env := &DateTimeEnv{DateOrder: DateOrderMDY, Abbrevs: r.abbrevs}
		switch {
		case strings.HasSuffix(r.datestyle, "YMD"):
			env.DateOrder = DateOrderYMD
		case strings.HasSuffix(r.datestyle, "DMY"):
			env.DateOrder = DateOrderDMY
		}
		var ok bool
		if env.Zone, ok = LookupZone(r.zone); !ok {
			t.Fatalf("zone %q of the corpus is not found", r.zone)
		}
		got, gotErr := typeIn(r.typ, r.input, env)
		switch {
		case r.ok && gotErr == nil && slices.Equal(got, r.send), !r.ok && gotErr != nil && gotErr.Code == r.sqlstate && gotErr.Message == r.msg:
			counts[map[bool]string{true: "ok ", false: "err "}[r.ok]+r.typ]++
		default:
			if failed++; failed <= 30 {
				t.Errorf("%s %s %q (%s, %s, %s): got %x %v, recorded %v %x %s %s", r.block, r.typ, r.input, r.datestyle, r.zone, r.abbrevs, got, gotErr, r.ok, r.send, r.sqlstate, r.msg)
			}
		}
	}
	t.Logf("%d rows %v", len(rows), counts)
	want := map[string]int{
		"ok date": 1321, "ok timestamp": 1315, "ok timestamptz": 9126,
		"err date": 359, "err timestamp": 383, "err timestamptz": 541,
		"skipped typmod": 324,
	}
	if !maps.Equal(counts, want) {
		t.Errorf("rows covered %v, want %v", counts, want)
	}
}

// zoneOf finds a zone of the database for a test.
func zoneOf(t *testing.T, name string) *Zone {
	t.Helper()
	z, ok := LookupZone(name)
	if !ok {
		t.Fatalf("zone %q not found", name)
	}
	return z
}

// The abbreviation tables are in the order of strcmp, as datebsearch needs, in lower case, within the
// limits of tzparser.c, and the zone of a DynTZ entry is in the database.
func TestAbbrevSets(t *testing.T) {
	for name, want := range map[string]int{"Default": 195, "Australia": 197, "India": 195} {
		tbl := abbrevSets[name]
		if len(tbl) != want {
			t.Errorf("%s has %d abbreviations, want %d", name, len(tbl), want)
		}
		for i, e := range tbl {
			if len(e.token) > TokMaxLen || e.token != strings.ToLower(e.token) {
				t.Errorf("%s: %q is too long or not in lower case", name, e.token)
			}
			if i > 0 && strings.Compare(tbl[i-1].token, e.token) >= 0 {
				t.Errorf("%s: %q is not ordered after %q", name, e.token, tbl[i-1].token)
			}
			switch {
			case e.typ == DynTZ:
				zoneOf(t, abbrevZones[e.value])
			case e.typ != TZ && e.typ != DTZ || e.value < -14*SecsPerHour || e.value > 14*SecsPerHour:
				t.Errorf("%s: %q has type %d and value %d", name, e.token, e.typ, e.value)
			}
		}
	}
	// the overrides of the files that include Default
	for _, c := range []struct {
		set, abbrev string
		typ, value  int
	}{
		{"Default", "est", TZ, -18000}, {"Default", "ist", TZ, 7200}, {"Default", "bst", DTZ, 3600},
		{"Default", "z", TZ, 0}, {"Default", "utc", TZ, 0}, {"Default", "zulu", TZ, 0},
		{"Australia", "est", TZ, 36000}, {"Australia", "cst", TZ, 34200}, {"India", "ist", TZ, 19800},
	} {
		if tp := datebsearch(c.abbrev, abbrevSets[c.set]); tp == nil || tp.typ != c.typ || tp.value != c.value {
			t.Errorf("%s %s = %v, want type %d value %d", c.set, c.abbrev, tp, c.typ, c.value)
		}
	}
}

// A damaged zone file is a zone that knows no abbreviation, not a panic.
func TestReadTypesDamaged(t *testing.T) {
	data := zoneOf(t, "America/New_York").data
	neg := slices.Clone(data)
	copy(neg[20+4*3:], []byte{0xff, 0xff, 0xff, 0xf0}) // timecnt < 0 in the first header
	for name, b := range map[string][]byte{
		"empty": nil, "header only": data[:44], "cut in the 32-bit data": data[:100],
		"cut in the second header": data[:44+len(data)/4], "cut in the types": data[:len(data)-60], "negative count": neg,
	} {
		z := &Zone{name: name, loc: time.UTC, data: b}
		known, _, _, _ := z.abbrevIsKnown("EST") // must not panic
		if known && (name == "empty" || name == "header only" || name == "negative count") {
			t.Errorf("%s: EST is known", name)
		}
	}
}

func TestAbbrevIsKnown(t *testing.T) {
	for _, c := range []struct {
		zone, abbrev     string
		known, fixed, ds bool
		west             int
	}{
		{"America/New_York", "EST", true, true, false, 5 * 3600},
		{"America/New_York", "EDT", true, true, true, 4 * 3600},
		{"America/New_York", "LMT", true, true, false, 17762},
		{"America/New_York", "est", false, false, false, 0}, // the abbreviation is matched in upper case
		{"America/New_York", "CET", false, false, false, 0},
		{"Europe/Moscow", "MSK", true, false, false, 0},
		{"Asia/Kolkata", "IST", true, true, false, -19800},
		{"Australia/Sydney", "AEDT", true, true, true, -39600},
		{"Europe/Dublin", "IST", true, false, false, 0}, // standard time in 1968-71, summer time since
		{"UTC", "UTC", true, true, false, 0},
	} {
		z := zoneOf(t, c.zone)
		known, fixed, west, dst := z.abbrevIsKnown(c.abbrev)
		if known != c.known || (known && fixed != c.fixed) || (fixed && (west != c.west || dst != c.ds)) {
			t.Errorf("%s %s = %v %v %d %v, want %+v", c.zone, c.abbrev, known, fixed, west, dst, c)
		}
	}
	if known, fixed, west, _ := UTC.abbrevIsKnown("UTC"); !known || !fixed || west != 0 {
		t.Error("the zone UTC does not know UTC")
	}
	if known, _, _, _ := FixedZone(-3 * 3600).abbrevIsKnown("UTC"); known {
		t.Error("a fixed offset zone knows UTC")
	}
}

func TestDecodeTimezoneAbbrev(t *testing.T) {
	for _, c := range []struct {
		zone, set, token string
		typ, offset      int
		dyn              string // the name of the zone of a dynamic abbreviation
	}{
		{"UTC", "Default", "est", TZ, -18000, ""},
		{"UTC", "Default", "edt", DTZ, -14400, ""},
		{"UTC", "Default", "z", TZ, 0, ""},
		{"UTC", "Default", "jan", UnknownField, 0, ""},
		{"UTC", "Default", "msk", DynTZ, 0, "Europe/Moscow"},
		{"UTC", "Australia", "est", TZ, 36000, ""},
		{"UTC", "India", "ist", TZ, 19800, ""},
		{"Asia/Kolkata", "Default", "ist", TZ, 19800, ""}, // the session zone comes first
		{"Australia/Sydney", "Default", "aedt", DTZ, 39600, ""},
		{"Europe/Dublin", "Default", "ist", DynTZ, 0, "Europe/Dublin"},
		{"America/New_York", "Default", "lmt", TZ, -17762, ""},
		{"Europe/Moscow", "Default", "msk", DynTZ, 0, "Europe/Moscow"},
	} {
		var extra DateTimeErrorExtra
		typ, offset, dyn, dterr := DecodeTimezoneAbbrev(c.token, zoneOf(t, c.zone), c.set, &extra)
		if dterr != 0 || typ != c.typ || offset != c.offset || (dyn != nil) != (c.dyn != "") || (dyn != nil && dyn.Name() != c.dyn) {
			t.Errorf("%s %s %s = %d %d %v %d", c.zone, c.set, c.token, typ, offset, dyn, dterr)
		}
	}
	// An empty set is Default.
	var extra DateTimeErrorExtra
	if typ, offset, _, dterr := DecodeTimezoneAbbrev("est", UTC, "", &extra); dterr != 0 || typ != TZ || offset != -18000 {
		t.Errorf("est in the empty set = %d %d %d", typ, offset, dterr)
	}
}

func TestDecodeTimezoneName(t *testing.T) {
	for _, c := range []struct {
		name, set string
		kind, off int
		zone      string
		code, msg string
	}{
		{"EST", "Default", TznameFixedOffset, -18000, "", "", ""},
		{"Pst", "Default", TznameFixedOffset, -28800, "", "", ""},
		{"EST", "Australia", TznameFixedOffset, 36000, "", "", ""},
		{"America/New_York", "Default", TznameZone, 0, "America/New_York", "", ""},
		{"europe/paris", "Default", TznameZone, 0, "Europe/Paris", "", ""},
		{"nowhere", "Default", 0, 0, "", "22023", `time zone "nowhere" not recognized`},
		{"MSK", "Default", TznameDynTZ, 0, "Europe/Moscow", "", ""},
		{"msk", "Default", TznameDynTZ, 0, "Europe/Moscow", "", ""},
		{"XXX3YYY,M3.2.0,M14.1.0", "Default", 0, 0, "", "22023", `time zone "XXX3YYY,M3.2.0,M14.1.0" not recognized`},
	} {
		kind, off, tz, err := DecodeTimezoneName(c.name, UTC, c.set)
		switch {
		case err != nil:
			if err.Code != c.code || err.Message != c.msg {
				t.Errorf("%s: error %s %s", c.name, err.Code, err.Message)
			}
		case c.code != "", kind != c.kind, off != c.off, (tz == nil) != (c.zone == ""), tz != nil && tz.Name() != c.zone:
			t.Errorf("%s = %d %d %v", c.name, kind, off, tz)
		}
	}
}

// DecodeDateTime on its own, for what the corpus does not show: the keywords that read the clock, the
// field that C shortens with a NUL, and the errors of a dynamic abbreviation.
func TestDecodeDateTime(t *testing.T) {
	la := zoneOf(t, "America/Los_Angeles")
	// 2024-03-10 01:30:00 in Los Angeles is 09:30 UTC; the day is the 10th there and the 10th in UTC.
	xact, _ := Tm2Timestamp(&Tm{Year: 2024, Mon: 3, Mday: 10, Hour: 9, Min: 30}, 0, nil)
	env := &DateTimeEnv{DateOrder: DateOrderMDY, Zone: la, Abbrevs: "Default", Clock: &Clock{Xact: xact}}
	for _, c := range []struct {
		in, want string // want is "Y-M-D h:m:s tz" of the fields, tz west in seconds
	}{
		{"now", "2024-3-10 1:30:0 28800"}, // 01:30 PST, before the change at 02:00
		{"today", "2024-3-10 0:0:0 28800"},
		{"tomorrow", "2024-3-11 0:0:0 25200"},
		{"yesterday", "2024-3-9 0:0:0 28800"},
		{"today 03:00", "2024-3-10 3:0:0 25200"},
		{"2000-01-02 123456-05", "2000-1-2 12:34:56 18000"}, // hhmmss-zz: the field is cut at the "-"
		{"jan 2 2000 12:00 est", "2000-1-2 12:0:0 18000"},
		{"2000-01-02 12:00 America/New_York", "2000-1-2 12:0:0 18000"},
		{"2000-01-02 12:00 PST8PDT", "2000-1-2 12:0:0 28800"},
		{"j2451545", "2000-1-1 0:0:0 28800"},
	} {
		field, ftype, dterr := ParseDateTime(c.in, MaxDateLen+MaxDateFields, MaxDateFields)
		var extra DateTimeErrorExtra
		var r DateTimeFields
		if dterr == 0 {
			r, dterr = DecodeDateTime(field, ftype, env, &extra)
		}
		got := ""
		if dterr == 0 {
			got = strings.Join([]string{strconv.Itoa(r.Tm.Year) + "-" + strconv.Itoa(r.Tm.Mon) + "-" + strconv.Itoa(r.Tm.Mday),
				strconv.Itoa(r.Tm.Hour) + ":" + strconv.Itoa(r.Tm.Min) + ":" + strconv.Itoa(r.Tm.Sec), strconv.Itoa(r.Tz)}, " ")
		}
		if got != c.want {
			t.Errorf("%q = %q (dterr %d), want %q", c.in, got, dterr, c.want)
		}
	}
	// A clock of nil is the current time: today is a date near now.
	field, ftype, _ := ParseDateTime("today", MaxDateLen+1, MaxDateFields)
	var extra DateTimeErrorExtra
	r, dterr := DecodeDateTime(field, ftype, &DateTimeEnv{Zone: UTC}, &extra)
	if now, _, _ := Timestamp2Tm(Now(), UTC); dterr != 0 || r.Tm.Year < 2026 || r.Tm.Year > now.Year {
		t.Errorf("today with no clock = %+v, %d", r.Tm, dterr)
	}

	// A dynamic abbreviation is resolved at the date, after the checks that come before.
	for _, c := range []struct {
		in, zone, set string
		dterr         int
		west          int
		dst           int
	}{
		{"2000-01-02 12:00 MSK", "UTC", "Default", 0, -10800, 0},
		{"2000-07-02 12:00 MSK", "UTC", "Default", 0, -10800, 0},
		{"2012-01-02 12:00 MSK", "UTC", "Default", 0, -14400, 0}, // MSK was UTC+4 in 2011-2014
		{"1990-01-02 12:00 MSK", "Europe/Moscow", "Default", 0, -10800, 0},
		{"2000-01-02 MSK", "UTC", "Default", 0, -10800, 0},
		{"1950-01-02 12:00 IST", "Europe/Dublin", "Default", 0, -3600, 1}, // the session zone knows IST in several meanings
		{"2000-07-02 12:00 IST", "Europe/Dublin", "Default", 0, -3600, 0},
		{"12:00 MSK", "UTC", "Default", 1, 0, 0}, // no date: that error comes first
		{"2000-01-02 12:00 MSK dst", "UTC", "Default", DtErrBadFormat, 0, 0},
		{"2000-01-02 12:00 EST", "UTC", "Australia", 0, -36000, 0},
	} {
		field, ftype, dterr := ParseDateTime(c.in, MaxDateLen+MaxDateFields, MaxDateFields)
		if dterr != 0 {
			t.Fatalf("%q: ParseDateTime %d", c.in, dterr)
		}
		extra = DateTimeErrorExtra{}
		r, dterr = DecodeDateTime(field, ftype, &DateTimeEnv{Zone: zoneOf(t, c.zone), Abbrevs: c.set}, &extra)
		if dterr != c.dterr || (dterr == 0 && (r.Tz != c.west || r.Tm.Isdst != c.dst)) {
			t.Errorf("%q in %s, %s: dterr %d tz %d isdst %d, want %d %d %d", c.in, c.zone, c.set, dterr, r.Tz, r.Tm.Isdst, c.dterr, c.west, c.dst)
		}
	}
}
