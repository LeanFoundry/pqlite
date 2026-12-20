package session

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"unsafe"

	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/exec"
	"github.com/LeanFoundry/pqlite/internal/parser"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/rewrite"
	"github.com/LeanFoundry/pqlite/internal/sched"
	"github.com/LeanFoundry/pqlite/internal/sqlitex"
	"github.com/LeanFoundry/pqlite/internal/testdb"
	"github.com/LeanFoundry/pqlite/internal/wire"
)

var _ wire.Extended = (*Session)(nil)
var _ wire.Texter = (*Session)(nil)

func parse(s *Session, name, sql string, declared ...uint32) error {
	return s.Parse(context.Background(), name, sql, declared)
}

func mustParse(t *testing.T, s *Session, name, sql string, declared ...uint32) {
	t.Helper()
	if err := parse(s, name, sql, declared...); err != nil {
		t.Fatalf("Parse %q %q: %v", name, sql, err)
	}
}

// described is what Describe S answers, with each column as name:type:typmod:attnum.
type described struct {
	types []uint32
	cols  []string
	rows  bool
}

func describe(t *testing.T, s *Session, name string) described {
	t.Helper()
	types, cols, rows, err := s.DescribeStatement(context.Background(), name)
	if err != nil {
		t.Fatalf("Describe S %q: %v", name, err)
	}
	if types == nil {
		t.Fatalf("Describe S %q: nil parameter types", name)
	}
	d := described{types: types, rows: rows}
	for _, c := range cols {
		d.cols = append(d.cols, fmt.Sprintf("%s:%d:%d:%d", c.Name, c.DataTypeOID, c.TypeModifier, c.TableAttributeNumber))
	}
	return d
}

func TestParseInfers(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE ext_t (a integer PRIMARY KEY, b text, c varchar(5), d name)")
	for _, c := range []struct {
		name     string
		sql      string
		declared []uint32
		want     described
	}{
		{"select", "SELECT $1 + 1", nil, described{[]uint32{23}, []string{"?column?:23:-1:0"}, true}},
		{"cast", "SELECT $1::bigint", nil, described{[]uint32{20}, []string{"int8:20:-1:0"}, true}},
		{"declared", "SELECT $1", []uint32{25}, described{[]uint32{25}, []string{"?column?:25:-1:0"}, true}},
		{"declared and inferred", "SELECT $1, $2", []uint32{0, 23}, described{[]uint32{25, 23}, []string{"?column?:25:-1:0", "?column?:23:-1:0"}, true}},
		{"more declared than used", "SELECT 1", []uint32{23, 25}, described{[]uint32{23, 25}, []string{"?column?:23:-1:0"}, true}},
		{"table columns", "SELECT c, d FROM ext_t WHERE a = $1", nil, described{[]uint32{23}, []string{"c:1043:9:3", "d:19:-1:4"}, true}},
		{"insert", "INSERT INTO ext_t (a, b) VALUES ($1, $2)", nil, described{[]uint32{23, 25}, nil, false}},
		{"insert returning", "INSERT INTO ext_t (a, b, c, d) VALUES ($1, $2, $3, $4) RETURNING *", nil,
			described{[]uint32{23, 25, 1043, 19}, []string{"a:23:-1:1", "b:25:-1:2", "c:1043:9:3", "d:19:-1:4"}, true}},
		{"update", "UPDATE ext_t SET a = $1 WHERE b = $2", nil, described{[]uint32{23, 25}, nil, false}},
		{"delete returning", "DELETE FROM ext_t WHERE a = $1 RETURNING b", nil, described{[]uint32{23}, []string{"b:25:-1:2"}, true}},
		{"show", "SHOW application_name", nil, described{[]uint32{}, []string{"application_name:25:-1:0"}, true}},
		{"show all", "SHOW ALL", nil, described{[]uint32{}, []string{"name:25:-1:0", "setting:25:-1:0", "description:25:-1:0"}, true}},
		{"set", "SET application_name = 'x'", nil, described{[]uint32{}, nil, false}},
		{"create table", "CREATE TABLE ext_u (a integer)", nil, described{[]uint32{}, nil, false}},
		{"utility keeps declared types", "SET application_name = 'x'", []uint32{23}, described{[]uint32{23}, nil, false}},
		{"empty", "", nil, described{[]uint32{}, nil, false}},
		{"blank", " ; ", nil, described{[]uint32{}, nil, false}},
	} {
		t.Run(c.name, func(t *testing.T) {
			mustParse(t, s, "", c.sql, c.declared...)
			if got := describe(t, s, ""); !slices.Equal(got.types, c.want.types) || !slices.Equal(got.cols, c.want.cols) || got.rows != c.want.rows {
				t.Errorf("%q: Describe = %+v, want %+v", c.sql, got, c.want)
			}
		})
	}
	// Parse does not run the statement.
	if got := rowsOf(t, s, "SELECT count(*) FROM ext_t"); got[0] != "0" {
		t.Errorf("rows after the Parse of INSERT: %v", got)
	}
	if got := rowsOf(t, s, "SELECT count(*) FROM pg_class WHERE relname = 'ext_u'"); got[0] != "0" {
		t.Errorf("ext_u exists after the Parse of CREATE TABLE: %v", got)
	}
}

