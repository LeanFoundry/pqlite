package pgdt

import (
	"math/rand/v2"
	"sync"
)

// A rule of a POSIX string says when a change of time takes effect (struct rule, localtime.c:84).
type posixRule struct {
	typ  int // julianDay, dayOfYear or monthNthDayOfWeek
	day  int // day number
	week int // week number
	mon  int // month number
	time int // transition time in seconds
}

const (
	julianDay         = iota // Jn: 1 is January 1, and February 29 is not counted
	dayOfYear                // n: 0 is January 1
	monthNthDayOfWeek        // Mm.n.d
)

// DAYSPERNYEAR; the day numbers of a rule go to 365 in a leap year too.
const daysPerYear = 365

// The default daylight saving rules of a POSIX string that has none (localtime.c:61).
const tzDefRuleString = ",M3.2.0,M11.1.0"

var monLengths = [2][12]int{
	{31, 28, 31, 30, 31, 30, 31, 31, 30, 31, 30, 31},
	{31, 29, 31, 30, 31, 30, 31, 31, 30, 31, 30, 31},
}

// tzScan reads a POSIX string; the end of the string reads as NUL, as it does in C.
type tzScan struct {
	s string
	i int
}

func (p *tzScan) peek() byte {
	if p.i < len(p.s) {
		return p.s[p.i]
	}
	return 0
}

// zname is getzname (localtime.c:625): the abbreviation, which ends at a digit, comma, minus or plus sign.
// qzname is getqzname (localtime.c:645) for one in angle brackets, which ends at the closing bracket.
func (p *tzScan) zname() string {
	start := p.i
	for c := p.peek(); c != 0 && !isDigit(c) && c != ',' && c != '-' && c != '+'; c = p.peek() {
		p.i++
	}
	return p.s[start:p.i]
}

func (p *tzScan) qzname() (string, bool) {
	start := p.i
	for p.peek() != 0 && p.peek() != '>' {
		p.i++
	}
	name := p.s[start:p.i]
	if p.peek() != '>' {
		return "", false
	}
	p.i++
	return name, true
}

// abbrev reads the abbreviation of a standard or daylight saving time, in angle brackets or not.
func (p *tzScan) abbrev() (string, bool) {
	if p.peek() == '<' {
		p.i++
		return p.qzname()
	}
	return p.zname(), true
}

// num is getnum (localtime.c:665): a number from min to max.
func (p *tzScan) num(min, max int) (int, bool) {
	if !isDigit(p.peek()) {
		return 0, false
	}
	n := 0
	for isDigit(p.peek()) {
		n = n*10 + int(p.peek()-'0')
		if n > max {
			return 0, false // illegal value
		}
		p.i++
	}
	return n, n >= min
}

// secs is getsecs (localtime.c:700): a number of seconds in hh[:mm[:ss]] form. The hours go to
// 167 for quasi-POSIX rules like "M10.4.6/26"; the seconds go to 60 for leap seconds.
func (p *tzScan) secs() (int, bool) {
	h, ok := p.num(0, HoursPerDay*DaysPerWeek-1)
	if !ok {
		return 0, false
	}
	secs := h * SecsPerHour
	if p.peek() == ':' {
		p.i++
		m, ok := p.num(0, MinsPerHour-1)
		if !ok {
			return 0, false
		}
		secs += m * SecsPerMinute
		if p.peek() == ':' {
			p.i++
			s, ok := p.num(0, SecsPerMinute)
			if !ok {
				return 0, false
			}
			secs += s
		}
	}
	return secs, true
}

// offset is getoffset (localtime.c:767): an offset in [+-]hh[:mm[:ss]] form.
func (p *tzScan) offset() (int, bool) {
	neg := false
	switch p.peek() {
	case '-':
		neg = true
		p.i++
	case '+':
		p.i++
	}
	secs, ok := p.secs()
	if neg {
		secs = -secs
	}
	return secs, ok
}

