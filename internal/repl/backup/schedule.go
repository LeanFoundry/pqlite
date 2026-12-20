package backup

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Schedule is a parsed five field cron expression: minute, hour, day of
// month, month, day of week (0 is Sunday). Each field accepts *, numbers,
// ranges a-b, lists a,b and steps (*/n, a-b/n, a/n). As in Vixie cron, a day
// matches when both day fields match if either begins with *, otherwise when
// one of them matches.
type Schedule struct {
	minute, hour, dom, month, dow uint64
	domStar, dowStar              bool
	spec                          string
}

type fieldSpec struct {
	name     string
	min, max int
}

var scheduleFields = [5]fieldSpec{
	{"minute", 0, 59},
	{"hour", 0, 23},
	{"day of month", 1, 31},
	{"month", 1, 12},
	{"day of week", 0, 6},
}

// ParseSchedule parses a five field cron expression.
func ParseSchedule(spec string) (Schedule, error) {
	fields := strings.Fields(spec)
	if len(fields) != 5 {
		return Schedule{}, fmt.Errorf("backup: schedule %q needs 5 fields, has %d", spec, len(fields))
	}
	var bits [5]uint64
	for i, f := range fields {
		b, err := parseField(f, scheduleFields[i])
		if err != nil {
			return Schedule{}, fmt.Errorf("backup: schedule %q: %w", spec, err)
		}
		bits[i] = b
	}
	return Schedule{
		minute: bits[0], hour: bits[1], dom: bits[2], month: bits[3], dow: bits[4],
		domStar: strings.HasPrefix(fields[2], "*"),
		dowStar: strings.HasPrefix(fields[4], "*"),
		spec:    strings.Join(fields, " "),
	}, nil
}

func parseField(f string, spec fieldSpec) (uint64, error) {
	var bits uint64
	for _, part := range strings.Split(f, ",") {
		rng, stepStr, hasStep := strings.Cut(part, "/")
		step := 1
		if hasStep {
			n, err := parseNumber(stepStr)
			if err != nil || n < 1 {
				return 0, fmt.Errorf("%s: invalid step %q", spec.name, stepStr)
			}
			step = n
		}
		lo, hi := spec.min, spec.max
		switch {
		case rng == "*":
		case strings.Contains(rng, "-"):
			a, b, _ := strings.Cut(rng, "-")
			var err1, err2 error
			lo, err1 = parseNumber(a)
			hi, err2 = parseNumber(b)
			if err1 != nil || err2 != nil {
				return 0, fmt.Errorf("%s: invalid range %q", spec.name, rng)
			}
		default:
			n, err := parseNumber(rng)
			if err != nil {
				return 0, fmt.Errorf("%s: invalid value %q", spec.name, rng)
			}
			lo = n
			if !hasStep {
				hi = n
			}
		}
		if lo < spec.min || hi > spec.max || lo > hi {
			return 0, fmt.Errorf("%s: %q is outside %d-%d", spec.name, part, spec.min, spec.max)
		}
		for v := lo; v <= hi; v += step {
			bits |= 1 << uint(v)
		}
	}
	return bits, nil
}

func parseNumber(s string) (int, error) {
	if s == "" || len(s) > 4 {
		return 0, fmt.Errorf("invalid number %q", s)
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return 0, fmt.Errorf("invalid number %q", s)
		}
	}
	return strconv.Atoi(s)
}

// String returns the expression with single spaces.
func (s Schedule) String() string { return s.spec }

func has(bits uint64, v int) bool { return bits&(1<<uint(v)) != 0 }

func (s Schedule) dayMatches(t time.Time) bool {
	dom := has(s.dom, t.Day())
	dow := has(s.dow, int(t.Weekday()))
	if s.domStar || s.dowStar {
		return dom && dow
	}
	return dom || dow
}

// Next returns the first matching minute strictly after t, in t's location,
// or the zero time if the expression never matches within five years, as with
// "0 0 31 2 *".
func (s Schedule) Next(t time.Time) time.Time {
	loc := t.Location()
	t = time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), t.Minute(), 0, 0, loc).Add(time.Minute)
	limit := t.AddDate(5, 0, 0)
	for t.Before(limit) {
		y, mo, d := t.Date()
		h := t.Hour()
		switch {
		case !has(s.month, int(mo)):
			t = advance(t, time.Date(y, mo+1, 1, 0, 0, 0, 0, loc))
		case !s.dayMatches(t):
			t = advance(t, time.Date(y, mo, d+1, 0, 0, 0, 0, loc))
		case !has(s.hour, h):
			t = advance(t, time.Date(y, mo, d, h+1, 0, 0, 0, loc))
		case !has(s.minute, t.Minute()):
			t = t.Add(time.Minute)
		default:
			return t
		}
	}
	return time.Time{}
}

// advance returns next, or t plus an hour if a clock change would move it back.
func advance(t, next time.Time) time.Time {
	if next.After(t) {
		return next
	}
	return t.Add(time.Hour)
}
