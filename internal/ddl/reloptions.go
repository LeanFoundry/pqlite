package ddl

import (
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// relOpt is a storage parameter of a table, one row of the tables of reloptions.c (boolRelOpts:94,
// intRelOpts:139, realRelOpts:384, enumRelOpts:516) that has the HEAP kind: its type, 'b' bool, 'i'
// int, 'r' real or 'e' enum, its bounds or its values, and whether the TOAST table has it too.
type relOpt struct {
	kind     byte
	min, max float64
	enum     []string
	toast    bool
}

// TOAST_TUPLE_TARGET_MAIN for 8 kB pages.
const toastTupleTargetMain = 8160

var heapRelOpts = map[string]relOpt{
	"autovacuum_enabled":                    {kind: 'b', toast: true},
	"user_catalog_table":                    {kind: 'b'},
	"vacuum_truncate":                       {kind: 'b', toast: true},
	"fillfactor":                            {kind: 'i', min: 10, max: 100},
	"autovacuum_vacuum_threshold":           {kind: 'i', min: 0, max: math.MaxInt32, toast: true},
	"autovacuum_vacuum_max_threshold":       {kind: 'i', min: -1, max: math.MaxInt32, toast: true},
	"autovacuum_vacuum_insert_threshold":    {kind: 'i', min: -1, max: math.MaxInt32, toast: true},
	"autovacuum_analyze_threshold":          {kind: 'i', min: 0, max: math.MaxInt32},
	"autovacuum_vacuum_cost_limit":          {kind: 'i', min: 1, max: 10000, toast: true},
	"autovacuum_freeze_min_age":             {kind: 'i', min: 0, max: 1000000000, toast: true},
	"autovacuum_multixact_freeze_min_age":   {kind: 'i', min: 0, max: 1000000000, toast: true},
	"autovacuum_freeze_max_age":             {kind: 'i', min: 100000, max: 2000000000, toast: true},
	"autovacuum_multixact_freeze_max_age":   {kind: 'i', min: 10000, max: 2000000000, toast: true},
	"autovacuum_freeze_table_age":           {kind: 'i', min: 0, max: 2000000000, toast: true},
	"autovacuum_multixact_freeze_table_age": {kind: 'i', min: 0, max: 2000000000, toast: true},
	"log_autovacuum_min_duration":           {kind: 'i', min: -1, max: math.MaxInt32, toast: true},
	"toast_tuple_target":                    {kind: 'i', min: 128, max: toastTupleTargetMain},
	"parallel_workers":                      {kind: 'i', min: 0, max: 1024},
	"autovacuum_vacuum_cost_delay":          {kind: 'r', min: 0, max: 100, toast: true},
	"autovacuum_vacuum_scale_factor":        {kind: 'r', min: 0, max: 100, toast: true},
	"autovacuum_vacuum_insert_scale_factor": {kind: 'r', min: 0, max: 100, toast: true},
	"autovacuum_analyze_scale_factor":       {kind: 'r', min: 0, max: 100},
	"vacuum_max_eager_freeze_failure_rate":  {kind: 'r', min: 0, max: 1, toast: true},
	"vacuum_index_cleanup":                  {kind: 'e', enum: []string{"auto", "on", "off", "true", "false", "yes", "no", "1", "0"}, toast: true},
}

var (
	intLit   = regexp.MustCompile(`^[+-]?(0[xX][0-9a-fA-F]+|[0-9]+)$`)
	floatLit = regexp.MustCompile(`^[+-]?([0-9]+\.?[0-9]*|\.[0-9]+)([eE][+-]?[0-9]+)?$`)
)

// parseBool is parse_bool (bool.c:30): true, false, yes, no, on, off, 1 and 0, in any case, the
// first four also when cut short.
func parseBool(s string) (val, ok bool) {
	l := strings.ToLower(s)
	switch {
	case l == "":
	case strings.HasPrefix("true", l), strings.HasPrefix("yes", l), l == "on", l == "1":
		return true, true
	case strings.HasPrefix("false", l), strings.HasPrefix("no", l), l == "of", l == "off", l == "0":
		return false, true
	}
	return false, false
}

// parseInt is parse_int (guc.c) without units: a 32-bit integer in decimal, hex or octal, or a
// decimal number that is rounded to one, with white space around it.
func parseInt(s string) (int64, bool) {
	s = strings.Trim(s, " \t\n\v\f\r")
	if intLit.MatchString(s) {
		v, err := strconv.ParseInt(s, 0, 64)
		return v, err == nil && v == int64(int32(v))
	}
	if floatLit.MatchString(s) {
		f, err := strconv.ParseFloat(s, 64)
		f = math.RoundToEven(f)
		return int64(f), err == nil && f >= math.MinInt32 && f <= math.MaxInt32
	}
	return 0, false
}

// parseReal is parse_real (guc.c) without units: strtod, which sets ERANGE for a number that is not zero and
// underflows to it, and then the rejection of NaN. Go would also take digits with underscores.
func parseReal(s string) (float64, bool) {
	s = strings.Trim(s, " \t\n\v\f\r")
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(f) || strings.Contains(s, "_") {
		return 0, false
	}
	if f == 0 {
		m, digits := strings.TrimLeft(s, "+-"), "123456789"
		if strings.HasPrefix(m, "0x") || strings.HasPrefix(m, "0X") {
			m, digits = m[2:], "123456789abcdefABCDEF"
			m, _, _ = strings.Cut(strings.ToLower(m), "p")
		} else {
			m, _, _ = strings.Cut(strings.ToLower(m), "e")
		}
		if strings.ContainsAny(m, digits) {
			return 0, false
		}
	}
	return f, true
}

func optionError(detail, format string, args ...any) error {
	pe := pgerr.New(pgerr.InvalidParameterValue, format, args...)
	pe.Detail = detail
	return pe
}

// checkRelOption is parse_one_reloption (reloptions.c:1689): whether value is one of name's, with
// the errors of a value that is not.
func checkRelOption(name, value string, o relOpt) error {
	switch o.kind {
	case 'b':
		if _, ok := parseBool(value); !ok {
			return optionError("", `invalid value for boolean option "%s": %s`, name, value)
		}
	case 'i':
		v, ok := parseInt(value)
		if !ok {
			return optionError("", `invalid value for integer option "%s": %s`, name, value)
		}
		if float64(v) < o.min || float64(v) > o.max {
			return optionError(`Valid values are between "`+strconv.Itoa(int(o.min))+`" and "`+strconv.Itoa(int(o.max))+`".`,
				`value %s out of bounds for option "%s"`, value, name)
		}
	case 'r':
		v, ok := parseReal(value)
		if !ok {
			return optionError("", `invalid value for floating point option "%s": %s`, name, value)
		}
		if v < o.min || v > o.max {
			return optionError(`Valid values are between "`+strconv.FormatFloat(o.min, 'f', 6, 64)+`" and "`+strconv.FormatFloat(o.max, 'f', 6, 64)+`".`,
				`value %s out of bounds for option "%s"`, value, name)
		}
	case 'e':
		for _, v := range o.enum {
			if strings.EqualFold(v, value) {
				return nil
			}
		}
		return optionError(`Valid values are "on", "off", and "auto".`, `invalid value for enum option "%s": %s`, name, value)
	}
	return nil
}

// btreeRelOpts are the storage parameters of a btree index (btoptions, nbtree.c:3584: the table
// btreeRelOpts of reloptions.c:139 and :94 that have the BTREE kind).
var btreeRelOpts = map[string]relOpt{
	"fillfactor":        {kind: 'i', min: 10, max: 100},
	"deduplicate_items": {kind: 'b'},
}

// tablespaceRelOpts are the storage parameters of a tablespace (tablespace_reloptions, reloptions.c:2232;
// the tables of reloptions.c:139 and :384 that have the TABLESPACE kind). MAX_IO_CONCURRENCY is 1000.
var tablespaceRelOpts = map[string]relOpt{
	"seq_page_cost":              {kind: 'r', min: 0, max: math.MaxFloat64},
	"random_page_cost":           {kind: 'r', min: 0, max: math.MaxFloat64},
	"effective_io_concurrency":   {kind: 'i', min: 0, max: 1000},
	"maintenance_io_concurrency": {kind: 'i', min: 0, max: 1000},
}

// attributeRelOpts are the options of a column (attribute_reloptions, reloptions.c:2095; realRelOpts:384).
var attributeRelOpts = map[string]relOpt{
	"n_distinct":           {kind: 'r', min: -1, max: math.MaxFloat64},
	"n_distinct_inherited": {kind: 'r', min: -1, max: math.MaxFloat64},
}

// checkRelOptions is parseRelOptionsInternal (reloptions.c:1547) with validation: every "name=value"
// of opts is a parameter in table, or of its TOAST table if toast, and appears once.
func checkRelOptions(opts []string, table map[string]relOpt, toast bool) error {
	seen := map[string]bool{}
	for _, opt := range opts {
		name, value, _ := strings.Cut(opt, "=")
		o, ok := table[name]
		if !ok || toast && !o.toast {
			return pgerr.New(pgerr.InvalidParameterValue, `unrecognized parameter "%s"`, name)
		}
		if seen[name] {
			return pgerr.New(pgerr.InvalidParameterValue, `parameter "%s" specified more than once`, name)
		}
		seen[name] = true
		if err := checkRelOption(name, value, o); err != nil {
			return err
		}
	}
	return nil
}

// defString is defGetString (define.c:34) for the value of a storage parameter: none is true.
func defString(d *nodes.DefElem) (string, error) {
	switch a := d.Arg.(type) {
	case nil:
		return "true", nil
	case *nodes.String:
		return a.Str, nil
	case *nodes.Integer:
		return strconv.FormatInt(a.Ival, 10), nil
	case *nodes.Float:
		return a.Fval, nil
	case *nodes.Boolean:
		return strconv.FormatBool(a.Boolval), nil
	case *nodes.TypeName:
		var names []string
		for _, n := range a.Names.Items {
			names = append(names, n.(*nodes.String).Str)
		}
		return strings.Join(names, "."), nil
	}
	return "", pgerr.New(pgerr.InternalError, "unrecognized node type %T for parameter \"%s\"", d.Arg, d.Defname)
}

// relOptions is transformRelOptions for the WITH clause of CREATE TABLE, and for a partitioned table the validation of
// partitioned_table_reloptions.
func relOptions(defs *nodes.List, partitioned bool) ([]string, error) {
	if partitioned {
		opts, err := transformRelOptions(nil, defs, false, true, nil)
		if err != nil {
			return nil, err
		}
		return opts, noPartitionedOptions(opts)
	}
	return transformRelOptions(nil, defs, false, true, heapRelOpts)
}

// noPartitionedOptions is partitioned_table_reloptions (reloptions.c:2120) with validate: a partitioned table takes
// no storage parameter.
func noPartitionedOptions(opts []string) error {
	if len(opts) == 0 {
		return nil
	}
	pe := pgerr.New(pgerr.WrongObjectType, "cannot specify storage parameters for a partitioned table")
	pe.Hint = "Specify storage parameters for its leaf partitions instead."
	return pe
}

// transformRelOptions is transformRelOptions (reloptions.c:1167) and the validation of heap_reloptions
// (:2155) and its kin: the "name=value" texts of the options old with those that defs name taken out
// and, unless isReset, defs added, in their order; nil if none are left. The parameters of the TOAST
// table (toast.name) are validated and dropped, as pqlite has no TOAST tables. acceptOids is
// acceptOidsOff: CREATE TABLE ... WITH (oids = false) is accepted. With no table the names are not checked and the
// TOAST parameters are dropped, for a relation that takes none.
func transformRelOptions(old []string, defs *nodes.List, isReset, acceptOids bool, table map[string]relOpt) ([]string, error) {
	var items []*nodes.DefElem
	if defs != nil {
		for _, it := range defs.Items {
			items = append(items, it.(*nodes.DefElem))
		}
	}
	var opts, toast []string
	for _, o := range old {
		name, _, _ := strings.Cut(o, "=")
		if !slices.ContainsFunc(items, func(d *nodes.DefElem) bool { return d.Defnamespace == "" && d.Defname == name }) {
			opts = append(opts, o)
		}
	}
	for _, d := range items {
		// RESET looks at no namespace; only SET and CREATE refuse one that is not valid.
		if isReset {
			if d.Arg != nil {
				return nil, pgerr.New(pgerr.SyntaxError, "RESET must not include values for parameters")
			}
			continue
		}
		if d.Defnamespace != "" && d.Defnamespace != "toast" {
			return nil, pgerr.New(pgerr.InvalidParameterValue, `unrecognized parameter namespace "%s"`, d.Defnamespace)
		}
		value, err := defString(d)
		if err != nil {
			return nil, err
		}
		if strings.Contains(d.Defname, "=") {
			return nil, pgerr.New(pgerr.InvalidParameterValue, `invalid option name "%s": must not contain "="`, d.Defname)
		}
		if acceptOids && d.Defnamespace == "" && d.Defname == "oids" {
			on, err := defGetBoolean(d)
			if err != nil {
				return nil, err
			}
			if on {
				return nil, pgerr.New(pgerr.FeatureNotSupported, "tables declared WITH OIDS are not supported")
			}
			continue
		}
		if d.Defnamespace == "" {
			opts = append(opts, d.Defname+"="+value)
		} else {
			toast = append(toast, d.Defname+"="+value)
		}
	}
	// No table: the relation takes no parameter, which its caller says, and the names are not checked.
	if table == nil {
		return opts, nil
	}
	if err := checkRelOptions(opts, table, false); err != nil {
		return nil, err
	}
	return opts, checkRelOptions(toast, table, true)
}