// rule is getrule (localtime.c:797): a rule in the form date[/time].
func (p *tzScan) rule() (r posixRule, ok bool) {
	switch c := p.peek(); {
	case c == 'J':
		r.typ = julianDay
		p.i++
		if r.day, ok = p.num(1, daysPerYear); !ok {
			return r, false
		}
	case c == 'M':
		r.typ = monthNthDayOfWeek
		p.i++
		if r.mon, ok = p.num(1, MonthsPerYear); !ok || p.peek() != '.' {
			return r, false
		}
		p.i++
		if r.week, ok = p.num(1, 5); !ok || p.peek() != '.' {
			return r, false
		}
		p.i++
		if r.day, ok = p.num(0, DaysPerWeek-1); !ok {
			return r, false
		}
	case isDigit(c):
		r.typ = dayOfYear
		if r.day, ok = p.num(0, daysPerYear); !ok { // DAYSPERLYEAR - 1
			return r, false
		}
	default:
		return r, false // invalid format
	}
	if p.peek() == '/' {
		p.i++ // time specified
		r.time, ok = p.offset()
		return r, ok
	}
	r.time = 2 * SecsPerHour // default = 2:00:00
	return r, true
}

// transtime is transtime (localtime.c:874): the year-relative time of the transition of the rule, when
// the offset from UT is offset.
func transtime(year int, r posixRule, offset int) int {
	leap := 0
	if isLeap(year) {
		leap = 1
	}
	value := 0
	switch r.typ {
	case julianDay:
		// Jn - Julian day, 1 == January 1, 60 == March 1 even in leap years. In non-leap years, or if
		// the day number is 59 or less, just add one day times the day number-1 to the time of
		// January 1, midnight, to get the day.
		value = (r.day - 1) * SecsPerDay
		if leap == 1 && r.day >= 60 {
			value += SecsPerDay
		}
	case dayOfYear:
		// n - day of year. Just add one day times the day number to the time of January 1, midnight.
		value = r.day * SecsPerDay
	case monthNthDayOfWeek:
		// Mm.n.d - nth "dth day" of month m. Use Zeller's Congruence to get the day of the week of the
		// first day of the month.
		m1 := (r.mon+9)%12 + 1
		yy0 := year
		if r.mon <= 2 {
			yy0 = year - 1
		}
		yy1, yy2 := yy0/100, yy0%100
		dow := ((26*m1-2)/10 + 1 + yy2 + yy2/4 + yy1/4 - 2*yy1) % 7
		if dow < 0 {
			dow += DaysPerWeek
		}
		// "dow" is the day of the week of the first day of the month. Get the day of the month
		// (zero-origin) of the first "dth day" of the month.
		d := r.day - dow
		if d < 0 {
			d += DaysPerWeek
		}
		for i := 1; i < r.week; i++ {
			if d+DaysPerWeek >= monLengths[leap][r.mon-1] {
				break
			}
			d += DaysPerWeek
		}
		// "d" is the day of the month (zero-origin) of the day we want.
		value = d * SecsPerDay
		for i := 0; i < r.mon-1; i++ {
			value += monLengths[leap][i] * SecsPerDay
		}
	}
	// "value" is the year-relative time of 00:00:00 UT on the day in question. To get the year-relative
	// time of the specified local time on that day, add the transition time and the current offset from UT.
	return value + r.time + offset
}

// posixZones keeps the zones that tzparse made, as pg_tzset keeps its cache. It holds at most
// posixZonesMax names, so that names from a client cannot fill the memory; when it is full, a name picked at
// random makes room.
var posixZones struct {
	sync.Mutex
	zone  map[string]*Zone // upper-case name -> zone
	names []string
}

const posixZonesMax = 512

