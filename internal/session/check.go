package session

import (
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/LeanFoundry/pqlite/internal/analyze"
	"github.com/LeanFoundry/pqlite/internal/gucval"
	"github.com/LeanFoundry/pqlite/internal/pgdt"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// checkApplicationName is check_application_name: bytes that are not printable
// ASCII are written as \xNN.
func checkApplicationName(s *Session, v *gucVar, in string) (string, *checkError) {
	var b strings.Builder
	for i := 0; i < len(in); i++ {
		if c := in[i]; c < 32 || c > 126 {
			fmt.Fprintf(&b, `\x%02x`, c)
		} else {
			b.WriteByte(c)
		}
	}
	return b.String(), nil
}

// checkClientEncoding accepts the names of UTF8 and SQL_ASCII, which need no
// conversion, in the spellings PostgreSQL accepts: case and punctuation do not
// count.
func checkClientEncoding(s *Session, v *gucVar, in string) (string, *checkError) {
	var key strings.Builder
	for _, c := range []byte(lower(in)) {
		if c >= 'a' && c <= 'z' || c >= '0' && c <= '9' {
			key.WriteByte(c)
		}
	}
	switch key.String() {
	case "utf8", "unicode":
		if in == "UNICODE" { // the one alias PostgreSQL keeps as written
			return in, nil
		}
		return "UTF8", nil
	case "sqlascii":
		return "SQL_ASCII", nil
	}
	return "", &checkError{}
}

// locales are the locale names the server knows: the C locale and the UTF-8
// locale most hosts have.
var locales = []string{"", "C", "POSIX", "C.UTF-8", "C.utf8", "en_US.UTF-8", "en_US.utf8"}

func checkLocale(s *Session, v *gucVar, in string) (string, *checkError) {
	if slices.Contains(locales, in) {
		return in, nil
	}
	return "", &checkError{}
}

// checkTableAccessMethod is check_default_table_access_method (tableamapi.c:102) with heap as the only
// table access method, the one pg_am lists. The comparison is case-sensitive, as the catalog lookup is.
func checkTableAccessMethod(s *Session, v *gucVar, in string) (string, *checkError) {
	switch {
	case in == "heap":
		return in, nil
	case in == "":
		return "", &checkError{detail: `"default_table_access_method" cannot be empty.`}
	case len(in) >= 64:
		return "", &checkError{detail: `"default_table_access_method" is too long (maximum 63 characters).`}
	}
	return "", &checkError{detail: fmt.Sprintf(`Table access method "%s" does not exist.`, in)}
}

// abbreviationFiles are the sets of PostgreSQL's share/timezonesets. The regional *.txt files there
// are only included by them; ParseTzFile (tzparser.c:298) refuses a name that is not all letters.
var abbreviationFiles = []string{"Australia", "Default", "India"}

func checkTimeZoneAbbreviations(s *Session, v *gucVar, in string) (string, *checkError) {
	if slices.Contains(abbreviationFiles, in) {
		return in, nil
	}
	return "", &checkError{}
}

// checkSearchPath is check_search_path as far as it can go without a
// catalog: the value must be a list of names.
func checkSearchPath(s *Session, v *gucVar, in string) (string, *checkError) {
	if _, ok := analyze.SplitIdentifierString(in, ','); !ok {
		return "", &checkError{detail: "List syntax is invalid."}
	}
	return in, nil
}

// checkSessionAuthorization accepts the login user: a session has no other
// role to become. A role of pg_authid is refused as unsupported, any other name is as missing as in
// check_session_authorization (variable.c:815).
func checkSessionAuthorization(s *Session, v *gucVar, in string) (string, *checkError) {
	if in == s.user {
		return in, nil
	}
	found, err := roleExists(s, in)
	if err != nil {
		return "", &checkError{err: err}
	}
	if found {
		return "", &checkError{err: pgerr.Unsupported("SET SESSION AUTHORIZATION to a role other than the session user")}
	}
	return "", &checkError{msg: fmt.Sprintf(`role "%s" does not exist`, in)}
}

// roleExists is Session.roleExists, set in init: the table of settings refers to it, and it reaches the table
// through withSnapshot, which a variable initializer may not do.
var roleExists func(s *Session, name string) (bool, error)

func init() { roleExists = (*Session).roleExists }

// roleExists reads pg_authid for the name of a role: on the catalog of the query that runs (set_config), else on the
// current one for the SET that runs, as a lookup that takes no snapshot of the transaction. A setting that is set
// at start, outside any statement, finds no role.
func (s *Session) roleExists(name string) (found bool, err error) {
	if s.analyzer != nil && s.stmtCtx != nil {
		_, found, err = s.analyzer.Cat.RoleOID(s.stmtCtx, name)
		return found, err
	}
	if s.setCtx == nil {
		return false, nil
	}
	s.lookupOnly = true
	defer func() { s.lookupOnly = false }()
	err = s.withSnapshot(s.setCtx, func(x *stmtEnv) error {
		_, found, err = x.snap.RoleOID(s.setCtx, name)
		return err
	})
	return found, err
}

// checkRole is check_role as far as one role goes: a session has no role but its user to become, and "none".
func checkRole(s *Session, v *gucVar, in string) (string, *checkError) {
	if in == "none" || in == s.user {
		return in, nil
	}
	return "", &checkError{err: pgerr.Unsupported("SET ROLE to a role other than the session user")}
}

// checkDefaultTablespace is check_default_tablespace: the tablespaces of a database are the two that initdb makes.
func checkDefaultTablespace(s *Session, v *gucVar, in string) (string, *checkError) {
	if in == "" || in == "pg_default" || in == "pg_global" {
		return in, nil
	}
	return "", &checkError{detail: fmt.Sprintf(`Tablespace "%s" does not exist.`, in)}
}

// checkDefaultWithOids is check_default_with_oids (guc_tables.c:1739): the setting stays for dump files, and can only be off.
func checkDefaultWithOids(s *Session, v *gucVar, val string) *pgerr.Error {
	if val == "on" {
		return pgerr.New(pgerr.FeatureNotSupported, "tables declared WITH OIDS are not supported")
	}
	return nil
}

// checkDateStyle is check_datestyle. The value is stored as "Style, Order".
func checkDateStyle(s *Session, v *gucVar, in string) (string, *checkError) {
	style, order, err := parseDateStyle(in, v.val, v.reset)
	if err != nil {
		return "", err
	}
	return style + ", " + order, nil
}

// parseDateStyle applies the settings in to the current style and order; DEFAULT
// stands for the reset value.
func parseDateStyle(in, current, reset string) (style, order string, _ *checkError) {
	style, order = "ISO", "MDY"
	if cur, ord, ok := strings.Cut(current, ", "); ok {
		style, order = cur, ord
	}
	toks, ok := analyze.SplitIdentifierString(in, ',')
	if !ok {
		return "", "", &checkError{detail: "List syntax is invalid."}
	}
	var haveStyle, haveOrder bool
	conflict := &checkError{detail: `Conflicting "DateStyle" specifications.`}
	setStyle := func(n string) bool {
		if haveStyle && style != n {
			return false
		}
		style, haveStyle = n, true
		return true
	}
	setOrder := func(n string) bool {
		if haveOrder && order != n {
			return false
		}
		order, haveOrder = n, true
		return true
	}
	for _, tok := range toks {
		var ok bool
		switch t := lower(tok); { // a quoted word keeps its case, which does not count
		case t == "iso":
			ok = setStyle("ISO")
		case t == "sql":
			ok = setStyle("SQL")
		case strings.HasPrefix(t, "postgres"):
			ok = setStyle("Postgres")
		case t == "german":
			ok = setStyle("German")
			if ok && !haveOrder {
				order = "DMY"
			}
		case t == "ymd":
			ok = setOrder("YMD")
		case t == "dmy", strings.HasPrefix(t, "euro"):
			ok = setOrder("DMY")
		case t == "mdy", t == "us", strings.HasPrefix(t, "noneuro"):
			ok = setOrder("MDY")
		case t == "default":
			// the reset value fills in what the list has not said yet
			rs, ro, _ := strings.Cut(reset, ", ")
			if !haveStyle {
				style = rs
			}
			if !haveOrder {
				order = ro
			}
			ok = true
		default:
			return "", "", &checkError{detail: fmt.Sprintf(`Unrecognized key word: "%s".`, tok)}
		}
		if !ok {
			return "", "", conflict
		}
	}
	return style, order, nil
}

// checkTimeZone is check_timezone: hours east of Greenwich as a number, the
// name of a zone in the time zone database in any case, a POSIX zone
// specification, or INTERVAL 'text' as flatten makes it. The stored value is the zone's own spelling.
func checkTimeZone(s *Session, v *gucVar, in string) (string, *checkError) {
	if len(in) >= 8 && strings.EqualFold(in[:8], "interval") {
		// Support INTERVAL 'foo'. This is for SQL spec compliance, not because it has any actual real-world usefulness.
		val, ok := strings.CutPrefix(strings.TrimLeft(in[8:], " \t\n\v\f\r"), "'")
		end := strings.IndexByte(val, '\'')
		if !ok || end < 0 || end+1 != len(val) {
			return "", &checkError{}
		}
		span, perr := pgdt.IntervalIn(val[:end], -1, pgdt.IntervalStyleOf(currentIntervalStyle(s)))
		if perr != nil {
			return "", &checkError{err: perr}
		}
		if span.Month != 0 {
			return "", &checkError{detail: "Cannot specify months in time zone interval."}
		}
		if span.Day != 0 {
			return "", &checkError{detail: "Cannot specify days in time zone interval."}
		}
		// Here we change from SQL to Unix sign convention
		return fixedZoneName(-float64(span.Time / pgdt.UsecsPerSec))
	}
	if hours, end, _ := gucval.Strtod(in); end > 0 && end == len(in) {
		return fixedZoneName(math.Trunc(-hours * 3600))
	}
	z, ok := pgdt.LookupZone(in)
	if !ok {
		return "", &checkError{}
	}
	// pg_tz_acceptable (localtime.c:2018): at midnight GMT of 2000-01-01 the zone must be at a whole
	// minute, or it keeps leap seconds.
	const time2000 = 946684800
	if z.OffsetAt(time2000).West%60 != 0 {
		return "", &checkError{msg: fmt.Sprintf(`time zone "%s" appears to use leap seconds`, in), detail: "PostgreSQL does not support leap seconds."}
	}
	return z.Name(), nil
}

// fixedZoneName is the name of pg_tzset_offset's zone for an offset of offset seconds west of Greenwich,
// or the refusal when it is out of range.
func fixedZoneName(offset float64) (string, *checkError) {
	if math.IsNaN(offset) || math.Abs(offset) >= 168*3600 {
		return "", &checkError{detail: "UTC timezone offset is out of range."}
	}
	return pgdt.FixedZone(int(offset)).Name(), nil
}

// currentIntervalStyle is the value of IntervalStyle. It searches by name, because the intervalStyle index
// would make an initialization cycle: builtins refers to checkTimeZone.
func currentIntervalStyle(s *Session) string {
	for i := range s.vars {
		if s.vars[i].def.name == "IntervalStyle" {
			return s.vars[i].val
		}
	}
	return ""
}
