package analyze

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/parser"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgfunc"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

// refRow is one recorded case of testdata/ref/<file>.tsv (see record_test.go): the statement
// and either its result column and tree, or its error.
type refRow struct {
	sql string
	ok  bool
	// ok: the result column, the shape dump of the target expression ("-" if none was recorded)
	// and the folded value as recorded ("-" if not run)
	name            string
	typeOID, typmod int
	tree, value     string
	// err
	code                  string
	position              int
	message, detail, hint string
}

// readRef reads testdata/ref/<file>.tsv.
func readRef(t *testing.T, file string) []refRow {
	t.Helper()
	f, err := os.Open(filepath.Join("testdata", "ref", file+".tsv"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	unq := func(s string) string {
		u, err := strconv.Unquote(s)
		if err != nil {
			t.Fatalf("%s: bad quoted field %s", file, s)
		}
		return u
	}
	num := func(s string) int {
		n, err := strconv.Atoi(s)
		if err != nil {
			t.Fatalf("%s: bad number %q", file, s)
		}
		return n
	}
	var rows []refRow
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, "#") {
			continue
		}
		c := strings.Split(line, "\t")
		if len(c) != 7 {
			t.Fatalf("%s: %d fields in %q", file, len(c), line)
		}
		r := refRow{sql: unq(c[0])}
		switch c[1] {
		case "ok":
			r.ok, r.name, r.typeOID, r.typmod = true, unq(c[2]), num(c[3]), num(c[4])
			r.tree, r.value = c[5], c[6]
			if r.tree != "-" {
				r.tree = unq(r.tree)
			}
		case "err":
			r.code, r.position, r.message, r.detail, r.hint = c[2], num(c[3]), unq(c[4]), unq(c[5]), unq(c[6])
		default:
			t.Fatalf("%s: %q is neither ok nor err", file, c[1])
		}
		rows = append(rows, r)
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	return rows
}

// refDeferred says whether a "... is not supported in pqlite yet" error stands for a feature that a later
// work package adds: numeric and the types pgtypes lacks, subscripts, row expressions and
// sub-selects, and the like. The analyzer names a node it does not handle by its Go type, so a
// message of that kind is a node that Part 1 did not expect, and not deferred.
func refDeferred(msg string) bool {
	return !strings.HasPrefix(msg, "*ast.")
}

// refSkipped pins, for each file, the rows runRef skips and the reason of each: refDeferred lets any
// 0A000 of a deferred kind through, so a 0A000 introduced by a mistake would hide among them. A
// skip that is not listed here, or a listed one that no longer happens, fails the file.
var refSkipped = map[string]map[string]int{
	"coerce": {},
	"oper":   {},
	"func":   {},
	"colref": {},
	"from":   {},
	"target": {},
	"group": {
		// WP2.7 adds the functional dependency on a primary key.
		"functional dependency in GROUP BY is not supported in pqlite yet": 5,
	},
	"agg": {
		"ordered-set aggregates is not supported in pqlite yet": 3,
	},
	"sublink": {},
	"special": {},
	"collate": {},
	"fold":    {},
	"insert":  {},
	"update": {
		// WP4.6 adds the sub-SELECT source of a multiple assignment; WP3.5 and WP4.10 the subscripts and
		// fields of a target column; WP4.7 WHERE CURRENT OF.
		"SET (...) = (SELECT ...) is not supported in pqlite yet":          2,
		"an indirection in a target column is not supported in pqlite yet": 2,
		"WHERE CURRENT OF is not supported in pqlite yet":                  1,
	},
	"delete": {
		"WHERE CURRENT OF is not supported in pqlite yet": 1,
	},
	"returning": {
		// A row type is WP4.10.
		"whole-row reference is not supported in pqlite yet":                 2,
		"a function on a whole-row reference is not supported in pqlite yet": 1,
	},
}

// refSkip counts the rows skipped for one reason.
type refSkip struct {
	reason string
	n      int
}

// skip counts one more row skipped for the reason.
func skip(skips *[]refSkip, reason string) {
	i := slices.IndexFunc(*skips, func(s refSkip) bool { return s.reason == reason })
	if i < 0 {
		*skips = append(*skips, refSkip{reason: reason})
		i = len(*skips) - 1
	}
	(*skips)[i].n++
}

// runRef compares the analyzer with every recorded case of a file: result type OID and typmod,
// error fields, the result column name and the tree shape. The values of the fold file are
// compared with what Fold gives, using fakeCall. A row is skipped
// when the analyzer answers 0A000 "... is not supported in pqlite yet" for a deferred feature (refDeferred)
// and PostgreSQL did not fail so.
func runRef(t *testing.T, file string) {
	rows := readRef(t, file)
	if len(rows) < 40 {
		t.Fatalf("%s: %d recorded cases, want at least 40", file, len(rows))
	}
	for _, r := range rows {
		if !isSelect(r.sql) || r.ok && (r.typeOID == 0 || r.tree == "") || !r.ok && (r.code == "" || r.message == "") {
			t.Fatalf("%s: malformed row %+v", file, r)
		}
	}
	a := testAnalyzer(t)
	var skips []refSkip
	compared, folded, unfolded := 0, 0, 0
	realFolded, realUnfolded := 0, 0
	realCall := (&pgfunc.Ctx{Env: a.Env}).Call
	for _, r := range rows {
		e, name, err := refExpr(a, r.sql)
		if pe, ok := err.(*pgerr.Error); ok && pe.Code == pgerr.FeatureNotSupported && strings.HasSuffix(pe.Message, " is not supported in pqlite yet") &&
			refDeferred(pe.Message) && (r.ok || r.code != pgerr.FeatureNotSupported) {
			skip(&skips, pe.Message)
			continue
		}
		compared++
		if problems := refCompare(r, e, name, err); len(problems) > 0 {
			for _, m := range problems {
				t.Errorf("%s: %s", r.sql, m)
			}
			continue
		}
		if !r.ok {
			continue
		}
		if r.value != "-" {
			switch refFoldValue(t, a, e, r, fakeCall) {
			case foldChecked:
				folded++
			case foldUnknown:
				unfolded++
			}
			if file == "fold" {
				// The same rows through the registered functions.
				switch refFoldValue(t, a, e, r, realCall) {
				case foldChecked:
					realFolded++
				case foldUnknown:
					realUnfolded++
				}
			}
		}
	}
	t.Logf("%s: %d rows, %d compared, %d skipped", file, len(rows), compared, len(rows)-compared)
	if file == "fold" {
		t.Logf("fold: %d values checked, %d left unfolded by the fake Call", folded, unfolded)
		if folded < 30 {
			t.Errorf("fold: only %d values checked, want at least 30", folded)
		}
		t.Logf("fold: %d values checked with pgfunc, %d left unfolded (function not registered)", realFolded, realUnfolded)
		if realFolded < 30 {
			t.Errorf("fold: only %d values checked with pgfunc, want at least 30", realFolded)
		}
	}
	gotSkipped := map[string]int{}
	for _, s := range skips {
		t.Logf("  skipped %d: %s", s.n, s.reason)
		gotSkipped[s.reason] = s.n
	}
	if !maps.Equal(gotSkipped, refSkipped[file]) {
		t.Errorf("%s: skipped rows\n got  %v\n want %v", file, gotSkipped, refSkipped[file])
	}
}

// refExpr analyzes a recorded statement with Statement and returns its first result column, the
// expression and the name.
func refExpr(a *Analyzer, sql string) (Expr, string, error) {
	q, err := qrefStatement(a, sql)
	if err != nil {
		return nil, "", err
	}
	return q.TargetList[0].Expr, q.TargetList[0].ResName, nil
}

// refCompare compares the analyzer's result for a recorded statement with the row: the error
// fields, or the column name, type OID, typmod and shape dump. It returns what differs.
func refCompare(r refRow, e Expr, name string, err error) []string {
	if !r.ok {
		pe, ok := err.(*pgerr.Error)
		switch {
		case err == nil:
			return []string{fmt.Sprintf("want error %s %q, got a tree", r.code, r.message)}
		case !ok:
			return []string{fmt.Sprintf("want error %s %q, got %v", r.code, r.message, err)}
		case pe.Code != r.code || pe.Position != r.position || pe.Message != r.message || pe.Detail != r.detail || pe.Hint != r.hint:
			return []string{fmt.Sprintf("\n got  %s pos=%d %q detail=%q hint=%q\n want %s pos=%d %q detail=%q hint=%q",
				pe.Code, pe.Position, pe.Message, pe.Detail, pe.Hint, r.code, r.position, r.message, r.detail, r.hint)}
		}
		return nil
	}
	if err != nil {
		return []string{fmt.Sprintf("want type %d, got error %v", r.typeOID, err)}
	}
	var problems []string
	if name != r.name {
		problems = append(problems, fmt.Sprintf("name %q, want %q", name, r.name))
	}
	if got, want := ExprType(e), uint32(r.typeOID); got != want {
		problems = append(problems, fmt.Sprintf("type %d, want %d", got, want))
	}
	if got, want := ExprTypMod(e), int32(r.typmod); got != want {
		problems = append(problems, fmt.Sprintf("typmod %d, want %d", got, want))
	}
	if r.tree != "-" {
		var b strings.Builder
		if err := Dump(&b, e, false); err != nil {
			return append(problems, err.Error())
		}
		if got, want := b.String(), r.tree; got != want {
			problems = append(problems, fmt.Sprintf("tree\n got:\n%s want:\n%s", got, want))
		}
	}
	return problems
}

// hasDuplicate reports whether a name occurs twice in names.
func hasDuplicate(names []string) bool {
	seen := map[string]bool{}
	for _, n := range names {
		if seen[n] {
			return true
		}
		seen[n] = true
	}
	return false
}

// isSelect says whether a recorded statement starts with SELECT, in any case: a statement of
// errors.sql is written in lower case, and the target list may be empty ("select").
func isSelect(sql string) bool { return len(sql) >= 6 && strings.EqualFold(sql[:6], "select") }

// isDML says whether a recorded statement is an INSERT, UPDATE or DELETE, in any case.
func isDML(sql string) bool {
	for _, verb := range []string{"insert ", "update ", "delete "} {
		if len(sql) >= len(verb) && strings.EqualFold(sql[:len(verb)], verb) {
			return true
		}
	}
	return false
}

// isQuery says whether a recorded statement of a query file is a query: it starts with SELECT or
// VALUES, in any case, or with a parenthesis, as a set operation of parenthesized queries does, or
// it is an INSERT, UPDATE or DELETE.
func isQuery(sql string) bool {
	return isSelect(sql) || len(sql) >= 6 && strings.EqualFold(sql[:6], "values") || strings.HasPrefix(sql, "(") || isDML(sql)
}

// qrefRow is one recorded case of a query file of testdata/ref (see record_test.go): the
// statement and either the result columns and the shape dump of the whole Query, or its error.
// The tab fields are those of refRow; for an ok row the name field holds the quoted names of
// the result columns joined by ",", the type and typmod fields hold their integers joined by
// ",", the tree is the shape of the whole Query ("-" if none was recorded) and the value is "-".
type qrefRow struct {
	sql  string
	ok   bool
	tree string
	// ok: one entry per result column, none for a statement with no target list
	names           []string
	typeOIDs, mods  []int
	code            string
	position        int
	message, detail string
	hint            string
}

// parseQRef reads the rows of a query file; file names it in the failures.
func parseQRef(t *testing.T, file string, r io.Reader) []qrefRow {
	t.Helper()
	unq := func(s string) string {
		u, err := strconv.Unquote(s)
		if err != nil {
			t.Fatalf("%s: bad quoted field %s", file, s)
		}
		return u
	}
	num := func(s string) int {
		n, err := strconv.Atoi(s)
		if err != nil {
			t.Fatalf("%s: bad number %q", file, s)
		}
		return n
	}
	nums := func(s string) []int {
		if s == "" {
			return nil
		}
		var out []int
		for _, f := range strings.Split(s, ",") {
			out = append(out, num(f))
		}
		return out
	}
	var rows []qrefRow
	sc := bufio.NewScanner(r)
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, "#") {
			continue
		}
		c := strings.Split(line, "\t")
		if len(c) != 7 {
			t.Fatalf("%s: %d fields in %q", file, len(c), line)
		}
		row := qrefRow{sql: unq(c[0])}
		switch c[1] {
		case "ok":
			row.ok, row.tree = true, c[5]
			for rest := c[2]; rest != ""; {
				quoted, err := strconv.QuotedPrefix(rest)
				if err != nil {
					t.Fatalf("%s: bad name field %s", file, c[2])
				}
				row.names = append(row.names, unq(quoted))
				if rest = rest[len(quoted):]; rest != "" {
					if rest[0] != ',' {
						t.Fatalf("%s: bad name field %s", file, c[2])
					}
					rest = rest[1:]
				}
			}
			row.typeOIDs, row.mods = nums(c[3]), nums(c[4])
			if row.tree != "-" {
				row.tree = unq(row.tree)
			}
		case "err":
			row.code, row.position, row.message, row.detail, row.hint = c[2], num(c[3]), unq(c[4]), unq(c[5]), unq(c[6])
		default:
			t.Fatalf("%s: %q is neither ok nor err", file, c[1])
		}
		rows = append(rows, row)
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	return rows
}

