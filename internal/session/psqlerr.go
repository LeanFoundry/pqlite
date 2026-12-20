package session

import (
	"regexp"
	"strings"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// psqlApplicationName is the application_name that psql sets (fallback_application_name).
const psqlApplicationName = "psql"

// A psql meta-command runs a catalog query that psql writes, and the client cannot change it. When pqlite cannot run
// that query, the error of the query ("function pg_table_size is not supported in pqlite yet") says nothing about
// what the user typed, so the session names the meta-command, keeps the error as the DETAIL, and hints at a query
// that works. psqlCommands holds the queries of psql 18 (src/bin/psql/describe.c): a query is the meta-command's
// only if it starts with start and ends with end (whitespace collapsed, the final ";" dropped), so a query that
// the user wrote with the same tables keeps its own errors.
var psqlCommands = []struct {
	start, end string
	name, hint string
}{
	{`SELECT conname, conrelid::pg_catalog.regclass AS ontable, pg_catalog.pg_get_constraintdef(oid, true) AS condef FROM pg_catalog.pg_constraint c WHERE confrelid IN (SELECT pg_catalog.pg_partition_ancestors(`,
		` AND contype = 'f' AND conparentid = 0 ORDER BY conname`, `\d NAME`,
		`Query information_schema.columns instead, for example SELECT column_name, data_type, is_nullable FROM information_schema.columns WHERE table_name = 'name'.`},
	{`SELECT e.extname AS "Name", e.extversion AS "Version", ae.default_version AS "Default version",n.nspname AS "Schema", d.description AS "Description" FROM pg_catalog.pg_extension e `,
		` ON ae.name = e.extname ORDER BY 1`, `\dx`,
		`Query pg_catalog.pg_extension instead, for example SELECT extname, extversion FROM pg_catalog.pg_extension.`},
	{`SELECT spcname AS "Name", pg_catalog.pg_get_userbyid(spcowner) AS "Owner", pg_catalog.pg_tablespace_location(oid) AS "Location" FROM pg_catalog.pg_tablespace`,
		` ORDER BY 1`, `\db`,
		`Query pg_catalog.pg_tablespace instead, for example SELECT spcname FROM pg_catalog.pg_tablespace.`},
	{`SELECT n.nspname AS "Schema", c.collname AS "Name", CASE c.collprovider `,
		` AND pg_catalog.pg_collation_is_visible(c.oid) ORDER BY 1, 2`, `\dO`,
		`Query pg_catalog.pg_collation instead, for example SELECT collname FROM pg_catalog.pg_collation.`},
	{`SELECT n.nspname AS "Schema", c.conname AS "Name", pg_catalog.pg_encoding_to_char(c.conforencoding) AS "Source"`,
		` AND pg_catalog.pg_conversion_is_visible(c.oid) ORDER BY 1, 2`, `\dc`,
		`Query pg_catalog.pg_conversion instead, for example SELECT conname FROM pg_catalog.pg_conversion.`},
	{`SELECT s.name AS "Parameter", pg_catalog.current_setting(s.name) AS "Value" FROM pg_catalog.pg_settings s WHERE `,
		` ORDER BY 1`, `\dconfig`,
		`Query SHOW ALL instead, or SELECT current_setting('name') for one setting.`},
	{`SELECT es.stxnamespace::pg_catalog.regnamespace::pg_catalog.text AS "Schema", es.stxname AS "Name"`,
		` FROM pg_catalog.pg_statistic_ext es WHERE pg_catalog.pg_statistics_obj_is_visible(es.oid) ORDER BY 1, 2`, `\dX`,
		`Query pg_catalog.pg_statistic_ext instead, for example SELECT stxname FROM pg_catalog.pg_statistic_ext.`},
	{`SELECT d.datname as "Name", pg_catalog.pg_get_userbyid(d.datdba) as "Owner", pg_catalog.pg_encoding_to_char(d.encoding) as "Encoding"`,
		` FROM pg_catalog.pg_database d ORDER BY 1`, `\l`,
		`Query pg_catalog.pg_database instead, for example SELECT datname FROM pg_catalog.pg_database.`},
	{`SELECT n.nspname as "Schema", p.proname as "Name", pg_catalog.pg_get_function_result(p.oid) as "Result data type"`,
		` ORDER BY 1, 2, 4`, `\df`,
		`Query pg_catalog.pg_proc instead, for example SELECT proname, prokind FROM pg_catalog.pg_proc WHERE proname LIKE 'abs%'.`},
}

// relkindLetters maps the relkind values of the list of \d to the letter of the command that asks for them.
var relkindLetters = []struct{ kinds, letter string }{
	{"rp", "t"}, {"v", "v"}, {"m", "m"}, {"iI", "i"}, {"S", "s"}, {"f", "E"},
}

var (
	reRelkinds    = regexp.MustCompile(`c\.relkind IN \(([^)]*)\)`)
	reFunctionDef = regexp.MustCompile(`^SELECT pg_catalog\.pg_get_functiondef\([0-9]+\)$`)
	reRelnameLike = regexp.MustCompile(`c\.relname OPERATOR\(pg_catalog\.~\) '\^\(([A-Za-z0-9_]+)\)\$'`)
)

// psqlCommand returns the meta-command whose catalog query sql is and the hint for it, or ok false if sql is not
// the query of one that pqlite knows.
func psqlCommand(sql string) (name, hint string, ok bool) {
	q := strings.TrimSuffix(strings.Join(strings.Fields(sql), " "), ";")
	if strings.HasPrefix(q, `SELECT n.nspname as "Schema", c.relname as "Name", CASE c.relkind WHEN `) &&
		strings.HasSuffix(q, ` AND pg_catalog.pg_table_is_visible(c.oid) ORDER BY 1,2`) {
		return psqlListRelations(q)
	}
	if reFunctionDef.MatchString(q) {
		return `\sf`, `Query pg_catalog.pg_proc instead, for example SELECT prosrc FROM pg_catalog.pg_proc WHERE proname = 'name'.`, true
	}
	for _, c := range psqlCommands {
		if strings.HasPrefix(q, c.start) && strings.HasSuffix(q, c.end) {
			return c.name, c.hint, true
		}
	}
	return "", "", false
}

// psqlListRelations is the query of \d, \dt, \dv, \di, \dm, \ds and \dE, and of their forms with + and with a name.
func psqlListRelations(q string) (name, hint string, ok bool) {
	m := reRelkinds.FindStringSubmatch(q)
	if m == nil {
		return "", "", false
	}
	var letters string
	for _, k := range relkindLetters {
		if strings.ContainsAny(m[1], k.kinds) {
			letters += k.letter
		}
	}
	name = `\d` + letters
	if letters == "tvmsE" {
		name = `\d`
	}
	if strings.Contains(q, `as "Size"`) {
		name += "+"
	}
	if m := reRelnameLike.FindStringSubmatch(q); m != nil {
		name += " " + m[1]
	}
	return name, `Query information_schema.tables or pg_catalog.pg_class instead, for example SELECT table_schema, table_name, table_type FROM information_schema.tables.`, true
}

// psqlGap reports whether err is a gap of pqlite that a catalog query of psql can hit: a feature or an internal
// failure of pqlite, or a catalog table, function or object of pg_catalog that it does not have.
func psqlGap(err error) (*pgerr.Error, bool) {
	pe, ok := err.(*pgerr.Error)
	if !ok {
		return nil, false
	}
	switch pe.Code {
	case pgerr.FeatureNotSupported, pgerr.InternalError:
		return pe, true
	case pgerr.UndefinedFunction, pgerr.UndefinedTable, pgerr.UndefinedObject:
		return pe, strings.Contains(pe.Message, "pg_catalog.")
	}
	return nil, false
}

// psqlError turns the error of a catalog query of a psql meta-command into the error that names the meta-command.
// Any other error, and any statement that is not one of psql's, passes unchanged.
func (s *Session) psqlError(sql string, err error) error {
	if err == nil || s.vars[appName].val != psqlApplicationName {
		return err
	}
	pe, ok := psqlGap(err)
	if !ok {
		return err
	}
	name, hint, ok := psqlCommand(sql)
	if !ok {
		return err
	}
	e := pgerr.Unsupported("psql %s", name)
	e.Detail, e.Hint = pe.Message, hint
	return e
}
