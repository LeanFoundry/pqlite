package session

import "testing"

// TestIntervalPrecisionWarning: a precision above 6 is reduced to 6 with a WARNING that points at the type, as
// for timestamp; interval(-1) is a syntax error and a field list passes its typmod to the literal.
func TestIntervalPrecisionWarning(t *testing.T) {
	s := open(t, nil)
	const q = "SELECT '1.1234567 sec'::interval(7)"
	c := mustRun(t, s, q)
	if len(c.notices) != 1 {
		t.Fatalf("%d notices, want 1", len(c.notices))
	}
	if n := c.notices[0]; n.Severity != "WARNING" || n.Code != "22023" || n.Message != "INTERVAL(7) precision reduced to maximum allowed, 6" {
		t.Errorf("notice %s %s %q", n.Severity, n.Code, n.Message)
	}
	if got := c.sets[0].rows[0][0]; got != "00:00:01.123457" {
		t.Errorf("value %s", got)
	}
	c = mustRun(t, s, "CREATE TABLE ivw (a interval(8), b interval second(9))")
	if len(c.notices) != 2 || c.notices[0].Message != "INTERVAL(8) precision reduced to maximum allowed, 6" ||
		c.notices[1].Message != "INTERVAL(9) precision reduced to maximum allowed, 6" {
		t.Errorf("CREATE TABLE: notices %v", c.notices)
	}
	if got := mustRun(t, s, "SELECT format_type(atttypid, atttypmod) FROM pg_attribute WHERE attrelid = 'ivw'::regclass AND attnum > 0 ORDER BY attnum").sets[0].rows; got[0][0] != "interval(6)" || got[1][0] != "interval second(6)" {
		t.Errorf("column types %v", got)
	}
	_, err := run(s, "SELECT '1 day'::interval(-1)")
	wantErr(t, err, "42601", `syntax error at or near "-"`)
	// the same in a typed literal, which the expression parser reads by another path
	_, err = run(s, "SELECT interval(-1) '1 day'")
	if pe := wantErr(t, err, "42601", `syntax error at or near "-"`); pe.Position != 17 {
		t.Errorf("interval(-1) '1 day': position %d, want 17", pe.Position)
	}
	_, err = run(s, "SELECT interval(3)")
	wantErr(t, err, "42601", "syntax error at end of input")
	if got := mustRun(t, s, "SELECT interval(3) '1.2345 sec'").sets[0].rows[0][0]; got != "00:00:01.235" {
		t.Errorf("interval(3) literal: %s", got)
	}
	// the typmod of a typed literal reaches interval_in: a bare 1 is a year, then months are cut off
	if got := mustRun(t, s, "SELECT interval '1' year, interval '1' second, interval '1 year 7 mon' year").sets[0].rows[0]; got[0] != "1 year" || got[1] != "00:00:01" || got[2] != "1 year" {
		t.Errorf("typed literals %v", got)
	}
}

// TestSetTimeZoneInterval: SET TIME ZONE INTERVAL is flattened to INTERVAL '<text in the session style>' and
// checked as check_timezone does (variable.c:268): hours and minutes are the offset west of Greenwich, months and
// days are errors.
func TestSetTimeZoneInterval(t *testing.T) {
	s := open(t, nil)
	for _, c := range []struct{ set, want string }{
		{"SET TIME ZONE INTERVAL '+05:30' HOUR TO MINUTE", "<+05:30>-05:30"},
		{"SET TIME ZONE INTERVAL '-08:00' HOUR TO MINUTE", "<-08>+08"},
		{"SET TIME ZONE INTERVAL '2 hours'", "<+02>-02"},
		{"SET TIME ZONE INTERVAL '3' HOUR", "<+03>-03"},
		{"SET IntervalStyle = sql_standard; SET TIME ZONE INTERVAL '+1:30' HOUR TO MINUTE", "<+01:30>-01:30"},
		{"SET IntervalStyle = iso_8601; SET TIME ZONE INTERVAL '-1:30' HOUR TO MINUTE", "<-01:30>+01:30"},
	} {
		mustRun(t, s, c.set)
		if got := mustRun(t, s, "SHOW TimeZone").sets[0].rows[0][0]; got != c.want {
			t.Errorf("%s: TimeZone %s, want %s", c.set, got, c.want)
		}
	}
	mustRun(t, s, "SET IntervalStyle = postgres_verbose") // the flattened text is in the style of the session
	for _, c := range []struct{ set, msg, detail string }{
		{"SET TIME ZONE INTERVAL '1 day'", `invalid value for parameter "TimeZone": "INTERVAL '@ 1 day'"`, "Cannot specify days in time zone interval."},
		{"SET TIME ZONE INTERVAL '1 mon'", `invalid value for parameter "TimeZone": "INTERVAL '@ 1 mon'"`, "Cannot specify months in time zone interval."},
		{"SET TIME ZONE INTERVAL '168 hours'", `invalid value for parameter "TimeZone": "INTERVAL '@ 168 hours'"`, "UTC timezone offset is out of range."},
	} {
		_, err := run(s, c.set)
		if pe := wantErr(t, err, "22023", c.msg); pe.Detail != c.detail {
			t.Errorf("%s: detail %q, want %q", c.set, pe.Detail, c.detail)
		}
	}
}

