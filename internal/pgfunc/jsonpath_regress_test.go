package pgfunc_test

import (
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgdt"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgfunc"
	"github.com/LeanFoundry/pqlite/internal/pgjsonb"
	"github.com/LeanFoundry/pqlite/internal/pgjsonpath"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

// The statements of PostgreSQL's regression test jsonb_jsonpath that call a jsonb_path_* function with literal
// arguments, or an operator @? or @@, are run against the expected output of PostgreSQL 18.7 that the repository
// vendors, with the time zone that its set time zone statements give.

const jsonbJsonpathOut = "../../tests/regress/pg18/expected/jsonb_jsonpath.out"

var (
	callRe    = regexp.MustCompile(`^select (?:\* from )?(jsonb_path_(?:query|query_array|query_first|exists|match)(?:_tz)?)\((.*)\);$`)
	commentRe = regexp.MustCompile(` -- .*$`)
	zoneRe    = regexp.MustCompile(`^set (?:time zone|local timezone =) (?:'([^']*)'|default);$|^rollback;$`)
	opRe      = regexp.MustCompile(`^select jsonb '((?:[^']|'')*)' (@\?|@@) '((?:[^']|'')*)';$`)
	notReRe   = regexp.MustCompile(`^\(\d+ rows?\)$`)
)

// sqlArgs reads the arguments of a call: string literals, true and false, and silent => true or false.
func sqlArgs(s string) (lits []string, silent *bool, ok bool) {
	for s = strings.TrimSpace(s); s != ""; s = strings.TrimSpace(s) {
		switch {
		case s[0] == '\'':
			i := 1
			var b strings.Builder
			for ; i < len(s); i++ {
				if s[i] == '\'' {
					if i+1 < len(s) && s[i+1] == '\'' {
						b.WriteByte('\'')
						i++
						continue
					}
					break
				}
				b.WriteByte(s[i])
			}
			if i >= len(s) {
				return nil, nil, false
			}
			lits = append(lits, b.String())
			s = s[i+1:]
		default:
			word := s
			if j := strings.IndexAny(s, ","); j >= 0 {
				word = s[:j]
			}
			word = strings.TrimSpace(word)
			s = s[len(word):]
			switch word {
			case "silent => true", "true":
				t := true
				silent = &t
			case "silent => false", "false":
				f := false
				silent = &f
			default:
				return nil, nil, false
			}
		}
		s = strings.TrimSpace(s)
		if strings.HasPrefix(s, ",") {
			s = s[1:]
		} else if s != "" {
			return nil, nil, false
		}
	}
	return lits, silent, true
}

// expected reads the output that follows a statement: an error message, or the values of the rows.
func expected(lines []string) (errMsg string, rows []string, isErr bool) {
	if len(lines) > 0 && strings.HasPrefix(lines[0], "ERROR:  ") {
		return strings.TrimPrefix(lines[0], "ERROR:  "), nil, true
	}
	// header, rule, rows, "(n rows)"
	if len(lines) < 3 {
		return "", nil, false
	}
	for _, l := range lines[2:] {
		if notReRe.MatchString(l) {
			break
		}
		rows = append(rows, strings.TrimRight(strings.TrimPrefix(l, " "), " "))
	}
	return "", rows, false
}

func TestJsonPathRegressOutput(t *testing.T) {
	data, err := os.ReadFile(jsonbJsonpathOut)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(string(data), "\n")
	ctx := &pgfunc.Ctx{Env: pgtypes.DefaultEnv(), Mem: pgfunc.NewAccountant(1 << 28)}
	oids := map[string]int32{
		"jsonb_path_exists": pgoid.F_JSONB_PATH_EXISTS, "jsonb_path_match": pgoid.F_JSONB_PATH_MATCH,
		"jsonb_path_query_array": pgoid.F_JSONB_PATH_QUERY_ARRAY, "jsonb_path_query_first": pgoid.F_JSONB_PATH_QUERY_FIRST,
		"jsonb_path_exists_tz": pgoid.F_JSONB_PATH_EXISTS_TZ, "jsonb_path_match_tz": pgoid.F_JSONB_PATH_MATCH_TZ,
		"jsonb_path_query_array_tz": pgoid.F_JSONB_PATH_QUERY_ARRAY_TZ, "jsonb_path_query_first_tz": pgoid.F_JSONB_PATH_QUERY_FIRST_TZ,
	}
	ctx.Env.Zone, _ = pgdt.LookupZone("PST8PDT")
	run := 0
	for i := 0; i < len(lines); i++ {
		stmt := commentRe.ReplaceAllString(lines[i], "")
		if m := zoneRe.FindStringSubmatch(stmt); m != nil {
			name := m[1]
			if name == "" {
				name = "PST8PDT" // the default zone of pg_regress, which a rollback restores
			}
			z, ok := pgdt.LookupZone(name)
			if hours, err := strconv.Atoi(name); err == nil {
				z, ok = pgdt.FixedZone(-hours*3600), true // a number is the hours east of Greenwich
			}
			if !ok {
				t.Fatalf("%s: zone not found", stmt)
			}
			ctx.Env.Zone = z
			continue
		}
		if !strings.HasPrefix(stmt, "select ") {
			continue
		}
		end := i + 1
		for end < len(lines) && lines[end] != "" {
			end++
		}
		var answer []string // the warnings that come before the answer are not read
		for _, l := range lines[i+1 : end] {
			if !strings.HasPrefix(l, "WARNING:  ") {
				answer = append(answer, l)
			}
		}
		errMsg, rows, isErr := expected(answer)
		var fn string
		var lits []string
		var silent *bool
		operator := false
		if m := callRe.FindStringSubmatch(stmt); m != nil {
			var ok bool
			if lits, silent, ok = sqlArgs(m[2]); !ok || len(lits) < 2 || len(lits) > 3 {
				continue
			}
			fn = m[1]
		} else if m := opRe.FindStringSubmatch(stmt); m != nil {
			lits = []string{strings.ReplaceAll(m[1], "''", "'"), strings.ReplaceAll(m[3], "''", "'")}
			fn, operator = "jsonb_path_exists", true
			if m[2] == "@@" {
				fn = "jsonb_path_match"
			}
		} else {
			continue
		}
		wantRows := rows
		oid := oids[fn]
		if fn == "jsonb_path_query" || fn == "jsonb_path_query_tz" {
			oid = map[string]int32{"jsonb_path_query": pgoid.F_JSONB_PATH_QUERY_ARRAY, "jsonb_path_query_tz": pgoid.F_JSONB_PATH_QUERY_ARRAY_TZ}[fn]
			wantRows = []string{"[" + strings.Join(rows, ", ") + "]"}
		}
		if operator {
			oid = map[int32]int32{pgoid.F_JSONB_PATH_EXISTS: pgoid.F_JSONB_PATH_EXISTS_OPR, pgoid.F_JSONB_PATH_MATCH: pgoid.F_JSONB_PATH_MATCH_OPR}[oid]
		}

		got, gotErr := evalJsonPath(ctx, oid, fn, lits, silent, operator)
		if gotErr != nil {
			if pe, ok := gotErr.(*pgerr.Error); ok && pe.Code == pgerr.FeatureNotSupported && strings.HasSuffix(pe.Message, pgerr.UnsupportedSuffix) {
				t.Errorf("%s\n  refused: %v", stmt, gotErr)
				continue
			}
		}
		run++
		switch {
		case isErr:
			if gotErr == nil {
				t.Errorf("%s\n  got %q, want error %q", stmt, got, errMsg)
			} else if gotErr.Error() != errMsg {
				t.Errorf("%s\n  error %q, want %q", stmt, gotErr.Error(), errMsg)
			}
		case gotErr != nil:
			t.Errorf("%s\n  error %v, want %q", stmt, gotErr, wantRows)
		case got != wantRows[0]:
			t.Errorf("%s\n  got %q, want %q", stmt, got, wantRows[0])
		}
	}
	t.Logf("%d statements run", run)
	if run < 400 {
		t.Errorf("only %d statements were run", run)
	}
}

// evalJsonPath calls the function the way the SQL call does, with the defaults of the omitted arguments, and returns
// what the call prints: t or f, the jsonb text, or "" for NULL.
func evalJsonPath(ctx *pgfunc.Ctx, oid int32, fn string, lits []string, silent *bool, operator bool) (string, error) {
	doc, err := pgjsonb.Canonical(lits[0])
	if err != nil {
		return "", err
	}
	path, err := pgjsonpath.Parse(lits[1])
	if err != nil {
		return "", err
	}
	args := []pgtypes.Datum{doc, path.String()}
	if !operator {
		vars := "{}"
		if len(lits) == 3 {
			if vars, err = pgjsonb.Canonical(lits[2]); err != nil {
				return "", err
			}
		}
		s := int64(0)
		if silent != nil && *silent {
			s = 1
		}
		args = append(args, vars, s)
	}
	f, _, ok := pgfunc.Lookup(oid)
	if !ok {
		return "", pgerr.New(pgerr.FeatureNotSupported, "function %s%s", fn, pgerr.UnsupportedSuffix)
	}
	d, err := f(ctx, args)
	if err != nil {
		return "", err
	}
	switch v := d.(type) {
	case nil:
		return "", nil
	case int64:
		if v != 0 {
			return "t", nil
		}
		return "f", nil
	case string:
		return v, nil
	}
	return "", pgerr.New(pgerr.InternalError, "unexpected result %T", d)
}