// tzparse is tzparse (localtime.c:950) of a POSIX section 8-style string such as EST5EDT,M3.2.0,M11.1.0,
// without the case of "GMT" that pg_tzset gives to the last-ditch mode. The string must be in upper
// case, which makes it the name of the zone. A string without daylight saving time gives a zone of
// one type, a string with it a zone that has the transitions of the rules for the years 1770 to 2769 and
// repeats every 400 years outside them. A daylight saving name without rules has ",M3.2.0,M11.1.0".
func tzparse(name string) (*Zone, bool) {
	posixZones.Lock()
	z, ok := posixZones.zone[name]
	posixZones.Unlock()
	if ok {
		return z, true
	}
	z, ok = tzparseUncached(name)
	if !ok {
		return nil, false
	}
	posixZones.Lock()
	defer posixZones.Unlock()
	if known, dup := posixZones.zone[name]; dup {
		return known, true
	}
	if posixZones.zone == nil {
		posixZones.zone = map[string]*Zone{}
	}
	if len(posixZones.names) < posixZonesMax {
		posixZones.names = append(posixZones.names, name)
	} else {
		i := rand.IntN(posixZonesMax)
		delete(posixZones.zone, posixZones.names[i])
		posixZones.names[i] = name
	}
	posixZones.zone[name] = z
	return z, true
}

func tzparseUncached(name string) (*Zone, bool) {
	p := &tzScan{s: name}
	stdname, ok := p.abbrev()
	if !ok || p.peek() == 0 { // we allow empty STD abbrev, unlike IANA
		return nil, false
	}
	stdoffset, ok := p.offset()
	if !ok {
		return nil, false
	}
	if p.peek() == 0 { // only standard time
		return &Zone{name: name, fixed: Offset{West: stdoffset, Abbrev: stdname}}, true
	}
	dstname, ok := p.abbrev()
	if !ok || dstname == "" {
		return nil, false
	}
	dstoffset := stdoffset - SecsPerHour
	if c := p.peek(); c != 0 && c != ',' && c != ';' {
		if dstoffset, ok = p.offset(); !ok {
			return nil, false
		}
	}
	if p.peek() == 0 {
		p.s, p.i = tzDefRuleString, 0
	}
	// The other case of C, a string that goes on after the offset but not with rules, is an error: its
	// load_ok is never true.
	if c := p.peek(); c != ',' && c != ';' {
		return nil, false
	}
	p.i++
	start, ok := p.rule()
	if !ok || p.peek() != ',' {
		return nil, false
	}
	p.i++
	end, ok := p.rule()
	if !ok || p.peek() != 0 {
		return nil, false
	}

	// Two transitions per year, from EPOCH_YEAR forward.
	sp := &tzState{
		ttis:  []tzType{{-stdoffset, false, 0}, {-dstoffset, true, len(stdname) + 1}},
		chars: []byte(stdname + "\x00" + dstname + "\x00"),
	}
	// janfirst is the time of January 1 of year yearbeg, as many years before EPOCH_YEAR as the table
	// goes back.
	janfirst := int64(0)
	yearbeg := epochYear
	for yearbeg > epochYear-yearsPerRepeat/2 {
		yearbeg--
		yearsecs := daysPerYear * SecsPerDay
		if isLeap(yearbeg) {
			yearsecs += SecsPerDay
		}
		janfirst -= int64(yearsecs)
	}
	yearlim := yearbeg + yearsPerRepeat + 1
	year := yearbeg
	for ; year < yearlim; year++ {
		starttime, endtime := transtime(year, start, stdoffset), transtime(year, end, dstoffset)
		yearsecs := daysPerYear * SecsPerDay
		if isLeap(year) {
			yearsecs += SecsPerDay
		}
		reversed := endtime < starttime
		if reversed {
			starttime, endtime = endtime, starttime
		}
		if reversed || (starttime < endtime && endtime-starttime < yearsecs+(stdoffset-dstoffset)) {
			if tzMaxTimes-2 < len(sp.ats) {
				break
			}
			sp.ats = append(sp.ats, janfirst+int64(starttime), janfirst+int64(endtime))
			sp.types = append(sp.types, b2u8(!reversed), b2u8(reversed))
			yearlim = year + yearsPerRepeat + 1
		}
		janfirst += int64(yearsecs)
	}
	switch {
	case len(sp.ats) == 0:
		// Perpetual DST.
		sp.ttis = sp.ttis[1:]
	case year-yearbeg > yearsPerRepeat:
		sp.goback, sp.goahead = true, true
	}
	return &Zone{name: name, rules: sp}, true
}

func b2u8(b bool) uint8 {
	if b {
		return 1
	}
	return 0
}