// readQRef reads testdata/ref/<file>.tsv of query rows.
func readQRef(t *testing.T, file string) []qrefRow {
	t.Helper()
	f, err := os.Open(filepath.Join("testdata", "ref", file+".tsv"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	return parseQRef(t, file, f)
}

// qrefColumns are the names, type OIDs and typmods of the result columns of q: its target
// entries that are not junk, or for an INSERT, UPDATE or DELETE its RETURNING list.
func qrefColumns(q *Query) (names []string, types, mods []int) {
	list := q.TargetList
	if q.CommandType != CmdSelect {
		list = q.ReturningList
	}
	for _, te := range list {
		if !te.ResJunk {
			names = append(names, te.ResName)
			types = append(types, int(ExprType(te.Expr)))
			mods = append(mods, int(ExprTypMod(te.Expr)))
		}
	}
	return names, types, mods
}

// qrefCompare compares the analyzer's result for a recorded statement with the row: the error
// fields, or the result columns and the shape dump of the Query. It returns what differs. When
// two result columns of a SELECT have one name the recorder stored the view with its own column
// names, so the resnames of the top-level target list are left out of the shape.
func qrefCompare(r qrefRow, q *Query, err error) []string {
	if !r.ok {
		return refCompare(refRow{ok: false, code: r.code, position: r.position, message: r.message, detail: r.detail, hint: r.hint}, nil, "", err)
	}
	if err != nil {
		return []string{fmt.Sprintf("want columns %q, got error %v", r.names, err)}
	}
	var problems []string
	names, types, mods := qrefColumns(q)
	if got, want := fmt.Sprintf("%q %v %v", names, types, mods), fmt.Sprintf("%q %v %v", r.names, r.typeOIDs, r.mods); got != want {
		problems = append(problems, fmt.Sprintf("columns (names, types, typmods)\n got  %s\n want %s", got, want))
	}
	if r.tree == "-" {
		return problems
	}
	shaped := q
	if hasDuplicate(r.names) && q.CommandType == CmdSelect {
		c := *q
		c.TargetList = make([]*TargetEntry, len(q.TargetList))
		for i, te := range q.TargetList {
			blank := *te
			blank.ResName = ""
			c.TargetList[i] = &blank
		}
		shaped = &c
	}
	var b strings.Builder
	if err := DumpQuery(&b, shaped, false); err != nil {
		return append(problems, err.Error())
	}
	if got, want := b.String(), r.tree; got != want {
		problems = append(problems, fmt.Sprintf("tree\n got:\n%s want:\n%s", got, want))
	}
	return problems
}

// qrefAnalyze analyzes one recorded statement.
type qrefAnalyze func(a *Analyzer, sql string) (*Query, error)

// checkQRef compares the analyzer with every row: result columns, error fields and the shape of
// the Query. A row is skipped, as runRef does, when the analyzer answers 0A000 "... is not
// supported yet" for a deferred feature (refDeferred) and PostgreSQL did not fail so. It returns
// the skips by reason, the rows compared and the rows whose tree was compared.
func checkQRef(t *testing.T, a *Analyzer, rows []qrefRow, analyze qrefAnalyze) (skips map[string]int, compared, trees int) {
	t.Helper()
	skips = map[string]int{}
	for _, r := range rows {
		q, err := analyze(a, r.sql)
		if pe, ok := err.(*pgerr.Error); ok && pe.Code == pgerr.FeatureNotSupported && strings.HasSuffix(pe.Message, " is not supported in pqlite yet") &&
			refDeferred(pe.Message) && (r.ok || r.code != pgerr.FeatureNotSupported) {
			skips[pe.Message]++
			continue
		}
		compared++
		if problems := qrefCompare(r, q, err); len(problems) > 0 {
			for _, m := range problems {
				t.Errorf("%s: %s", r.sql, m)
			}
			continue
		}
		if r.ok && r.tree != "-" {
			trees++
		}
	}
	return skips, compared, trees
}

// runQRef compares the analyzer with every recorded case of a query file. A file has at least 40
// rows, 25 of them with a compared tree, but the errors file, which holds the statements of the
// regression test of the same name. The skips are pinned in refSkipped.
func runQRef(t *testing.T, file string, analyze qrefAnalyze) {
	rows := readQRef(t, file)
	if file != "errors" && len(rows) < 40 {
		t.Fatalf("%s: %d recorded cases, want at least 40", file, len(rows))
	}
	for _, r := range rows {
		if !isQuery(r.sql) || r.ok && (r.tree == "" || len(r.typeOIDs) != len(r.names) || len(r.mods) != len(r.names)) || !r.ok && (r.code == "" || r.message == "") {
			t.Fatalf("%s: malformed row %+v", file, r)
		}
	}
	skips, compared, trees := checkQRef(t, testAnalyzer(t), rows, analyze)
	t.Logf("%s: %d rows, %d compared, %d with a compared tree, %d skipped", file, len(rows), compared, trees, len(rows)-compared)
	if file != "errors" && trees < 25 {
		t.Errorf("%s: only %d rows have a compared tree, want at least 25", file, trees)
	}
	for reason, n := range skips {
		t.Logf("  skipped %d: %s", n, reason)
	}
	if !maps.Equal(skips, refSkipped[file]) {
		t.Errorf("%s: skipped rows\n got  %v\n want %v", file, skips, refSkipped[file])
	}
}

type foldResult int

const (
	foldChecked foldResult = iota // the value matches PostgreSQL's
	foldUnknown                   // the tree stayed, because the fake Call lacks a function
	foldFailed                    // the value differs; reported
)

// refFoldValue folds e with call and compares the result with the value PostgreSQL recorded
// for the row: \N, the text, or error(sqlstate)="message".
func refFoldValue(t *testing.T, a *Analyzer, e Expr, r refRow, call CallFunc) foldResult {
	t.Helper()
	fa := *a
	fa.Call = call
	f, err := fa.Fold(context.Background(), e)
	if code, msg, isErr := strings.Cut(strings.TrimPrefix(r.value, "error("), ")="); strings.HasPrefix(r.value, "error(") && isErr {
		m, uerr := strconv.Unquote(msg)
		if uerr != nil {
			t.Fatalf("%s: bad recorded error %s", r.sql, r.value)
		}
		pe, ok := err.(*pgerr.Error)
		switch {
		case err == nil && !isConst(f):
			return foldUnknown
		case !ok || pe.Code != code || pe.Message != m || pe.Position != 0:
			t.Errorf("%s: fold gave %v, want error %s %q with no position", r.sql, err, code, m)
			return foldFailed
		}
		return foldChecked
	}
	if err != nil {
		t.Errorf("%s: fold failed: %v, want value %s", r.sql, err, r.value)
		return foldFailed
	}
	if !isConst(f) {
		return foldUnknown
	}
	want := `\N`
	if r.value != want {
		var uerr error
		if want, uerr = strconv.Unquote(r.value); uerr != nil {
			t.Fatalf("%s: bad recorded value %s", r.sql, r.value)
		}
	}
	got := `\N`
	if c := f.(*Const); !c.IsNull {
		pt, ok := pgtypes.Lookup(c.Type)
		if !ok {
			t.Errorf("%s: no codec for type %d", r.sql, c.Type)
			return foldFailed
		}
		var oerr error
		if got, oerr = pt.Out(c.Val, a.Env); oerr != nil {
			t.Errorf("%s: %v", r.sql, oerr)
			return foldFailed
		}
	}
	if got != want {
		t.Errorf("%s: folded to %q, want %q", r.sql, got, want)
		return foldFailed
	}
	return foldChecked
}

func isConst(e Expr) bool {
	_, ok := e.(*Const)
	return ok
}

func TestRefCoerce(t *testing.T)    { runRef(t, "coerce") }
func TestRefOper(t *testing.T)      { runRef(t, "oper") }
func TestRefFunc(t *testing.T)      { runRef(t, "func") }
func TestRefColref(t *testing.T)    { runRef(t, "colref") }
func TestRefSpecial(t *testing.T)   { runRef(t, "special") }
func TestRefCollate(t *testing.T)   { runRef(t, "collate") }
func TestRefFold(t *testing.T)      { runRef(t, "fold") }
func TestRefFrom(t *testing.T)      { runQRef(t, "from", qrefStatement) }
func TestRefTarget(t *testing.T)    { runQRef(t, "target", qrefStatement) }
func TestRefClause(t *testing.T)    { runQRef(t, "clause", qrefStatement) }
func TestRefSort(t *testing.T)      { runQRef(t, "sort", qrefStatement) }
func TestRefGroup(t *testing.T)     { runQRef(t, "group", qrefStatement) }
func TestRefAgg(t *testing.T)       { runQRef(t, "agg", qrefStatement) }
func TestRefSublink(t *testing.T)   { runQRef(t, "sublink", qrefStatement) }
func TestRefValues(t *testing.T)    { runQRef(t, "values", qrefStatement) }
func TestRefSetop(t *testing.T)     { runQRef(t, "setop", qrefStatement) }
func TestRefLocking(t *testing.T)   { runQRef(t, "locking", qrefStatement) }
func TestRefErrors(t *testing.T)    { runQRef(t, "errors", qrefStatement) }
func TestRefInsert(t *testing.T)    { runQRef(t, "insert", qrefStatement) }
func TestRefUpdate(t *testing.T)    { runQRef(t, "update", qrefStatement) }
func TestRefDelete(t *testing.T)    { runQRef(t, "delete", qrefStatement) }
func TestRefReturning(t *testing.T) { runQRef(t, "returning", qrefStatement) }

// qrefStatement analyzes a recorded statement with Statement.
func qrefStatement(a *Analyzer, sql string) (*Query, error) {
	stmts, err := parser.Parse(sql)
	if err != nil {
		// A syntax error is an error of the statement, as the session reports it.
		var pe *parser.Error
		if errors.As(err, &pe) {
			e := pgerr.New(pe.Code, "%s", pe.Message)
			e.Position = pe.Pos
			return nil, e
		}
		return nil, err
	}
	return a.Statement(context.Background(), sql, stmts[0].Node)
}

// TestParseQRef: the name field is read with strconv.QuotedPrefix, so a name may hold a comma, a
// quote or a tab; a statement may have no result column.
func TestParseQRef(t *testing.T) {
	text := "# a comment\n" +
		strconv.Quote("SELECT 1 AS a, 2 AS \"b,c\"") + "\tok\t" + strconv.Quote("a") + "," + strconv.Quote("b,c") + "\t23,23\t-1,-1\t" + strconv.Quote("Query\n  x\n") + "\t-\n" +
		strconv.Quote("SELECT 1 AS \"q\"\"\t,\"") + "\tok\t" + strconv.Quote(`q"`+"\t,") + "\t25\t-1\t-\t-\n" +
		strconv.Quote("select") + "\tok\t\t\t\t" + strconv.Quote("Query\n") + "\t-\n" +
		strconv.Quote("SELECT 1, 2") + "\tok\t" + strconv.Quote("?column?") + "," + strconv.Quote("?column?") + "\t23,23\t-1,-1\t" + strconv.Quote("Query\n") + "\t-\n" +
		strconv.Quote("SELECT nosuch") + "\terr\t42703\t8\t" + strconv.Quote(`column "nosuch" does not exist`) + "\t" + strconv.Quote("") + "\t" + strconv.Quote("a hint") + "\n"
	rows := parseQRef(t, "inline", strings.NewReader(text))
	want := []qrefRow{
		{sql: `SELECT 1 AS a, 2 AS "b,c"`, ok: true, names: []string{"a", "b,c"}, typeOIDs: []int{23, 23}, mods: []int{-1, -1}, tree: "Query\n  x\n"},
		{sql: "SELECT 1 AS \"q\"\"\t,\"", ok: true, names: []string{"q\"\t,"}, typeOIDs: []int{25}, mods: []int{-1}, tree: "-"},
		{sql: "select", ok: true, tree: "Query\n"},
		{sql: "SELECT 1, 2", ok: true, names: []string{"?column?", "?column?"}, typeOIDs: []int{23, 23}, mods: []int{-1, -1}, tree: "Query\n"},
		{sql: "SELECT nosuch", code: "42703", position: 8, message: `column "nosuch" does not exist`, hint: "a hint"},
	}
	if len(rows) != len(want) {
		t.Fatalf("%d rows, want %d: %+v", len(rows), len(want), rows)
	}
	for i := range want {
		if got, w := fmt.Sprintf("%+v", rows[i]), fmt.Sprintf("%+v", want[i]); got != w {
			t.Errorf("row %d:\n got  %s\n want %s", i, got, w)
		}
	}
}

// qrefQuery is SELECT 1 AS a, 'x' AS b ORDER BY 1 + 1 with a junk sort column.
func qrefQuery() *Query {
	return &Query{CommandType: CmdSelect, JoinTree: &FromExpr{}, TargetList: []*TargetEntry{
		{Expr: int4Const(1), ResNo: 1, ResName: "a"},
		{Expr: &Const{Type: 25, TypMod: -1, Coll: 100, Val: "x", Loc: -1}, ResNo: 2, ResName: "b"},
		{Expr: int4Const(2), ResNo: 3, SortGroupRef: 1, ResJunk: true},
	}, SortClause: []*SortGroupClause{{TLESortGroupRef: 1, EqOp: 96, SortOp: 97, Hashable: true}}}
}

func TestQRefCompare(t *testing.T) {
	q := qrefQuery()
	var b strings.Builder
	if err := DumpQuery(&b, q, false); err != nil {
		t.Fatal(err)
	}
	row := qrefRow{sql: "SELECT 1 AS a, 'x' AS b", ok: true, names: []string{"a", "b"}, typeOIDs: []int{23, 25}, mods: []int{-1, -1}, tree: b.String()}
	if p := qrefCompare(row, q, nil); len(p) != 0 {
		t.Errorf("a matching row: %v", p)
	}
	for name, mutate := range map[string]func(r *qrefRow){
		"a name":   func(r *qrefRow) { r.names = []string{"a", "c"} },
		"a type":   func(r *qrefRow) { r.typeOIDs = []int{23, 1043} },
		"a typmod": func(r *qrefRow) { r.mods = []int{-1, 7} },
		"a column": func(r *qrefRow) { r.names, r.typeOIDs, r.mods = r.names[:1], r.typeOIDs[:1], r.mods[:1] },
		"the tree": func(r *qrefRow) { r.tree = strings.Replace(r.tree, "constcollid=100", "constcollid=0", 1) },
	} {
		r := row
		mutate(&r)
		if p := qrefCompare(r, q, nil); len(p) != 1 {
			t.Errorf("%s differs: %d problems %v, want 1", name, len(p), p)
		}
	}
	untreed := row
	untreed.tree, untreed.typeOIDs = "-", []int{23, 1043}
	if p := qrefCompare(untreed, q, nil); len(p) != 1 {
		t.Errorf("a recorded - tree is not compared, columns still are: %v", p)
	}
	if p := qrefCompare(row, nil, pgerr.New(pgerr.SyntaxError, "boom")); len(p) != 1 {
		t.Errorf("an error where columns were recorded: %v", p)
	}

	// An error row: code, position, message, detail and hint.
	er := qrefRow{sql: "SELECT nosuch", code: pgerr.UndefinedColumn, position: 8, message: `column "nosuch" does not exist`, hint: "h"}
	good := &pgerr.Error{Code: pgerr.UndefinedColumn, Position: 8, Message: er.message, Hint: "h"}
	if p := qrefCompare(er, nil, good); len(p) != 0 {
		t.Errorf("a matching error: %v", p)
	}
	bad := *good
	bad.Position = 9
	if p := qrefCompare(er, nil, &bad); len(p) != 1 {
		t.Errorf("an error at another position: %v", p)
	}
	if p := qrefCompare(er, q, nil); len(p) != 1 {
		t.Errorf("a tree where an error was recorded: %v", p)
	}

	// Two columns of one name: the recorded tree has no top-level resnames.
	dq := &Query{CommandType: CmdSelect, JoinTree: &FromExpr{}, TargetList: []*TargetEntry{
		{Expr: int4Const(1), ResNo: 1, ResName: "?column?"}, {Expr: int4Const(2), ResNo: 2, ResName: "?column?"}}}
	const leaf = "      Const consttype=23 consttypmod=-1 constcollid=0 constisnull=false\n"
	te := func(n string) string {
		return "    TargetEntry resno=" + n + " resname=\"\" ressortgroupref=0 resorigtbl=0 resorigcol=0 resjunk=false\n" + leaf
	}
	dr := qrefRow{sql: "SELECT 1, 2", ok: true, names: []string{"?column?", "?column?"}, typeOIDs: []int{23, 23}, mods: []int{-1, -1},
		tree: "Query commandtype=1 hasaggs=false haswindowfuncs=false hassublinks=false hasdistincton=false hasgrouprte=false hasforupdate=false limitoption=0\n" +
			"  jointree:\n    FromExpr\n  targetlist:\n" + te("1") + te("2")}
	if p := qrefCompare(dr, dq, nil); len(p) != 0 {
		t.Errorf("duplicate names: %v", p)
	}
}

// TestQRefCompareDML: the result columns of an INSERT, UPDATE or DELETE are its RETURNING list, and
// the names of the target list stay in the shape when two RETURNING columns have one name (they are
// the names of the table's columns, which no view renames).
func TestQRefCompareDML(t *testing.T) {
	q := &Query{CommandType: CmdInsert, ResultRelation: 1, JoinTree: &FromExpr{},
		TargetList: []*TargetEntry{{Expr: int4Const(1), ResNo: 1, ResName: "a"}},
		ReturningList: []*TargetEntry{
			{Expr: int4Const(1), ResNo: 1, ResName: "x"},
			{Expr: &Const{Type: 25, TypMod: -1, Coll: 100, Val: "y", Loc: -1}, ResNo: 2, ResName: "x"}}}
	if names, types, mods := qrefColumns(q); fmt.Sprint(names, types, mods) != "[x x] [23 25] [-1 -1]" {
		t.Errorf("columns of a DML Query: %v %v %v", names, types, mods)
	}
	var b strings.Builder
	if err := DumpQuery(&b, q, false); err != nil {
		t.Fatal(err)
	}
	row := qrefRow{sql: "INSERT INTO t (a) VALUES (1) RETURNING 1 AS x, 'y' AS x", ok: true, names: []string{"x", "x"}, typeOIDs: []int{23, 25}, mods: []int{-1, -1}, tree: b.String()}
	if p := qrefCompare(row, q, nil); len(p) != 0 {
		t.Errorf("duplicate RETURNING names: %v", p)
	}
	row.tree = strings.Replace(row.tree, `resname="a"`, `resname=""`, 1)
	if p := qrefCompare(row, q, nil); len(p) != 1 {
		t.Errorf("a blanked target name must differ: %v", p)
	}
	none := &Query{CommandType: CmdDelete, ResultRelation: 1, JoinTree: &FromExpr{}}
	if names, _, _ := qrefColumns(none); len(names) != 0 {
		t.Errorf("columns of a DELETE without RETURNING: %v", names)
	}
}

func TestIsDML(t *testing.T) {
	for sql, want := range map[string]bool{
		"INSERT INTO t DEFAULT VALUES": true, "update t set a = 1": true, "Delete FROM t": true,
		"SELECT 1": false, "VALUES (1)": false, "(SELECT 1)": false, "": false, "insert": false,
	} {
		if got := isDML(sql); got != want {
			t.Errorf("isDML(%q) = %t, want %t", sql, got, want)
		}
		if want && !isQuery(sql) {
			t.Errorf("isQuery(%q) is false for a DML statement", sql)
		}
	}
}

// TestCheckQRef: matching and differing rows, and a deferred 0A000 that is skipped and counted.
func TestCheckQRef(t *testing.T) {
	q := qrefQuery()
	var b strings.Builder
	if err := DumpQuery(&b, q, false); err != nil {
		t.Fatal(err)
	}
	rows := []qrefRow{
		{sql: "SELECT 1 AS a, 'x' AS b", ok: true, names: []string{"a", "b"}, typeOIDs: []int{23, 25}, mods: []int{-1, -1}, tree: b.String()},
		{sql: "SELECT 1 AS a, 'x' AS b ORDER BY 1", ok: true, names: []string{"a", "b"}, typeOIDs: []int{23, 25}, mods: []int{-1, -1}, tree: "-"},
		{sql: "SELECT nosuch", code: pgerr.UndefinedColumn, position: 8, message: "boom"},
		{sql: "SELECT * FROM LATERAL (SELECT 1) s", ok: true, tree: "-"},
		{sql: "select", ok: true, tree: "-"},
	}
	var got []string
	analyze := func(a *Analyzer, sql string) (*Query, error) {
		got = append(got, sql)
		switch sql {
		case "SELECT nosuch":
			return nil, &pgerr.Error{Code: pgerr.UndefinedColumn, Position: 8, Message: "boom"}
		case "select":
			return &Query{CommandType: CmdSelect, JoinTree: &FromExpr{}}, nil
		case rows[3].sql:
			return nil, &pgerr.Error{Code: pgerr.FeatureNotSupported, Message: "LATERAL is not supported in pqlite yet"}
		}
		return q, nil
	}
	skips, compared, trees := checkQRef(t, nil, rows, analyze)
	if compared != 4 || trees != 1 || len(skips) != 1 || skips["LATERAL is not supported in pqlite yet"] != 1 || len(got) != len(rows) {
		t.Errorf("skips %v, %d compared, %d trees, %d analyzed", skips, compared, trees, len(got))
	}
}
