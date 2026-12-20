package pgdt

import (
	"bufio"
	"encoding/binary"
	"encoding/hex"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func TestZoneNames(t *testing.T) {
	if len(zoneTable) != 598 {
		t.Errorf("%d zone names, want the 598 of Go's zoneinfo.zip", len(zoneTable))
	}
	for i := 1; i < len(zoneTable); i++ {
		if asciiLower(zoneTable[i-1].name) >= asciiLower(zoneTable[i].name) {
			t.Errorf("%s is listed before %s", zoneTable[i-1].name, zoneTable[i].name)
		}
	}
	if TZDataVersion != "2026f" {
		t.Errorf("tzdata version %s", TZDataVersion)
	}
	for i := range zoneTable {
		if _, ok := loadZone(&zoneTable[i]); !ok {
			t.Errorf("%s does not load", zoneTable[i].name)
		}
	}
	z, ok := DatabaseZone("america/los_angeles")
	if !ok || z.Name() != "America/Los_Angeles" {
		t.Errorf("America/Los_Angeles in lower case: %v %v", z, ok)
	}
	if z2, _ := DatabaseZone("AMERICA/LOS_ANGELES"); z2 != z {
		t.Error("a zone is not shared by its spellings")
	}
	if _, ok := DatabaseZone("Mars/Olympus"); ok {
		t.Error("Mars/Olympus is a zone")
	}
}

func TestFixedZones(t *testing.T) {
	for _, c := range []struct {
		west         int
		name, abbrev string
	}{
		{0, "<+00>-00", "+00"},
		{-10800, "<+03>-03", "+03"},
		{18000, "<-05>+05", "-05"},
		{-19800, "<+05:30>-05:30", "+05:30"},
		{3723, "<-01:02:03>+01:02:03", "-01:02:03"},
	} {
		z := FixedZone(c.west)
		if z.Name() != c.name {
			t.Errorf("FixedZone(%d) is named %s, want %s", c.west, z.Name(), c.name)
		}
		if got := z.OffsetAt(0); got != (Offset{c.west, false, c.abbrev}) {
			t.Errorf("%s at 0: %+v", c.name, got)
		}
		if back, ok := LookupZone(c.name); !ok || back.OffsetAt(1e9) != z.OffsetAt(1e9) {
			t.Errorf("%s is not read back: %v", c.name, ok)
		}
	}
	for _, c := range []struct {
		spec   string
		offset Offset
	}{
		{"EST5", Offset{18000, false, "EST"}},
		{"ABC-3", Offset{-10800, false, "ABC"}},
		{"ABC+3:30", Offset{12600, false, "ABC"}},
		{"ABC-0:30:15", Offset{-1815, false, "ABC"}},
		{"<-03>3", Offset{10800, false, "-03"}},
		{"AB5", Offset{18000, false, "AB"}},
	} {
		z, ok := LookupZone(c.spec)
		if !ok || z.OffsetAt(0) != c.offset || z.Name() != c.spec {
			t.Errorf("%s: %v %v", c.spec, z, ok)
		}
	}
	for _, bad := range []string{"", "ABC", "ABC5:", "ABC5:60", "ABC5:00:61", "ABC168", "<+03>", "<+03", "ABC5,M3.2.0"} {
		if _, ok := LookupZone(bad); ok {
			t.Errorf("%q is a zone", bad)
		}
	}
}

// NextBoundary is the first change of offset after t. Go reports year ends after the last explicit
// transition of a zone, and in the last day of a year a boundary before t.
func TestNextBoundary(t *testing.T) {
	la, _ := DatabaseZone("America/Los_Angeles")
	unix := func(y, m, d, h int) int64 { return int64(Date2J(y, m, d)-UnixEpochJDate)*SecsPerDay + int64(h)*3600 }
	pst, pdt := Offset{28800, false, "PST"}, Offset{25200, true, "PDT"}
	for _, c := range []struct {
		name         string
		at, boundary int64
		before       Offset
		after        Offset
	}{
		{"in a table", unix(2024, 6, 1, 0), unix(2024, 11, 3, 9), pdt, pst},
		{"year end that changes nothing", unix(2047, 12, 15, 0), unix(2048, 3, 8, 10), pst, pdt},
		{"boundary before t", unix(2048, 12, 31, 12), unix(2049, 3, 14, 10), pst, pdt},
		{"far future", unix(200000, 7, 1, 0), unix(200000, 11, 5, 9), pdt, pst},
	} {
		before, boundary, after, found := la.NextBoundary(c.at)
		if !found || before != c.before || after != c.after || boundary != c.boundary || boundary <= c.at {
			t.Errorf("%s: %+v %d %+v %v; want %+v %d %+v", c.name, before, boundary, after, found, c.before, c.boundary, c.after)
		}
	}
	tokyo, _ := DatabaseZone("Asia/Tokyo")
	if before, _, _, found := tokyo.NextBoundary(unix(2100, 1, 1, 0)); found || before.West != -32400 {
		t.Errorf("Tokyo in 2100: %+v %v", before, found)
	}
}

// DetermineOffset takes the offset before a transition in a gap and the one after it in an overlap.
func TestDetermineOffset(t *testing.T) {
	la, _ := DatabaseZone("America/Los_Angeles")
	for _, c := range []struct {
		name         string
		tm           Tm
		west         int
		isdst        int
		utcHourMinSc [3]int // on the day of the local date
	}{
		{"before the gap", Tm{Year: 2024, Mon: 3, Mday: 10, Hour: 1, Min: 59, Sec: 59}, 28800, 0, [3]int{9, 59, 59}},
		{"gap", Tm{Year: 2024, Mon: 3, Mday: 10, Hour: 2, Min: 30}, 28800, 0, [3]int{10, 30, 0}},
		{"after the gap", Tm{Year: 2024, Mon: 3, Mday: 10, Hour: 3}, 25200, 1, [3]int{10, 0, 0}},
		{"before the overlap", Tm{Year: 2024, Mon: 11, Mday: 3, Hour: 0, Min: 59, Sec: 59}, 25200, 1, [3]int{7, 59, 59}},
		{"overlap", Tm{Year: 2024, Mon: 11, Mday: 3, Hour: 1, Min: 30}, 28800, 0, [3]int{9, 30, 0}},
		{"after the overlap", Tm{Year: 2024, Mon: 11, Mday: 3, Hour: 2}, 28800, 0, [3]int{10, 0, 0}},
	} {
		tm := c.tm
		west, utc := la.DetermineOffset(&tm)
		wantUTC := int64(Date2J(tm.Year, tm.Mon, tm.Mday)-UnixEpochJDate)*SecsPerDay + int64(c.utcHourMinSc[0]*3600+c.utcHourMinSc[1]*60+c.utcHourMinSc[2])
		if west != c.west || tm.Isdst != c.isdst || utc != wantUTC {
			t.Errorf("%s: offset %d, isdst %d, utc %d; want %d, %d, %d", c.name, west, tm.Isdst, utc, c.west, c.isdst, wantUTC)
		}
	}
	tm := Tm{Year: 5874899, Mon: 1, Mday: 1}
	if west, utc := la.DetermineOffset(&tm); west != 0 || utc != 0 || tm.Isdst != 0 {
		t.Errorf("a date out of range: %d %d %d", west, utc, tm.Isdst)
	}
}

// dtRow is a timestamptz row of testdata/dtio.tsv, whose columns are block, name, typmod, datestyle,
// intervalstyle, timezone, tzabbrevs, input, ok, output (or the SQLSTATE of an error) and sendhex.
type dtRow struct {
	block, datestyle, zone, input, output string
	ok                                    bool
	instant                               int64
}

func readZoneRows(t *testing.T, blocks ...string) []dtRow {
	t.Helper()
	f, err := os.Open("testdata/dtio.tsv")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var rows []dtRow
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, "#") {
			continue
		}
		c := strings.Split(line, "\t")
		if !slices.Contains(blocks, c[0]) || c[1] != "timestamptz" {
			continue
		}
		in, err := strconv.Unquote(c[7])
		if err != nil {
			t.Fatalf("bad row %q", line)
		}
		r := dtRow{block: c[0], datestyle: c[3], zone: c[5], input: in}
		switch c[8] {
		case "ok":
			raw, err1 := hex.DecodeString(c[10])
			out, err2 := strconv.Unquote(c[9])
			if len(c) != 11 || err1 != nil || err2 != nil || len(raw) != 8 {
				t.Fatalf("bad row %q", line)
			}
			r.ok, r.output, r.instant = true, out, int64(binary.BigEndian.Uint64(raw))
		case "err":
			r.output = c[9] // the SQLSTATE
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

var (
	// a timestamp as the ISO style and the inputs of the corpus write it: year, month, day, an optional
	// time with fraction, an optional offset, and BC
	isoTimestamp = regexp.MustCompile(`^(\d+)-(\d\d)-(\d\d)(?: (\d\d):(\d\d):(\d\d)(?:\.(\d+))?)?(?:([+-])(\d\d)(?::(\d\d))?(?::(\d\d))?)?( BC)?$`)
	pgOutput     = regexp.MustCompile(`^\w{3} (\w{3}) (\d\d) (\d\d):(\d\d):(\d\d) (\d{4}) (\S+)$`)
)

// isoTime is a timestamp read from isoTimestamp: the fields, the fraction in microseconds, and the
// offset east of Greenwich if the text has one. fine is false for a fraction of more than 6 digits.
type isoTime struct {
	tm        Tm
	fsec      int64
	east      int
	hasOffset bool
	fine      bool
}

func parseISO(t *testing.T, s string) isoTime {
	t.Helper()
	m := isoTimestamp.FindStringSubmatch(s)
	if m == nil {
		t.Fatalf("unknown timestamp %q", s)
	}
	n := func(i int) int { v, _ := strconv.Atoi(m[i]); return v }
	r := isoTime{tm: Tm{Year: n(1), Mon: n(2), Mday: n(3), Hour: n(4), Min: n(5), Sec: n(6)}, fine: len(m[7]) <= 6}
	if m[12] != "" {
		r.tm.Year = 1 - r.tm.Year
	}
	if r.fine {
		frac, _ := strconv.Atoi((m[7] + "000000")[:6])
		r.fsec = int64(frac)
	}
	if m[8] != "" {
		r.hasOffset = true
		r.east = n(9)*3600 + n(10)*60 + n(11)
		if m[8] == "-" {
			r.east = -r.east
		}
	}
	return r
}

// TestRecordedZones checks the zones against the timestamptz rows of blocks zone and bound of the
// recorded corpus, which the reference server produced: the local time and offset or abbreviation of each
// recorded instant, and the instant that a local time becomes (an input with an offset, an input
// without one, and an input that is out of range). A failure is a porting error or a difference between
// the tzdata of the reference and ours.
func TestRecordedZones(t *testing.T) {
	months := map[string]int{"Jan": 1, "Feb": 2, "Mar": 3, "Apr": 4, "May": 5, "Jun": 6, "Jul": 7, "Aug": 8, "Sep": 9, "Oct": 10, "Nov": 11, "Dec": 12}
	counts := map[string]int{}
	failed := 0
	fail := func(format string, args ...any) {
		t.Helper()
		if failed++; failed <= 30 {
			t.Errorf(format, args...)
		}
	}
	for _, r := range readZoneRows(t, "zone", "bound") {
		z, ok := DatabaseZone(r.zone)
		if !ok {
			t.Fatalf("no zone %s", r.zone)
		}
		in := parseISO(t, r.input)
		if !r.ok {
			// out of range: SQLSTATE 22008, so the local time must not make a timestamp
			if r.output != "22008" || !in.fine {
				continue
			}
			tm := in.tm
			west := -in.east
			if !in.hasOffset {
				west, _ = z.DetermineOffset(&tm)
			}
			if got, ok := Tm2Timestamp(&tm, in.fsec, &west); ok {
				fail("%s %s: %s gives the timestamp %d, recorded as out of range", r.block, r.zone, r.input, got)
			}
			counts["out of range inputs"]++
			continue
		}
		// the recorded instant, rotated to the zone, gives the recorded output
		tm, fsec, ok := Timestamp2Tm(r.instant, z)
		if !ok {
			fail("%s: timestamp2tm(%d) fails", r.zone, r.instant)
			continue
		}
		if m := pgOutput.FindStringSubmatch(r.output); m != nil {
			want := [6]int{atoi(m[6]), months[m[1]], atoi(m[2]), atoi(m[3]), atoi(m[4]), atoi(m[5])}
			if got := [6]int{tm.Year, tm.Mon, tm.Mday, tm.Hour, tm.Min, tm.Sec}; got != want || tm.Zone != m[7] {
				fail("%s: instant %d is %v %s, recorded %s", r.zone, r.instant, got, tm.Zone, r.output)
			}
			counts["abbreviations"]++
		} else {
			out := parseISO(t, r.output)
			if tm.Year != out.tm.Year || tm.Mon != out.tm.Mon || tm.Mday != out.tm.Mday || tm.Hour != out.tm.Hour ||
				tm.Min != out.tm.Min || tm.Sec != out.tm.Sec || fsec != out.fsec || tm.GmtOff != out.east {
				fail("%s %s: instant %d is %+v %d, recorded %s", r.block, r.zone, r.instant, tm, fsec, r.output)
			}
			counts["ISO outputs"]++
		}

		// the input gives the recorded instant
		if !in.fine {
			continue // rounded to 6 digits by the reader, which is not a zone matter
		}
		tm = in.tm
		west := -in.east
		if in.hasOffset {
			counts["inputs with an offset"]++
		} else {
			west, _ = z.DetermineOffset(&tm)
			counts["inputs without an offset"]++
		}
		if got, ok := Tm2Timestamp(&tm, in.fsec, &west); !ok || got != r.instant {
			fail("%s %s: input %s is %d, recorded %d", r.block, r.zone, r.input, got, r.instant)
		}
	}
	t.Logf("%v; %d mismatches", counts, failed)
	if counts["ISO outputs"]+counts["abbreviations"] < 6512+138 {
		t.Errorf("only %v read", counts)
	}
}

func atoi(s string) int { n, _ := strconv.Atoi(s); return n }