// Statement writes the resolved types into the slice it is given: Parse hands it a copy (section 14).
func TestParseDoesNotChangeDeclared(t *testing.T) {
	s := open(t, nil)
	declared := []uint32{0, 0}
	mustParse(t, s, "", "SELECT $1 + 1, $2 || 'x'", declared...)
	if !slices.Equal(declared, []uint32{0, 0}) {
		t.Errorf("declared types are now %v", declared)
	}
	if got := describe(t, s, ""); !slices.Equal(got.types, []uint32{23, 25}) {
		t.Errorf("types %v, want [23 25]", got.types)
	}
	// A statement that fails halfway leaves nothing behind for the next Parse.
	if err := parse(s, "", "SELECT $1, $1 + 1", declared...); err == nil {
		t.Fatal("no error for $1 used as two types")
	}
	if !slices.Equal(declared, []uint32{0, 0}) {
		t.Errorf("declared types after an error are %v", declared)
	}
}

func TestParseErrors(t *testing.T) {
	s := open(t, nil)
	mustParse(t, s, "s", "SELECT 1")
	for _, c := range []struct {
		name, stmt, sql string
		code, msg       string
		pos             int
	}{
		{"syntax", "", "SELEC 1", "42601", `syntax error at or near "SELEC"`, 1},
		{"two statements", "", "SELECT 1; SELECT 2", "42601", "cannot insert multiple commands into a prepared statement", 0},
		{"existing name", "s", "SELECT 2", "42P05", `prepared statement "s" already exists`, 0},
		{"undefined table", "", "SELECT * FROM ext_missing", "42P01", `relation "ext_missing" does not exist`, 15},
		{"parameter without a type", "n", "SELECT $1 IS NULL", "42P18", "could not determine data type of parameter $1", 0},
		{"gap in parameters", "n", "SELECT $2", "42P18", "could not determine data type of parameter $1", 0},
		{"no parameter 0", "n", "SELECT $0", "42P02", "there is no parameter $0", 8},
		{"invalid UTF-8 in the text", "", "SELECT '\xff'", "22021", `invalid byte sequence for encoding "UTF8": 0xff`, 0},
		{"invalid UTF-8 in the name", "\xff", "SELECT 1", "22021", `invalid byte sequence for encoding "UTF8": 0xff`, 0},
		{"unsupported statement", "", "LOAD 'x'", "0A000", "LOAD is not supported in pqlite yet", 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			pe := wantErr(t, parse(s, c.stmt, c.sql), c.code, c.msg)
			if pe.Position != c.pos {
				t.Errorf("position %d, want %d", pe.Position, c.pos)
			}
		})
	}
	// A failed Parse stores nothing; the statement that was there stays as it was.
	_, _, _, err := s.DescribeStatement(context.Background(), "n")
	wantErr(t, err, "26000", `prepared statement "n" does not exist`)
	if got := describe(t, s, "s"); !slices.Equal(got.cols, []string{"?column?:23:-1:0"}) {
		t.Errorf("statement s is now %+v", got)
	}
}