// TestSetTimeZoneIntervalWarning: SET TIME ZONE INTERVAL(7) reduces the precision with the WARNING of
// intervaltypmodin, which comes before an error of the same statement.
func TestSetTimeZoneIntervalWarning(t *testing.T) {
	s := open(t, nil)
	const warning = "INTERVAL(7) precision reduced to maximum allowed, 6"
	c := mustRun(t, s, "SET TIME ZONE INTERVAL(7) '1 hour'")
	if len(c.notices) != 1 || c.notices[0].Severity != "WARNING" || c.notices[0].Code != "22023" || c.notices[0].Message != warning {
		t.Errorf("notices %v, want the WARNING", c.notices)
	}
	if got := mustRun(t, s, "SHOW TimeZone").sets[0].rows[0][0]; got != "<+01>-01" {
		t.Errorf("TimeZone %s", got)
	}
	c, err := run(s, "SET TIME ZONE INTERVAL(7) '1 day'")
	wantErr(t, err, "22023", `invalid value for parameter "TimeZone": "INTERVAL '1 day'"`)
	if len(c.notices) != 1 || c.notices[0].Message != warning {
		t.Errorf("notices %v, want the WARNING before the error", c.notices)
	}
	c = mustRun(t, s, "SET TIME ZONE INTERVAL(6) '1 hour'")
	if len(c.notices) != 0 {
		t.Errorf("precision 6: notices %v", c.notices)
	}
}

// TestTimeZoneIntervalText: a TimeZone text that starts with interval is read by interval_in, whose error
// reaches the user as it is (variable.c:300), and one of another shape is an invalid value.
func TestTimeZoneIntervalText(t *testing.T) {
	s := open(t, nil)
	for _, q := range []string{"SET TIME ZONE 'interval ''garbage'''", "SELECT set_config('TimeZone', 'interval ''garbage''', false)"} {
		_, err := run(s, q)
		wantErr(t, err, "22007", `invalid input syntax for type interval: "garbage"`)
	}
	_, err := run(s, "SET TIME ZONE 'interval 1 day'")
	wantErr(t, err, "22023", `invalid value for parameter "TimeZone": "interval 1 day"`)
	mustRun(t, s, "SET TIME ZONE 'interval ''1 hour'''")
	if got := mustRun(t, s, "SHOW TimeZone").sets[0].rows[0][0]; got != "<+01>-01" {
		t.Errorf("TimeZone %s", got)
	}
}

// TestIntervalOnConflict: an interval UNIQUE column conflicts by span, so '30 days' and '1 mon' are one key.
func TestIntervalOnConflict(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE ivc (v interval UNIQUE, n integer)")
	mustRun(t, s, "INSERT INTO ivc VALUES ('1 mon', 1)")
	if c := mustRun(t, s, "INSERT INTO ivc VALUES ('30 days', 2) ON CONFLICT (v) DO NOTHING"); c.tags[0] != "INSERT 0 0" {
		t.Errorf("DO NOTHING: tag %q, want INSERT 0 0", c.tags[0])
	}
	mustRun(t, s, "INSERT INTO ivc VALUES ('30 days', 3) ON CONFLICT (v) DO UPDATE SET n = excluded.n")
	got := mustRun(t, s, "SELECT v, n FROM ivc").sets[0].rows
	if len(got) != 1 || got[0][0] != "1 mon" || got[0][1] != "3" {
		t.Errorf("rows %v, want [[1 mon 3]]", got)
	}
	_, err := run(s, "INSERT INTO ivc VALUES ('720:00:00', 4)")
	wantErr(t, err, "23505", `duplicate key value violates unique constraint "ivc_v_key"`)
}

// TestEnvKeyHasIntervalStyle: the plan cache is shared by all sessions and an interval literal or cast folds with
// the IntervalStyle of the session, so the style is part of its key.
func TestEnvKeyHasIntervalStyle(t *testing.T) {
	s := open(t, nil)
	keys := map[string]string{}
	for _, style := range []string{"postgres", "postgres_verbose", "sql_standard", "iso_8601"} {
		mustRun(t, s, "SET IntervalStyle = "+style)
		_, key := s.env()
		if other, dup := keys[key]; dup {
			t.Errorf("the styles %s and %s have the key %q", other, style, key)
		}
		keys[key] = style
	}
}
