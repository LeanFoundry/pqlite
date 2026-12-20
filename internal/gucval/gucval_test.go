package gucval

import "testing"

func TestParseInt(t *testing.T) {
	type res struct {
		v    int64
		hint string
		ok   bool
	}
	timeHint := `Valid units for this parameter are "us", "ms", "s", "min", "h", and "d".`
	memHint := `Valid units for this parameter are "B", "kB", "MB", "GB", and "TB".`
	for _, tc := range []struct {
		in, unit string
		want     res
	}{
		{"0", "", res{0, "", true}},
		{"42", "", res{42, "", true}},
		{"  -7", "", res{-7, "", true}},
		{"+7", "", res{7, "", true}},
		{"0x10", "", res{16, "", true}},
		{"010", "", res{8, "", true}},
		{"1.5", "", res{2, "", true}},
		{"2.5", "", res{2, "", true}},
		{"0.5", "", res{0, "", true}},
		{".5", "", res{0, "", true}},
		{"1e3", "", res{1000, "", true}},
		{"1E3", "", res{1000, "", true}},
		{"3000000000", "", res{0, "Value exceeds integer range.", false}},
		{"-3000000000", "", res{0, "Value exceeds integer range.", false}},
		{"99999999999999999999", "", res{0, "Value exceeds integer range.", false}},
		{"1e20", "", res{0, "Value exceeds integer range.", false}},
		{"-1e20", "", res{0, "Value exceeds integer range.", false}},
		{"1e999", "", res{0, "", false}},
		{"", "", res{0, "", false}},
		{"abc", "", res{0, "", false}},
		{"0128", "kB", res{0, memHint, false}},
		{"0128", "", res{0, "", false}},
		{"inf", "kB", res{0, "", false}},
		{"-inf", "kB", res{0, "", false}},
		{"1e999", "kB", res{0, "", false}},
		{"3000000000", "kB", res{0, "Value exceeds integer range.", false}},
		{"1e20", "kB", res{0, "Value exceeds integer range.", false}},
		{"0x80", "kB", res{128, "", true}},
		{"1 parsec", "kB", res{0, memHint, false}},
		{"NaN", "", res{0, "", false}},
		{"inf", "", res{0, "", false}},
		{"1 2", "", res{0, "", false}},
		{"5s", "", res{0, "", false}},
		{"5", "ms", res{5, "", true}},
		{"5s", "ms", res{5000, "", true}},
		{"5 s", "ms", res{5000, "", true}},
		{"5s ", "ms", res{5000, "", true}},
		{"1min", "ms", res{60000, "", true}},
		{"1h", "ms", res{3600000, "", true}},
		{"1d", "ms", res{86400000, "", true}},
		{"1500us", "ms", res{2, "", true}},
		{"2500us", "ms", res{2, "", true}},
		{"0.5s", "ms", res{500, "", true}},
		{"1.5e3", "ms", res{1500, "", true}},
		{"1.5h", "ms", res{5400000, "", true}},
		{"1500ms", "s", res{2, "", true}},
		{"1d", "s", res{86400, "", true}},
		{"2min", "s", res{120, "", true}},
		{"30.1min", "s", res{1806, "", true}},
		{"5 parsecs", "ms", res{0, timeHint, false}},
		{"5s ms", "ms", res{0, timeHint, false}},
		{"5S", "ms", res{0, timeHint, false}},
		{"1MB", "ms", res{0, timeHint, false}},
		{"1MB", "kB", res{1024, "", true}},
		{"1GB", "kB", res{1 << 20, "", true}},
		{"1TB", "kB", res{1 << 30, "", true}},
		{"1kB", "kB", res{1, "", true}},
		{"100B", "kB", res{0, "", true}},
		{"1536B", "kB", res{2, "", true}},
		{"30.1GB", "kB", res{30822 * 1024, "", true}},
		{"1kb", "kB", res{0, memHint, false}},
		{"1s", "kB", res{0, memHint, false}},
		{"5s", "kB", res{0, memHint, false}},
	} {
		v, hint, ok := ParseInt(tc.in, tc.unit)
		if got := (res{v, hint, ok}); got != tc.want {
			t.Errorf("ParseInt(%q, %q) = %+v, want %+v", tc.in, tc.unit, got, tc.want)
		}
	}
}

func TestFormatInt(t *testing.T) {
	for _, tc := range []struct {
		v     int64
		unit  string
		units bool
		want  string
	}{
		{0, "ms", true, "0"},
		{-1, "ms", true, "-1"},
		{5000, "ms", true, "5s"},
		{5000, "ms", false, "5000"},
		{1500, "ms", true, "1500ms"},
		{60000, "ms", true, "1min"},
		{86400000, "ms", true, "1d"},
		{90000, "ms", true, "90s"},
		{7200000, "ms", true, "2h"},
		{1, "ms", true, "1ms"},
		{60, "s", true, "1min"},
		{45, "s", true, "45s"},
		{4096, "kB", true, "4MB"},
		{4097, "kB", true, "4097kB"},
		{1 << 20, "kB", true, "1GB"},
		{1 << 30, "kB", true, "1TB"},
		{64, "kB", true, "64kB"},
		{42, "", true, "42"},
	} {
		if got := FormatInt(tc.v, tc.unit, tc.units); got != tc.want {
			t.Errorf("FormatInt(%d, %q, %v) = %q, want %q", tc.v, tc.unit, tc.units, got, tc.want)
		}
	}
}
