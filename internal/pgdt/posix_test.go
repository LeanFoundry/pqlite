package pgdt

import (
	"bufio"
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"
)

func unixOf(y, m, d, h, mi, s int) int64 {
	return int64(Date2J(y, m, d)-UnixEpochJDate)*SecsPerDay + int64(h*3600+mi*60+s)
}

// isoOf is the ISO text of the UTC date and time of an instant.
func isoOf(unix int64) string {
	days, secs := unix/SecsPerDay, unix%SecsPerDay
	if secs < 0 {
		secs += SecsPerDay
		days--
	}
	y, m, d := J2Date(int(days) + UnixEpochJDate)
	return fmt.Sprintf("%04d-%02d-%02d %02d:%02d:%02d", y, m, d, secs/3600, secs/60%60, secs%60)
}

// TestRecordedPosixZones checks the zones of POSIX strings with and without rules against
// testdata/posix.tsv, which the reference server produced: the text that an instant has in the zone, in
// the Postgres style with the abbreviation, and the instant of a local time, around every transition
// of the zone in the years of the table, at its ends and far outside it.
func TestRecordedPosixZones(t *testing.T) {
	f, err := os.Open("testdata/posix.tsv")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	counts := map[string]int{}
	failed := 0
	fail := func(format string, args ...any) {
		t.Helper()
		if failed++; failed <= 30 {
			t.Errorf(format, args...)
		}
	}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if strings.HasPrefix(sc.Text(), "#") {
			continue
		}
		row := strings.Split(sc.Text(), "\t")
		z, ok := LookupZone(row[1])
		if !ok {
			t.Fatalf("zone %q of the corpus is not found", row[1])
		}
		switch row[0] {
		case "out":
			unix, _ := strconv.ParseInt(row[2], 10, 64)
			ts := (unix - (PostgresEpochJDate-UnixEpochJDate)*SecsPerDay) * UsecsPerSec
			tm, fsec, ok := Timestamp2Tm(ts, z)
			if !ok {
				fail("%s: timestamp2tm(%d) fails", row[1], unix)
				break
			}
			style, order := DateStyleOf("Postgres, MDY")
			if got := EncodeDateTime(&tm, fsec, true, -tm.GmtOff, tm.Zone, style, order); got != row[3] {
				fail("%s at %d is %q, recorded %q", row[1], unix, got, row[3])
			}
		case "in":
			want, _ := strconv.ParseInt(row[3], 10, 64)
			tm := Tm{}
			if n, _ := fmt.Sscanf(row[2], "%d-%d-%d %d:%d:%d", &tm.Year, &tm.Mon, &tm.Mday, &tm.Hour, &tm.Min, &tm.Sec); n != 6 {
				t.Fatalf("local time %q", row[2])
			}
			west, got := z.DetermineOffset(&tm)
			if got != want {
				fail("%s: local time %s is %d (offset %d), recorded %d", row[1], row[2], got, west, want)
			}
		default:
			t.Fatalf("row %q", sc.Text())
		}
		counts[row[0]]++
	}
	t.Logf("%v; %d mismatches", counts, failed)
	if counts["out"] < 5000 || counts["in"] < 2000 {
		t.Errorf("only %v rows read", counts)
	}
}

