// Package copy is the codec of COPY in text format: the options of the statement, the line reader and
// field splitter of COPY FROM, the escaping of COPY TO and the CONTEXT lines of errors. It ports
// copy.c, copyfromparse.c, copyto.c and copyfrom.c of PostgreSQL 18.7 and knows nothing of sessions,
// tables or the wire.
//
// The package name shadows the builtin copy in a file that imports it; import it under another name.
package copy

import (
	"strconv"
	"strings"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// Header is the HEADER option (CopyHeaderChoice).
type Header int

const (
	HeaderOff   Header = iota // no header line
	HeaderOn                  // a header line that COPY FROM skips and COPY TO writes
	HeaderMatch               // COPY FROM checks the header line against the column names
)

// Options are the options of a COPY statement in the text format that pqlite runs.
type Options struct {
	Delim  byte   // field delimiter, a tab by default
	Null   string // the null marker, \N by default
	Header Header
	Freeze bool // accepted and ignored
}

// ParseOptions is ProcessCopyOptions (copy.c:537-970) for the options of stmt. It reports PostgreSQL's
// errors first and in its order. A statement that PostgreSQL accepts but pqlite does not run (CSV and
// BINARY format, another encoding, DEFAULT, ON_ERROR IGNORE, REJECT_LIMIT, LOG_VERBOSITY, WHERE) is
// then refused with 0A000.
//
// The errors that PostgreSQL gives a position (parser_errposition at the option) have Position set to
// the byte offset of the option in the statement text, plus one. It is not a character position: the caller
// converts it.
func ParseOptions(stmt *nodes.CopyStmt) (*Options, error) {
	isFrom := stmt.IsFrom
	var (
		o                                      = &Options{}
		formatSet, freezeSet, headerSet        bool
		onErrorSet, logVerbositySet, rejectSet bool
		csvMode, binary                        bool
		delim, nullPrint, defaultPrint         *string
		quote, escape                          *string
		forceQuote, forceNotNull, forceNull    bool
		convertSelectively                     bool
		encodingSet, encodingUnsupported       bool
		encodingName                           string
		onErrorIgnore                          bool
		rejectLimit                            int64
	)
	var items []nodes.Node
	if stmt.Options != nil {
		items = stmt.Options.Items
	}
	for _, it := range items {
		def := it.(*nodes.DefElem)
		switch def.Defname {
		case "format":
			fmtName, err := defString(def)
			if err != nil {
				return nil, err
			}
			if formatSet {
				return nil, errConflicting(def)
			}
			formatSet = true
			switch fmtName {
			case "text":
			case "csv":
				csvMode = true
			case "binary":
				binary = true
			default:
				return nil, at(def, pgerr.New(pgerr.InvalidParameterValue, "COPY format \"%s\" not recognized", fmtName))
			}
		case "freeze":
			if freezeSet {
				return nil, errConflicting(def)
			}
			freezeSet = true
			b, err := defBoolean(def)
			if err != nil {
				return nil, err
			}
			o.Freeze = b
		case "delimiter":
			s, err := stringOption(def, delim)
			if err != nil {
				return nil, err
			}
			delim = &s
		case "null":
			s, err := stringOption(def, nullPrint)
			if err != nil {
				return nil, err
			}
			nullPrint = &s
		case "default":
			s, err := stringOption(def, defaultPrint)
			if err != nil {
				return nil, err
			}
			defaultPrint = &s
		case "header":
			if headerSet {
				return nil, errConflicting(def)
			}
			headerSet = true
			h, err := defHeader(def, isFrom)
			if err != nil {
				return nil, err
			}
			o.Header = h
		case "quote":
			s, err := stringOption(def, quote)
			if err != nil {
				return nil, err
			}
			quote = &s
		case "escape":
			s, err := stringOption(def, escape)
			if err != nil {
				return nil, err
			}
			escape = &s
		case "force_quote":
			if err := columnListOption(def, &forceQuote); err != nil {
				return nil, err
			}
		case "force_not_null":
			if err := columnListOption(def, &forceNotNull); err != nil {
				return nil, err
			}
		case "force_null":
			if err := columnListOption(def, &forceNull); err != nil {
				return nil, err
			}
		case "convert_selectively":
			// Undocumented and not reachable from the COPY grammar, but the generic option list names it.
			if convertSelectively {
				return nil, errConflicting(def)
			}
			convertSelectively = true
			if def.Arg != nil {
				if _, ok := def.Arg.(*nodes.List); !ok {
					return nil, errColumnList(def)
				}
			}
		case "encoding":
			if encodingSet {
				return nil, errConflicting(def)
			}
			name, err := defString(def)
			if err != nil {
				return nil, err
			}
			utf8, known := encodingByName(name)
			if !known {
				return nil, at(def, pgerr.New(pgerr.InvalidParameterValue, "argument to option \"%s\" must be a valid encoding name", def.Defname))
			}
			encodingSet, encodingUnsupported, encodingName = true, !utf8, name
		case "on_error":
			if onErrorSet {
				return nil, errConflicting(def)
			}
			onErrorSet = true
			ignore, err := defOnError(def, isFrom)
			if err != nil {
				return nil, err
			}
			onErrorIgnore = ignore
		case "log_verbosity":
			if logVerbositySet {
				return nil, errConflicting(def)
			}
			logVerbositySet = true
			if err := checkLogVerbosity(def); err != nil {
				return nil, err
			}
		case "reject_limit":
			if rejectSet {
				return nil, errConflicting(def)
			}
			rejectSet = true
			n, err := defRejectLimit(def)
			if err != nil {
				return nil, err
			}
			rejectLimit = n
		default:
			return nil, at(def, pgerr.New(pgerr.SyntaxError, "option \"%s\" not recognized", def.Defname))
		}
	}

	// Incompatible options, before the defaults are set.
	if binary && delim != nil {
		return nil, pgerr.New(pgerr.SyntaxError, "cannot specify %s in BINARY mode", "DELIMITER")
	}
	if binary && nullPrint != nil {
		return nil, pgerr.New(pgerr.SyntaxError, "cannot specify %s in BINARY mode", "NULL")
	}
	if binary && defaultPrint != nil {
		return nil, pgerr.New(pgerr.SyntaxError, "cannot specify %s in BINARY mode", "DEFAULT")
	}

	// Defaults.
	if delim == nil {
		d := "\t"
		if csvMode {
			d = ","
		}
		delim = &d
	}
	if nullPrint == nil {
		n := "\\N"
		if csvMode {
			n = ""
		}
		nullPrint = &n
	}
	if csvMode {
		if quote == nil {
			q := "\""
			quote = &q
		}
		if escape == nil {
			escape = quote
		}
	}

	if len(*delim) != 1 {
		return nil, pgerr.New(pgerr.FeatureNotSupported, "COPY delimiter must be a single one-byte character")
	}
	if strings.ContainsAny(*delim, "\r\n") {
		return nil, pgerr.New(pgerr.InvalidParameterValue, "COPY delimiter cannot be newline or carriage return")
	}
	if strings.ContainsAny(*nullPrint, "\r\n") {
		return nil, pgerr.New(pgerr.InvalidParameterValue, "COPY null representation cannot use newline or carriage return")
	}
	if defaultPrint != nil && strings.ContainsAny(*defaultPrint, "\r\n") {
		return nil, pgerr.New(pgerr.InvalidParameterValue, "COPY default representation cannot use newline or carriage return")
	}

	// A backslash would be ambiguous; data characters that match the delimiter are backslashed, and
	// COPY IN reads some backslash combinations non-literally.
	if !csvMode && strings.IndexByte("\\.abcdefghijklmnopqrstuvwxyz0123456789", (*delim)[0]) >= 0 {
		return nil, pgerr.New(pgerr.InvalidParameterValue, "COPY delimiter cannot be \"%s\"", *delim)
	}

	if binary && o.Header != HeaderOff {
		return nil, pgerr.New(pgerr.FeatureNotSupported, "cannot specify %s in BINARY mode", "HEADER")
	}

	if !csvMode && quote != nil {
		return nil, errRequiresCSV("QUOTE")
	}
	if csvMode && len(*quote) != 1 {
		return nil, pgerr.New(pgerr.FeatureNotSupported, "COPY quote must be a single one-byte character")
	}
	if csvMode && (*delim)[0] == (*quote)[0] {
		return nil, pgerr.New(pgerr.InvalidParameterValue, "COPY delimiter and quote must be different")
	}

	if !csvMode && escape != nil {
		return nil, errRequiresCSV("ESCAPE")
	}
	if csvMode && len(*escape) != 1 {
		return nil, pgerr.New(pgerr.FeatureNotSupported, "COPY escape must be a single one-byte character")
	}

	if !csvMode && forceQuote {
		return nil, errRequiresCSV("FORCE_QUOTE")
	}
	if forceQuote && isFrom {
		return nil, pgerr.New(pgerr.FeatureNotSupported, "COPY %s cannot be used with %s", "FORCE_QUOTE", "COPY FROM")
	}

	if !csvMode && forceNotNull {
		return nil, errRequiresCSV("FORCE_NOT_NULL")
	}
	if forceNotNull && !isFrom {
		return nil, pgerr.New(pgerr.InvalidParameterValue, "COPY %s cannot be used with %s", "FORCE_NOT_NULL", "COPY TO")
	}

	if !csvMode && forceNull {
		return nil, errRequiresCSV("FORCE_NULL")
	}
	if forceNull && !isFrom {
		return nil, pgerr.New(pgerr.InvalidParameterValue, "COPY %s cannot be used with %s", "FORCE_NULL", "COPY TO")
	}

	if strings.IndexByte(*nullPrint, (*delim)[0]) >= 0 {
		return nil, pgerr.New(pgerr.InvalidParameterValue, "COPY delimiter character must not appear in the %s specification", "NULL")
	}
	if csvMode && strings.IndexByte(*nullPrint, (*quote)[0]) >= 0 {
		return nil, pgerr.New(pgerr.InvalidParameterValue, "CSV quote character must not appear in the %s specification", "NULL")
	}

	if o.Freeze && !isFrom {
		return nil, pgerr.New(pgerr.InvalidParameterValue, "COPY %s cannot be used with %s", "FREEZE", "COPY TO")
	}

	if defaultPrint != nil {
		if !isFrom {
			return nil, pgerr.New(pgerr.FeatureNotSupported, "COPY %s cannot be used with %s", "DEFAULT", "COPY TO")
		}
		if strings.IndexByte(*defaultPrint, (*delim)[0]) >= 0 {
			return nil, pgerr.New(pgerr.FeatureNotSupported, "COPY delimiter character must not appear in the %s specification", "DEFAULT")
		}
		if csvMode && strings.IndexByte(*defaultPrint, (*quote)[0]) >= 0 {
			return nil, pgerr.New(pgerr.FeatureNotSupported, "CSV quote character must not appear in the %s specification", "DEFAULT")
		}
		if *nullPrint == *defaultPrint {
			return nil, pgerr.New(pgerr.FeatureNotSupported, "NULL specification and DEFAULT specification cannot be the same")
		}
	}

	if binary && onErrorIgnore {
		return nil, pgerr.New(pgerr.SyntaxError, "only ON_ERROR STOP is allowed in BINARY mode")
	}
	if rejectLimit != 0 && !onErrorIgnore {
		return nil, pgerr.New(pgerr.InvalidParameterValue, "COPY %s requires %s to be set to %s", "REJECT_LIMIT", "ON_ERROR", "IGNORE")
	}

	// PostgreSQL accepts the rest; pqlite does not run it.
	switch {
	case csvMode:
		return nil, errNotSupported("format \"csv\"")
	case binary:
		return nil, errNotSupported("format \"binary\"")
	case encodingUnsupported:
		return nil, errNotSupported("encoding \"" + encodingName + "\"")
	case defaultPrint != nil:
		return nil, errNotSupported("DEFAULT")
	case onErrorIgnore:
		return nil, errNotSupported("ON_ERROR")
	case rejectSet:
		return nil, errNotSupported("REJECT_LIMIT")
	case logVerbositySet:
		return nil, errNotSupported("LOG_VERBOSITY")
	case convertSelectively:
		return nil, errNotSupported("CONVERT_SELECTIVELY")
	case stmt.WhereClause != nil:
		return nil, errNotSupported("WHERE")
	}

	o.Delim = (*delim)[0]
	o.Null = *nullPrint
	return o, nil
}

func errConflicting(def *nodes.DefElem) error {
	return at(def, pgerr.New(pgerr.SyntaxError, "conflicting or redundant options"))
}

// at gives e the position of the option def (parser_errposition).
func at(def *nodes.DefElem, e *pgerr.Error) *pgerr.Error {
	if def.Loc.Start >= 0 {
		e.Position = def.Loc.Start + 1
	}
	return e
}

func errRequiresCSV(opt string) error {
	return pgerr.New(pgerr.FeatureNotSupported, "COPY %s requires CSV mode", opt)
}

func errColumnList(def *nodes.DefElem) error {
	return at(def, pgerr.New(pgerr.InvalidParameterValue, "argument to option \"%s\" must be a list of column names", def.Defname))
}

// errNotSupported is for what PostgreSQL runs and pqlite does not: format "csv" reads as
// `COPY format "csv" is not supported yet`.
func errNotSupported(what string) error {
	return pgerr.Unsupported("COPY %s", what)
}

// stringOption reads an option that may be given once and has a string value (delimiter, null, ...).
func stringOption(def *nodes.DefElem, prev *string) (string, error) {
	if prev != nil {
		return "", errConflicting(def)
	}
	return defString(def)
}

// columnListOption reads FORCE_QUOTE, FORCE_NOT_NULL and FORCE_NULL: * or a list of column names. The
// names are not checked, since the options need CSV mode, which is refused later.
func columnListOption(def *nodes.DefElem, set *bool) error {
	if *set {
		return errConflicting(def)
	}
	switch def.Arg.(type) {
	case *nodes.A_Star, *nodes.List:
		*set = true
		return nil
	}
	return errColumnList(def)
}

// defString is defGetString (define.c:34).
func defString(def *nodes.DefElem) (string, error) {
	if def.Arg == nil {
		return "", pgerr.New(pgerr.SyntaxError, "%s requires a parameter", def.Defname)
	}
	switch a := def.Arg.(type) {
	case *nodes.Integer:
		return strconv.FormatInt(a.Ival, 10), nil
	case *nodes.Float:
		return a.Fval, nil
	case *nodes.Boolean:
		if a.Boolval {
			return "true", nil
		}
		return "false", nil
	case *nodes.String:
		return a.Str, nil
	case *nodes.A_Star:
		return "*", nil
	case *nodes.List:
		names := make([]string, len(a.Items))
		for i, n := range a.Items {
			switch n := n.(type) {
			case *nodes.String:
				names[i] = n.Str
			case *nodes.A_Star:
				names[i] = "*"
			default:
				return "", pgerr.New(pgerr.InternalError, "unrecognized node type: %T", n)
			}
		}
		return strings.Join(names, "."), nil
	}
	return "", pgerr.New(pgerr.InternalError, "unrecognized node type: %T", def.Arg)
}

// defBoolean is defGetBoolean (define.c:93).
func defBoolean(def *nodes.DefElem) (bool, error) {
	if def.Arg == nil {
		return true, nil
	}
	if i, ok := def.Arg.(*nodes.Integer); ok {
		switch i.Ival {
		case 0:
			return false, nil
		case 1:
			return true, nil
		}
	} else {
		s, err := defString(def)
		if err != nil {
			return false, err
		}
		switch strings.ToLower(s) {
		case "true", "on":
			return true, nil
		case "false", "off":
			return false, nil
		}
	}
	return false, pgerr.New(pgerr.SyntaxError, "%s requires a Boolean value", def.Defname)
}

// defHeader is defGetCopyHeaderChoice (copy.c:376).
func defHeader(def *nodes.DefElem, isFrom bool) (Header, error) {
	if def.Arg == nil {
		return HeaderOn, nil
	}
	if i, ok := def.Arg.(*nodes.Integer); ok {
		switch i.Ival {
		case 0:
			return HeaderOff, nil
		case 1:
			return HeaderOn, nil
		}
	} else {
		s, err := defString(def)
		if err != nil {
			return HeaderOff, err
		}
		switch strings.ToLower(s) {
		case "true", "on":
			return HeaderOn, nil
		case "false", "off":
			return HeaderOff, nil
		case "match":
			if !isFrom {
				return HeaderOff, pgerr.New(pgerr.FeatureNotSupported, "cannot use \"%s\" with HEADER in COPY TO", s)
			}
			return HeaderMatch, nil
		}
	}
	return HeaderOff, pgerr.New(pgerr.SyntaxError, "%s requires a Boolean value or \"match\"", def.Defname)
}

// defOnError is defGetCopyOnErrorChoice (copy.c:425): it reports whether the value is IGNORE.
func defOnError(def *nodes.DefElem, isFrom bool) (bool, error) {
	s, err := defString(def)
	if err != nil {
		return false, err
	}
	if !isFrom {
		return false, at(def, pgerr.New(pgerr.InvalidParameterValue, "COPY %s cannot be used with %s", "ON_ERROR", "COPY TO"))
	}
	switch strings.ToLower(s) {
	case "stop":
		return false, nil
	case "ignore":
		return true, nil
	}
	return false, at(def, pgerr.New(pgerr.InvalidParameterValue, "COPY %s \"%s\" not recognized", "ON_ERROR", s))
}

// checkLogVerbosity is defGetCopyLogVerbosityChoice (copy.c:493).
func checkLogVerbosity(def *nodes.DefElem) error {
	s, err := defString(def)
	if err != nil {
		return err
	}
	switch strings.ToLower(s) {
	case "silent", "default", "verbose":
		return nil
	}
	return at(def, pgerr.New(pgerr.InvalidParameterValue, "COPY %s \"%s\" not recognized", "LOG_VERBOSITY", s))
}

// defRejectLimit is defGetCopyRejectLimitOption (copy.c:462): a string or a Float goes through
// pg_strtoint64 (int8in), which pgtypes has as the input function of bigint.
func defRejectLimit(def *nodes.DefElem) (int64, error) {
	var n int64
	switch a := def.Arg.(type) {
	case nil:
		return 0, pgerr.New(pgerr.SyntaxError, "%s requires a numeric value", def.Defname)
	case *nodes.Integer:
		n = a.Ival
	case *nodes.Float, *nodes.String:
		s, _ := defString(def)
		d, err := int8In(s)
		if err != nil {
			return 0, err
		}
		n = d
	default:
		return 0, pgerr.New(pgerr.SyntaxError, "%s requires a numeric value", def.Defname)
	}
	if n <= 0 {
		return 0, pgerr.New(pgerr.InvalidParameterValue, "REJECT_LIMIT (%d) must be greater than zero", n)
	}
	return n, nil
}

func int8In(s string) (int64, error) {
	t, _ := pgtypes.Lookup(pgoid.INT8OID)
	d, err := t.In(s, -1, nil)
	if err != nil {
		return 0, err
	}
	return d.(int64), nil
}

// encodingNames are the keys of pg_encname_tbl (encnames.c), the names pg_char_to_encoding knows after
// it lower-cases the name and drops what is not a letter or digit.
const encodingNames = " abc alt big5 euccn eucjis2004 eucjp euckr euctw gb18030 gbk iso88591 iso885910 iso885913" +
	" iso885914 iso885915 iso885916 iso88592 iso88593 iso88594 iso88595 iso88596 iso88597 iso88598 iso88599" +
	" johab koi8 koi8r koi8u latin1 latin10 latin2 latin3 latin4 latin5 latin6 latin7 latin8 latin9 mskanji" +
	" muleinternal shiftjis shiftjis2004 sjis sqlascii tcvn tcvn5712 uhc unicode utf8 vscii win win1250 win1251" +
	" win1252 win1253 win1254 win1255 win1256 win1257 win1258 win866 win874 win932 win936 win949 win950" +
	" windows1250 windows1251 windows1252 windows1253 windows1254 windows1255 windows1256 windows1257" +
	" windows1258 windows866 windows874 windows932 windows936 windows949 windows950 "

// encodingByName is pg_char_to_encoding (encnames.c:552): known reports whether PostgreSQL has the
// encoding, utf8 whether it is UTF8.
func encodingByName(name string) (utf8, known bool) {
	if name == "" || len(name) >= 64 {
		return false, false
	}
	key := make([]byte, 0, len(name))
	for i := 0; i < len(name); i++ {
		c := name[i]
		switch {
		case c >= 'A' && c <= 'Z':
			key = append(key, c+'a'-'A')
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9':
			key = append(key, c)
		}
	}
	k := string(key)
	if k == "" || !strings.Contains(encodingNames, " "+k+" ") {
		return false, false
	}
	return k == "utf8" || k == "unicode", true
}