func TestPreparedLimit(t *testing.T) {
	s := openWith(t, Config{Settings: map[string]string{"pqlite.max_prepared_statements": "3"}}, nil)
	for i := range 3 {
		mustParse(t, s, fmt.Sprint("s", i), fmt.Sprintf("SELECT %d", i))
	}
	pe := wantErr(t, parse(s, "s3", "SELECT 3"), "53400", "too many prepared statements")
	if pe.Hint != `Close one or increase "pqlite.max_prepared_statements".` {
		t.Errorf("hint %q", pe.Hint)
	}
	// The duplicate check comes first, and the unnamed statement never counts.
	wantErr(t, parse(s, "s0", "SELECT 9"), "42P05", `prepared statement "s0" already exists`)
	mustParse(t, s, "", "SELECT 4")
	mustParse(t, s, "", "SELECT 5")
	// A statement that fails analysis does not count either.
	wantErr(t, parse(s, "s3", "SELEC"), "42601", `syntax error at or near "SELEC"`)
	if err := s.CloseStatement("s1"); err != nil {
		t.Fatal(err)
	}
	mustParse(t, s, "s3", "SELECT 3")
	wantErr(t, parse(s, "s4", "SELECT 4"), "53400", "too many prepared statements")
}

func TestParseInFailedTx(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "BEGIN")
	mustParse(t, s, "q", "SELECT 1")
	mustParse(t, s, "noRows", "SET application_name = 'x'")
	if _, err := run(s, "SELECT 1/0"); err == nil || s.TxStatus() != 'E' {
		t.Fatalf("SELECT 1/0: %v, status %c", err, s.TxStatus())
	}
	wantErr(t, parse(s, "", "SELECT 1"), "25P02", "current transaction is aborted, commands ignored until end of transaction block")
	wantErr(t, parse(s, "", "SELEC"), "42601", `syntax error at or near "SELEC"`) // parsed before the check
	mustParse(t, s, "r", "ROLLBACK")
	mustParse(t, s, "e", "END")
	// Describe S: parameters are always answered, rows only outside a failed transaction (P8).
	types, _, _, err := s.DescribeStatement(context.Background(), "q")
	wantErr(t, err, "25P02", "current transaction is aborted, commands ignored until end of transaction block")
	if types != nil {
		t.Errorf("parameter types %v with the error, want nil: the check comes before ParameterDescription", types)
	}
	if got := describe(t, s, "noRows"); got.rows {
		t.Errorf("a statement without rows described as %+v", got)
	}
	if s.TxStatus() != 'E' {
		t.Errorf("status %c after the errors, want E", s.TxStatus())
	}
	if _, err := run(s, "ROLLBACK"); err != nil || s.TxStatus() != 'I' {
		t.Errorf("ROLLBACK: %v, status %c", err, s.TxStatus())
	}
	// Prepared statements are session state: the rollback does not drop them.
	if got := describe(t, s, "q"); !got.rows {
		t.Errorf("q after ROLLBACK: %+v", got)
	}
}

