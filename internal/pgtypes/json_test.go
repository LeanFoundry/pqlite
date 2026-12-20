package pgtypes

import (
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgdt"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
)

func TestJSONText(t *testing.T) {
	ty, _ := Lookup(pgoid.JSONOID)
	for _, in := range []string{`{"a": 1, "b": [true, null, "x"], "a": 2}`, `  [1, 2.50, -3e2]  `, `"stré\n"`, `null`} {
		d, err := ty.In(in, -1, nil)
		if err != nil || d != in {
			t.Fatalf("In(%q) = %v, %v; want the text unchanged", in, d, err)
		}
		if out, err := ty.Out(d, nil); err != nil || out != in {
			t.Errorf("Out = %q, %v", out, err)
		}
		if b, err := ty.Send(d, nil); err != nil || string(b) != in {
			t.Errorf("Send = %q, %v", b, err)
		}
		if d2, err := ty.Recv([]byte(in), -1, nil); err != nil || d2 != in {
			t.Errorf("Recv = %v, %v", d2, err)
		}
	}
	if _, err := ty.In(`{"a":`, -1, nil); err == nil || err.(*pgerr.Error).Code != pgerr.InvalidTextRepresentation {
		t.Errorf("In of bad text: %v", err)
	}
	if _, err := ty.Recv([]byte(`{a:1}`), -1, nil); err == nil || err.(*pgerr.Error).Detail != `Token "a" is invalid.` {
		t.Errorf("Recv of bad text: %v", err)
	}
	if _, err := ty.Recv([]byte("\"\xff\""), -1, nil); err == nil {
		t.Error("Recv of bytes that are not UTF-8 succeeded")
	}
}

func TestJSONEncodeDateTime(t *testing.T) {
	env := DefaultEnv()
	env.DateStyle = "German, DMY" // json forces the style
	env.Zone, _ = pgdt.LookupZone("America/New_York")
	date := func(s string) Datum { d, err := DateIn(s, DefaultEnv()); must(t, err); return d }
	ts := func(s string, tz bool) Datum { d, err := timestampIn(s, -1, DefaultEnv(), tz); must(t, err); return d }
	for _, c := range []struct {
		oid  uint32
		d    Datum
		want string
	}{
		{pgoid.DATEOID, date("2024-02-29"), "2024-02-29"},
		{pgoid.DATEOID, date("infinity"), "infinity"},
		{pgoid.DATEOID, date("-infinity"), "-infinity"},
		{pgoid.DATEOID, date("0044-03-15 BC"), "0044-03-15 BC"},
		{pgoid.TIMESTAMPOID, ts("2024-02-29 13:45:00.5", false), "2024-02-29T13:45:00.5"},
		{pgoid.TIMESTAMPOID, ts("1999-12-31 23:59:59", false), "1999-12-31T23:59:59"},
		{pgoid.TIMESTAMPOID, ts("-infinity", false), "-infinity"},
		{pgoid.TIMESTAMPTZOID, ts("2024-07-01 12:00:00+00", true), "2024-07-01T08:00:00-04:00"},
		{pgoid.TIMESTAMPTZOID, ts("2024-01-01 12:00:00.25+00", true), "2024-01-01T07:00:00.25-05:00"},
		{pgoid.TIMESTAMPTZOID, ts("infinity", true), "infinity"},
	} {
		got, err := JSONEncodeDateTime(c.oid, c.d, env)
		if err != nil || got != c.want {
			t.Errorf("oid %d %v: got %q, %v; want %q", c.oid, c.d, got, err, c.want)
		}
	}
	if _, err := JSONEncodeDateTime(pgoid.TEXTOID, "x", env); err == nil {
		t.Error("a text was encoded as a date")
	}
}

// A datetime item of a jsonpath is printed in its own zone, whatever the zone of the session is.
func TestJSONEncodeDatetimeItem(t *testing.T) {
	for _, c := range []struct {
		oid  uint32
		d    Datum
		tz   int
		want string
	}{
		{pgoid.TIMEOID, int64(12*3600+34*60+56)*1000000 + 789000, 0, "12:34:56.789"},
		{pgoid.TIMETZOID, pgdt.TimeTzPack(int64(12*3600)*1000000, -5*3600), 0, "12:00:00+05:00"},
		{pgoid.TIMETZOID, pgdt.TimeTzPack(int64(12*3600)*1000000, 3*3600+30*60), 0, "12:00:00-03:30"},
		{pgoid.TIMESTAMPTZOID, int64(6278*86400+12*3600) * 1000000, 0, "2017-03-10T12:00:00+00:00"},
		{pgoid.TIMESTAMPTZOID, int64(6278*86400+12*3600) * 1000000, 8 * 3600, "2017-03-10T04:00:00-08:00"},
		{pgoid.TIMESTAMPTZOID, int64(6278*86400+12*3600) * 1000000, -(5*3600 + 30*60), "2017-03-10T17:30:00+05:30"},
		{pgoid.DATEOID, int64(6278), 0, "2017-03-10"},
		{pgoid.TIMESTAMPOID, int64(6278*86400+12*3600) * 1000000, 0, "2017-03-10T12:00:00"},
	} {
		got, err := JSONEncodeDatetimeItem(c.oid, c.d, c.tz)
		if err != nil || got != c.want {
			t.Errorf("oid %d %v tz %d: got %q, %v; want %q", c.oid, c.d, c.tz, got, err, c.want)
		}
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
