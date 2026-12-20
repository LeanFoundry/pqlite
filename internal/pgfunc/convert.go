package pgfunc

import (
	"strings"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

func init() {
	Register(pgoid.F_CONVERT_TO, convertTo)
	Register(pgoid.F_CONVERT_FROM, convertFrom)
}

// encodingNames are the names that pg_char_to_encoding knows (encnames.c:pg_encname_tbl) after clean_encoding_name:
// lower case, with everything that is not a letter or digit left out.
var encodingNames = strings.Fields(`abc alt big5 euccn eucjis2004 eucjp euckr euctw gb18030 gbk iso88591 iso885910
	iso885913 iso885914 iso885915 iso885916 iso88592 iso88593 iso88594 iso88595 iso88596 iso88597 iso88598 iso88599
	johab koi8 koi8r koi8u latin1 latin10 latin2 latin3 latin4 latin5 latin6 latin7 latin8 latin9 mskanji
	muleinternal shiftjis shiftjis2004 sjis sqlascii tcvn tcvn5712 uhc unicode utf8 vscii win win1250 win1251 win1252
	win1253 win1254 win1255 win1256 win1257 win1258 win866 win874 win932 win936 win949 win950 windows1250 windows1251
	windows1252 windows1253 windows1254 windows1255 windows1256 windows1257 windows1258 windows866 windows874
	windows932 windows936 windows949 windows950`)

// encodingKind is 1 for UTF8 (the encoding of the database), 0 for a name that PostgreSQL knows but pqlite does not
// convert, and -1 for a name that PostgreSQL does not know.
func encodingKind(name string) int {
	var b strings.Builder
	for i := 0; i < len(name); i++ {
		switch c := name[i]; {
		case c >= 'A' && c <= 'Z':
			b.WriteByte(c + 'a' - 'A')
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9':
			b.WriteByte(c)
		}
	}
	n := b.String()
	if n == "utf8" || n == "unicode" {
		return 1
	}
	for _, e := range encodingNames {
		if e == n {
			return 0
		}
	}
	return -1
}

func checkEncoding(name, what string) error {
	switch encodingKind(name) {
	case 1:
		return nil
	case 0:
		return pgerr.New(pgerr.FeatureNotSupported, "conversion with encoding \"%s\" is not supported in pqlite yet", name)
	}
	return pgerr.New(pgerr.InvalidParameterValue, "invalid %s encoding name \"%s\"", what, name)
}

// convertTo is convert_to (mbutils.c:510) for the encoding of the database, UTF8: the bytes of the text.
func convertTo(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	if err := checkEncoding(args[1].(string), "destination"); err != nil {
		return nil, err
	}
	return []byte(args[0].(string)), nil
}

// convertFrom is convert_from (mbutils.c:535) for UTF8: the text of the bytes, which must be valid.
func convertFrom(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	if err := checkEncoding(args[1].(string), "source"); err != nil {
		return nil, err
	}
	s := string(args[0].([]byte))
	if err := pgtypes.VerifyUTF8(s); err != nil {
		return nil, err
	}
	return s, nil
}