// Parse starts the implicit transaction and Sync ends it; an error ends it at once; in a block neither
// does anything to it.
func TestSyncEndsImplicitTx(t *testing.T) {
	s := open(t, nil)
	ctx := context.Background()
	mustParse(t, s, "", "SELECT 1")
	if s.TxStatus() != 'T' {
		t.Errorf("after Parse: status %c, want T", s.TxStatus())
	}
	if err := s.Sync(ctx); err != nil || s.TxStatus() != 'I' {
		t.Errorf("after Sync: %v, status %c, want I", err, s.TxStatus())
	}
	mustParse(t, s, "", "SELECT 1")
	if err := parse(s, "", "SELEC"); err == nil || s.TxStatus() != 'I' {
		t.Errorf("after a failed Parse: %v, status %c, want I", err, s.TxStatus())
	}
	mustRun(t, s, "BEGIN")
	mustParse(t, s, "", "SELECT 1")
	if err := s.Sync(ctx); err != nil || s.TxStatus() != 'T' {
		t.Errorf("Sync in a block: %v, status %c, want T", err, s.TxStatus())
	}
	if err := parse(s, "", "SELEC"); err == nil || s.TxStatus() != 'E' {
		t.Errorf("failed Parse in a block: %v, status %c, want E", err, s.TxStatus())
	}
}

func TestUnnamedReplacedAndDroppedBySimple(t *testing.T) {
	s := open(t, nil)
	ctx := context.Background()
	mustParse(t, s, "", "SELECT 1 AS one")
	mustParse(t, s, "", "SELECT 2 AS two") // replaces it, no 42P05
	if got := describe(t, s, ""); got.cols[0] != "two:23:-1:0" {
		t.Errorf("unnamed statement is %+v", got)
	}
	// A Parse that fails has dropped the old one first (P1).
	if err := parse(s, "", "SELEC"); err == nil {
		t.Fatal("no syntax error")
	}
	_, _, _, err := s.DescribeStatement(ctx, "")
	wantErr(t, err, "26000", "unnamed prepared statement does not exist")
	mustParse(t, s, "", "SELECT 3")
	mustParse(t, s, "named", "SELECT 4")
	mustRun(t, s, "SELECT 5")
	_, _, _, err = s.DescribeStatement(ctx, "")
	wantErr(t, err, "26000", "unnamed prepared statement does not exist")
	if got := describe(t, s, "named"); !got.rows {
		t.Errorf("the named statement is gone: %+v", got)
	}
	if want := int64(len("SELECT 4")) + s.stmts["named"].reserved; s.retain.used != want {
		t.Errorf("budget used %d, want %d: the unnamed statement's reservation is not released", s.retain.used, want)
	}
}

func TestCloseStatement(t *testing.T) {
	s := open(t, nil)
	mustParse(t, s, "a", "SELECT 1")
	mustParse(t, s, "", "SELECT 2")
	for _, name := range []string{"a", "a", "missing", ""} { // a missing one is not an error
		if err := s.CloseStatement(name); err != nil {
			t.Errorf("Close S %q: %v", name, err)
		}
	}
	for _, name := range []string{"a", ""} {
		if _, _, _, err := s.DescribeStatement(context.Background(), name); err == nil {
			t.Errorf("Describe S %q after Close", name)
		}
	}
	if s.retain.used != 0 || len(s.retain.texts) != 0 {
		t.Errorf("budget used %d, %d texts after closing everything", s.retain.used, len(s.retain.texts))
	}
	// R8: a name is checked for UTF-8 before the lookup.
	wantErr(t, s.CloseStatement("\xff"), "22021", `invalid byte sequence for encoding "UTF8": 0xff`)
	_, _, _, err := s.DescribeStatement(context.Background(), "\xff")
	wantErr(t, err, "22021", `invalid byte sequence for encoding "UTF8": 0xff`)
	wantErr(t, s.ClosePortal("\xff"), "22021", `invalid byte sequence for encoding "UTF8": 0xff`)
}

// Parse analyses only (R1): no plan is made or stored, so the statement holds none, and Describe answers
// from what the statement kept.
func TestPreparedHoldsNoPlan(t *testing.T) {
	s := open(t, nil)
	mustParse(t, s, "q", "SELECT $1::int + 1")
	if s.plans.Len() != 0 {
		t.Errorf("the plan cache holds %d plans after Parse, want 0", s.plans.Len())
	}
	s.plans.Trim()
	if got := describe(t, s, "q"); !slices.Equal(got.types, []uint32{23}) || !slices.Equal(got.cols, []string{"?column?:23:-1:0"}) {
		t.Errorf("Describe after Trim = %+v", got)
	}
}