// A POSIX string is read as tzparse does: the forms that PostgreSQL accepts and the ones that it does not.
func TestPosixZoneStrings(t *testing.T) {
	for _, c := range []struct {
		spec, name string
	}{
		{"XXX3YYY", "XXX3YYY"},
		{"xxx3yyy,m3.2.0,m11.1.0", "XXX3YYY,M3.2.0,M11.1.0"},
		{"<+0330>-3:30<+0430>,J79/24,J263/24", "<+0330>-3:30<+0430>,J79/24,J263/24"},
		{"AAA-2BBB,M3.5.0,M10.5.0/3", "AAA-2BBB,M3.5.0,M10.5.0/3"},
		{"XXX3YYY;", "XXX3YYY;"}, // the semicolon is a letter of the DST abbreviation
		{"XXX3Y", "XXX3Y"},
		{"XXX3YYY,M3.2.0/167,M11.1.0/-167", "XXX3YYY,M3.2.0/167,M11.1.0/-167"},
		{"posixrules", "posixrules"},
		{"POSIXRULES", "posixrules"},
		{":america/new_york", "America/New_York"},
		{":posixrules", "posixrules"},
		{":POSIXRULES", "posixrules"},
		{"posix/America/New_York", "posix/America/New_York"},
		{"POSIX/europe/berlin", "posix/Europe/Berlin"},
		{":posix/Europe/Berlin", "posix/Europe/Berlin"},
		{"posix/UTC", "posix/UTC"},
		{"POSIX/XXX3YYY", "POSIX/XXX3YYY"}, // not a file: a POSIX string with a slash in the abbreviation
		// pg_toupper changes ASCII letters only
		{"<é>5", "<é>5"},
		{"ſ5", "ſ5"},
		{"é5ü,m3.2.0,m11.1.0", "é5ü,M3.2.0,M11.1.0"},
	} {
		z, ok := LookupZone(c.spec)
		if !ok || z.Name() != c.name {
			t.Errorf("%q = %v, %v; want %q", c.spec, z, ok, c.name)
		}
	}
	for _, bad := range []string{
		"XXX3YYY,M3.2.0,M14.1.0", "XXX3YYY,M3.2.0", "XXX3YYY,M3.2.0,M11.1.0,", "XXX3YYY,M3.2.0,M11.1.0x",
		"XXX3YYY,M3.6.0,M11.1.0", "XXX3YYY,M3.2.7,M11.1.0", "XXX3YYY,M3.2.0/168,M11.1.0", "XXX3YYY,J0,J100",
		"XXX3YYY,J366,J100", "XXX3YYY,366,100", "XXX3YYY4Z", "XXX3YYY,", "XXX3YYY;M3.2.0,M11.1.0", "<XXX3YYY", "<>3<>",
		":xxx3yyy", ":XXX3", "XXX3<YYY", "XXX3,M3.2.0,M11.1.0", "", strings.Repeat("A", 253) + "3YYY",
		"posix/posixrules", "posix//Europe/Berlin", "posix/", "posix/posix/Europe/Berlin", ":posix/xxx", "right/Europe/Berlin", "localtime",
	} {
		if _, ok := LookupZone(bad); ok {
			t.Errorf("%q is a zone", bad)
		}
	}
	// the abbreviations of a zone in other than ASCII letters keep their case
	if z, _ := LookupZone("é5ü,M3.2.0,M11.1.0"); z.OffsetAt(unixOf(2024, 7, 1, 12, 0, 0)) != (Offset{14400, true, "ü"}) {
		t.Errorf("é5ü: %v", z.OffsetAt(unixOf(2024, 7, 1, 12, 0, 0)))
	}
	// posixrules is America/New_York
	if z, _ := LookupZone(":posixrules"); z.OffsetAt(unixOf(2024, 7, 1, 12, 0, 0)) != (Offset{14400, true, "EDT"}) {
		t.Errorf("posixrules: %v", z.OffsetAt(unixOf(2024, 7, 1, 12, 0, 0)))
	}
	// the empty abbreviation that tzparse allows, unlike IANA
	if z, ok := LookupZone("5"); !ok || z.OffsetAt(0) != (Offset{18000, false, ""}) {
		t.Errorf(`"5" = %v, %v`, z, ok)
	}
	// pg_tzset rejects a name of more than TZ_STRLEN_MAX bytes before it looks at it
	if _, ok := LookupZone(strings.Repeat("A", 250) + "3YYY"); !ok {
		t.Error("a name of 254 bytes is not a zone")
	}
	if _, ok := LookupZone(strings.Repeat("A", 252) + "3YYY"); ok {
		t.Error("a name of 256 bytes is a zone")
	}
}

// The abbreviations of a zone with rules are the two of the string; perpetual daylight saving time (rules
// that never end the daylight saving time of any year) knows only the second. The rules J1/0,J365/25 end it
// in the common years but not in the leap years, so there both abbreviations are known.
func TestPosixZoneAbbrevs(t *testing.T) {
	z, _ := LookupZone("XXX3YYY,M3.2.0,M11.1.0")
	for _, c := range []struct {
		abbr      string
		known     bool
		west      int
		dst       bool
		wantKnown bool
	}{
		{"XXX", true, 10800, false, true}, {"YYY", true, 7200, true, true}, {"ZZZ", false, 0, false, false},
	} {
		known, fixed, west, dst := z.abbrevIsKnown(c.abbr)
		if known != c.wantKnown || (known && (!fixed || west != c.west || dst != c.dst)) {
			t.Errorf("%s = %v %v %d %v", c.abbr, known, fixed, west, dst)
		}
	}
	z, _ = LookupZone("AAA3BBB,J1/0,J365/25")
	if known, _, _, _ := z.abbrevIsKnown("AAA"); !known {
		t.Error("a zone with transitions in leap years does not know its standard abbreviation")
	}
	z, _ = LookupZone("AAA3BBB,0,365/99")
	if known, _, _, _ := z.abbrevIsKnown("AAA"); known {
		t.Error("perpetual DST knows its standard abbreviation")
	}
	if known, _, west, dst := z.abbrevIsKnown("BBB"); !known || west != 7200 || !dst {
		t.Errorf("perpetual DST: BBB = %v %d %v", known, west, dst)
	}
}

// The cache of the zones of POSIX strings is bounded, and a full one still keeps the string looked up last.
func TestPosixZoneCacheBounded(t *testing.T) {
	var last *Zone
	for i := 0; i < 2*posixZonesMax; i++ {
		var ok bool
		last, ok = LookupZone(fmt.Sprintf("%c%c%c3YYY,M3.2.0,M11.1.0", 'A'+i/676, 'A'+i/26%26, 'A'+i%26))
		if !ok {
			t.Fatal("not a zone")
		}
	}
	posixZones.Lock()
	n, m := len(posixZones.names), len(posixZones.zone)
	posixZones.Unlock()
	if n > posixZonesMax || m != n {
		t.Errorf("the cache holds %d names and %d zones, at most %d", n, m, posixZonesMax)
	}
	if again, _ := LookupZone(last.Name()); again != last {
		t.Error("the zone looked up last is not in the cache")
	}
}