// A plan made for a statement with parameters is under a key with their types, so a simple Query of the
// same text does not find it (R2): there it is 42P02.
func TestSimpleDoesNotHitParsedPlan(t *testing.T) {
	s := open(t, nil)
	const sql = "SELECT $1"
	stmts, err := parser.Parse(sql)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	plan := func(fixed ...uint32) {
		t.Helper()
		err := s.withSnapshot(ctx, func(x *stmtEnv) error {
			_, err := s.plan(ctx, x, stmt{sql, 0, stmts[0].Node}, fixed)
			return err
		})
		if err != nil {
			t.Fatalf("plan %v: %v", fixed, err)
		}
	}
	plan(25)
	plan(25)
	if s.plans.Len() != 1 || s.plans.Hits() != 1 {
		t.Errorf("same types twice: %d plans, %d hits, want 1, 1", s.plans.Len(), s.plans.Hits())
	}
	plan(23)
	if s.plans.Len() != 2 {
		t.Errorf("another type: %d plans, want 2", s.plans.Len())
	}
	_, err = run(s, sql)
	wantErr(t, err, "42P02", "there is no parameter $1")
	if s.plans.Len() != 2 {
		t.Errorf("the failed simple query stored a plan: %d plans", s.plans.Len())
	}
}

func TestRetainBudget(t *testing.T) {
	s := open(t, nil)
	s.retain.limit = 4096
	text := func(i int) string { return fmt.Sprintf("SELECT '%s%d'", strings.Repeat("x", 1000), i) }
	var n int
	for ; ; n++ {
		err := parse(s, fmt.Sprint("s", n), text(n))
		if err != nil {
			wantErr(t, err, "53200", "out of memory")
			break
		}
		if n > 10 {
			t.Fatal("no 53200 after 10 statements of 1 KB in a budget of 4 KB")
		}
	}
	if n < 2 || n > 4 {
		t.Errorf("%d statements fit in 4096 bytes, want 2 to 4", n)
	}
	if _, ok := s.stmts[fmt.Sprint("s", n)]; ok {
		t.Error("the statement that failed with 53200 is stored")
	}
	used := s.retain.used
	// An unnamed statement counts too, and replacing it frees its share first.
	if err := parse(s, "", text(100)); err == nil {
		t.Fatal("an unnamed statement fits in a full budget")
	}
	if s.retain.used != used {
		t.Errorf("budget used %d after a failed Parse, was %d", s.retain.used, used)
	}
	if err := s.CloseStatement("s0"); err != nil {
		t.Fatal(err)
	}
	mustParse(t, s, "", text(101))
	for i := 1; i < n; i++ {
		if err := s.CloseStatement(fmt.Sprint("s", i)); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.CloseStatement(""); err != nil {
		t.Fatal(err)
	}
	if s.retain.used != 0 {
		t.Errorf("budget used %d after closing everything, want 0", s.retain.used)
	}
}

// The budget counts a text once however many statements hold it (R5).
func TestRetainInternsText(t *testing.T) {
	s := open(t, nil)
	text := "SELECT '" + strings.Repeat("x", 1000) + "'"
	mustParse(t, s, "a", text)
	one := s.retain.used
	mustParse(t, s, "b", text)
	extra := s.retain.used - one
	if extra >= 1000 || s.retain.used >= 2*one {
		t.Errorf("a second statement with the same text took %d bytes, the first %d", extra, one)
	}
	if len(s.retain.texts) != 1 {
		t.Errorf("%d texts interned, want 1", len(s.retain.texts))
	}
	if err := s.CloseStatement("a"); err != nil {
		t.Fatal(err)
	}
	if s.retain.used < 1000 || len(s.retain.texts) != 1 {
		t.Errorf("the text went with the first statement: used %d, %d texts", s.retain.used, len(s.retain.texts))
	}
	if err := s.CloseStatement("b"); err != nil {
		t.Fatal(err)
	}
	if s.retain.used != 0 || len(s.retain.texts) != 0 {
		t.Errorf("used %d, %d texts after closing both", s.retain.used, len(s.retain.texts))
	}
}

// Closing the session drops every statement (R14).
func TestSessionCloseDropsStatements(t *testing.T) {
	s := open(t, nil)
	mustParse(t, s, "a", "SELECT 1")
	mustParse(t, s, "b", "SELECT 2")
	mustParse(t, s, "", "SELECT 3")
	if s.retain.used == 0 {
		t.Fatal("nothing reserved")
	}
	s.Close()
	if s.retain.used != 0 || len(s.retain.texts) != 0 || len(s.stmts) != 0 || s.unnamed != nil {
		t.Errorf("after Close: used %d, %d texts, %d statements, unnamed %v", s.retain.used, len(s.retain.texts), len(s.stmts), s.unnamed)
	}
}

// reserve, release, intern and unintern keep one count.
func TestRetained(t *testing.T) {
	r := newRetained(100)
	if !r.reserve(60) || r.reserve(41) || !r.reserve(40) {
		t.Errorf("reserve: used %d of 100", r.used)
	}
	r.release(100)
	a, ok := r.intern("SELECT 1")
	b, ok2 := r.intern(strings.Clone("SELECT 1"))
	if !ok || !ok2 || r.used != 8 || len(r.texts) != 1 {
		t.Fatalf("intern: used %d, %d texts", r.used, len(r.texts))
	}
	if unsafe.StringData(a) != unsafe.StringData(b) {
		t.Error("the second text is not the first one's copy")
	}
	if _, ok := r.intern(strings.Repeat("y", 93)); ok {
		t.Error("a text over the limit was accepted")
	}
	r.unintern(a)
	r.unintern(b)
	if r.used != 0 || len(r.texts) != 0 {
		t.Errorf("used %d, %d texts", r.used, len(r.texts))
	}
}

// A statement is known by the first 63 bytes of its name (prepare.c:376, NAMEDATALEN); the messages show
// the whole name, and the budget does not grow with the name.
func TestStatementNameIsTruncated(t *testing.T) {
	s := open(t, nil)
	prefix := strings.Repeat("p", 63)
	mustParse(t, s, prefix+"a", "SELECT 1")
	wantErr(t, parse(s, prefix+"b", "SELECT 2"), "42P05", `prepared statement "`+prefix+`b" already exists`)
	big := prefix + strings.Repeat("q", 1<<20)
	wantErr(t, parse(s, big, "SELECT 2"), "42P05", `prepared statement "`+big+`" already exists`)
	if got := describe(t, s, prefix+"zzz"); !slices.Equal(got.cols, []string{"?column?:23:-1:0"}) {
		t.Errorf("Describe under another tail: %+v", got)
	}
	for name := range s.stmts {
		if len(name) > 63 {
			t.Errorf("the statement is keyed by %d bytes", len(name))
		}
	}
	// Bind and Execute of a missing statement name the whole of it.
	_, _, _, err := s.DescribeStatement(context.Background(), strings.Repeat("n", 70))
	wantErr(t, err, "26000", `prepared statement "`+strings.Repeat("n", 70)+`" does not exist`)
	if err := s.CloseStatement(prefix + "other"); err != nil {
		t.Fatal(err)
	}
	if len(s.stmts) != 0 || s.retain.used != 0 {
		t.Errorf("%d statements, %d bytes after Close under another tail", len(s.stmts), s.retain.used)
	}
}

// A declared type of 0 or unknown that no parameter of the statement settles is 42P18 for every statement
// that has text, however trivial (postgres.c:728); only an empty query string has no such check.
func TestDeclaredUnknownForUtility(t *testing.T) {
	s := open(t, nil)
	for _, sql := range []string{"SET application_name = 'x'", "SHOW application_name", "BEGIN", "ROLLBACK", "CREATE TABLE ext_d (a integer)"} {
		for _, declared := range [][]uint32{{0}, {705}, {23, 0}} {
			pe := wantErr(t, parse(s, "", sql, declared...), "42P18", fmt.Sprintf("could not determine data type of parameter $%d", len(declared)))
			if pe.Position != 0 {
				t.Errorf("%q %v: position %d", sql, declared, pe.Position)
			}
		}
	}
	mustParse(t, s, "", "SET application_name = 'x'", 23, 25)
	mustParse(t, s, "", "", 0)
	if got := describe(t, s, ""); !slices.Equal(got.types, []uint32{0}) {
		t.Errorf("empty query with a declared 0: %v", got.types)
	}
}

// openShared opens two sessions on one handler.
func openShared(t *testing.T) (*Session, *Session) {
	t.Helper()
	h, err := NewHandler(Config{})
	if err != nil {
		t.Fatalf("NewHandler: %v", err)
	}
	db, _, _ := testdb.OpenCalls(t, Dispatch, exec.AggDispatch)
	sch := sched.New(sched.Config[*sqlitex.Conn]{
		PoolSize:  2,
		OpenRead:  db.OpenReader,
		OpenWrite: func() (*sqlitex.Conn, error) { return db.Writer(), nil },
	})
	t.Cleanup(sch.Close)
	h.SetScheduler(sch)
	h.SetCaches(catalog.NewCache(2<<20), rewrite.NewCache(4<<20))
	var out [2]*Session
	for i := range out {
		sess, err := h.Open(context.Background(), wire.Startup{User: "postgres", Database: "postgres"})
		if err != nil {
			t.Fatalf("Open: %v", err)
		}
		t.Cleanup(sess.Close)
		out[i] = sess.(*Session)
	}
	return out[0], out[1]
}

// Sessions of one handler share the budget and the interned texts; closing one releases only its own share.
func TestRetainSharedBetweenSessions(t *testing.T) {
	a, b := openShared(t)
	if a.retain != b.retain {
		t.Fatal("the sessions have different budgets")
	}
	text := "SELECT '" + strings.Repeat("x", 1000) + "'"
	mustParse(t, a, "s", text)
	one := a.retain.used
	mustParse(t, b, "s", text) // another session: the same name is no conflict
	if extra := b.retain.used - one; extra >= 1000 || len(a.retain.texts) != 1 {
		t.Errorf("the second session's statement took %d bytes, %d texts interned", extra, len(a.retain.texts))
	}
	a.retain.limit = b.retain.used + 100 // a third statement of another text does not fit
	wantErr(t, parse(a, "t", "SELECT '"+strings.Repeat("y", 1000)+"'"), "53200", "out of memory")
	a.Close()
	if len(b.retain.texts) != 1 || b.retain.used < 1000 {
		t.Errorf("closing a took b's text: used %d, %d texts", b.retain.used, len(b.retain.texts))
	}
	if got := describe(t, b, "s"); !got.rows {
		t.Errorf("b's statement after a closed: %+v", got)
	}
	b.Close()
	if b.retain.used != 0 || len(b.retain.texts) != 0 {
		t.Errorf("used %d, %d texts after both closed", b.retain.used, len(b.retain.texts))
	}
}

func TestRetainBudgetSize(t *testing.T) {
	for _, c := range []struct {
		maxMessage string
		want       int64
	}{{"", 16 << 20}, {"4MB", 16 << 20}, {"8MB", 16 << 20}, {"20MB", 40 << 20}} {
		cfg := Config{}
		if c.maxMessage != "" {
			cfg.Settings = map[string]string{"pqlite.max_message_size": c.maxMessage}
		}
		h, err := NewHandler(cfg)
		if err != nil {
			t.Fatal(err)
		}
		if h.retain.limit != c.want {
			t.Errorf("max_message_size %q: budget %d, want %d", c.maxMessage, h.retain.limit, c.want)
		}
	}
}

// TestPreparedPlanCacheBound: 128 sessions of one handler hold 10,000 distinct named statements between
// them. The plans they use stay inside the cache's 4 MB, a statement whose plan was evicted still answers,
// and one session's 257th named statement is refused.
func TestPreparedPlanCacheBound(t *testing.T) {
	const sessions, statements = 128, 10000
	h, err := NewHandler(Config{})
	if err != nil {
		t.Fatalf("NewHandler: %v", err)
	}
	db, _, _ := testdb.OpenCalls(t, Dispatch, exec.AggDispatch)
	sch := sched.New(sched.Config[*sqlitex.Conn]{
		PoolSize:  2,
		OpenRead:  db.OpenReader,
		OpenWrite: func() (*sqlitex.Conn, error) { return db.Writer(), nil },
	})
	t.Cleanup(sch.Close)
	h.SetScheduler(sch)
	h.SetCaches(catalog.NewCache(2<<20), rewrite.NewCache(4<<20))
	sess := make([]*Session, sessions)
	for i := range sess {
		o, err := h.Open(context.Background(), wire.Startup{User: "postgres", Database: "postgres"})
		if err != nil {
			t.Fatalf("Open %d: %v", i, err)
		}
		t.Cleanup(o.Close)
		sess[i] = o.(*Session)
	}
	plans := sess[0].plans
	maxBytes := 0
	check := func(n int) {
		t.Helper()
		s := sess[n%sessions]
		name := fmt.Sprint("s", n)
		mustBind(t, s, "", name, "1000000")
		rows, _ := rowsAndTag(t, mustExec(t, s, ""))
		if want := fmt.Sprint(n + 1000000); !slices.Equal(rows, []string{want}) {
			t.Fatalf("statement %s returned %q, want %s", name, rows, want)
		}
		maxBytes = max(maxBytes, plans.Bytes())
	}
	for n := range statements {
		mustParse(t, sess[n%sessions], fmt.Sprint("s", n), fmt.Sprintf("SELECT %d + $1", n))
		check(n)
	}
	cached := plans.Len()
	t.Logf("after %d statements: %d plans cached, %d bytes, at most %d bytes during the run", statements, cached, plans.Bytes(), maxBytes)
	if cached >= statements {
		t.Errorf("%d plans cached for %d statements: nothing was evicted", cached, statements)
	}
	// Every statement still answers, whether its plan is cached or rebuilt.
	for n := range statements {
		check(n)
	}
	if maxBytes > 4<<20 {
		t.Errorf("the plan cache reached %d bytes, want at most %d", maxBytes, 4<<20)
	}

	// Session 0 holds 79 statements; the 257th named statement is the first one refused.
	s := sess[0]
	for n := statements; n < statements+256-79; n++ {
		mustParse(t, s, fmt.Sprint("s", n), fmt.Sprintf("SELECT %d + $1", n))
	}
	wantErr(t, parse(s, "last", "SELECT 0 + $1"), "53400", "too many prepared statements")
}

// The error that the connection sends for a message that it could not decode aborts the transaction block, as any
// ERROR does in PostgreSQL.
func TestFailAbortsTransactionBlock(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "BEGIN")
	mustRun(t, s, "SELECT 1")
	s.Fail(pgerr.New("08P01", "invalid string in message"))
	if s.TxStatus() != 'E' {
		t.Fatalf("status %c after the error, want E", s.TxStatus())
	}
	_, err := run(s, "SELECT 1")
	wantErr(t, err, "25P02", "current transaction is aborted, commands ignored until end of transaction block")
	mustRun(t, s, "ROLLBACK")
	s.Fail(pgerr.New("08P01", "invalid string in message"))
	if s.TxStatus() != 'I' {
		t.Fatalf("status %c outside a block, want I", s.TxStatus())
	}
}
