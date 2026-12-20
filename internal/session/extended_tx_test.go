package session

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/rewrite"
)

const errFailedTxMsg = "current transaction is aborted, commands ignored until end of transaction block"

// A group of Executes up to Sync is one implicit transaction: an error undoes all of it, and without one the rows
// are visible to another session only after Sync. The values of the Binds differ, so that a Bind that kept the
// buffer of the message would show.
func TestPipelineImplicitTx(t *testing.T) {
	a, b := openTwo(t)
	mustRun(t, a, "CREATE TABLE ext_pi_t (a integer PRIMARY KEY, b text)")
	mustParse(t, a, "ins", "INSERT INTO ext_pi_t VALUES ($1, $2)")
	mustParse(t, a, "dup", "INSERT INTO ext_pi_t VALUES (1, 'dup')")
	rows := func() string { return strings.Join(rowsOf(t, b, "SELECT a, b FROM ext_pi_t ORDER BY a"), ";") }

	mustBind(t, a, "", "ins", "1", "one")
	mustExec(t, a, "")
	mustBind(t, a, "", "ins", "2", "two")
	mustExec(t, a, "")
	mustBind(t, a, "", "dup")
	_, err := execPortal(a, "")
	if pe := errOf(t, err); pe.Code != "23505" {
		t.Fatalf("third statement: %s %q", pe.Code, pe.Message)
	}
	if a.TxStatus() != 'I' {
		t.Errorf("status %c after the error, want I", a.TxStatus())
	}
	mustSync(t, a)
	if got := rows(); got != "" {
		t.Errorf("rows after the failed group: %q", got)
	}

	mustBind(t, a, "", "ins", "1", "one")
	mustExec(t, a, "")
	mustBind(t, a, "", "ins", "2", "two")
	mustExec(t, a, "")
	if a.TxStatus() != 'T' || a.write == nil {
		t.Errorf("before Sync: status %c, writer held %v, want T and true", a.TxStatus(), a.write != nil)
	}
	if got := rows(); got != "" {
		t.Errorf("another session sees %q before Sync", got)
	}
	mustSync(t, a)
	if got := rows(); got != "1|one;2|two" {
		t.Errorf("rows after Sync: %q", got)
	}
	if a.TxStatus() != 'I' || a.write != nil {
		t.Errorf("after Sync: status %c, writer held %v", a.TxStatus(), a.write != nil)
	}
}

// After an Execute has completed, the statements of the group run as in a transaction block (D16): VACUUM is
// refused, SET LOCAL does not warn. Sync starts the next group afresh.
func TestPipelineBlockOnlyStatements(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE ext_ps_t (a integer PRIMARY KEY)")
	mustParse(t, s, "sel", "SELECT 1")
	mustParse(t, s, "vac", "VACUUM ext_ps_t")
	mustParse(t, s, "loc", "SET LOCAL application_name = 'x'")
	execOne := func(stmt string) (*capture, error) {
		mustBind(t, s, "", stmt)
		return execPortal(s, "")
	}
	for _, first := range []string{"sel", "loc"} {
		if _, err := execOne(first); err != nil {
			t.Fatalf("%s: %v", first, err)
		}
		if !s.piped {
			t.Errorf("after the first Execute (%s) the group is not marked as pipelined", first)
		}
		_, err := execOne("vac")
		wantErr(t, err, "25001", "VACUUM cannot run inside a transaction block")
		if s.piped || s.TxStatus() != 'I' {
			t.Errorf("after the error: piped %v, status %c", s.piped, s.TxStatus())
		}
	}
	// SET LOCAL as the second statement: the implicit block has no warning to give.
	mustExec2 := func(stmt string) *capture {
		mustBind(t, s, "", stmt)
		return mustExec(t, s, "")
	}
	mustExec2("sel")
	if c := mustExec2("loc"); len(c.notices) != 0 {
		t.Errorf("SET LOCAL as the second statement warned: %v", c.notices)
	}
	mustSync(t, s)
	if s.piped {
		t.Error("Sync left the group marked as pipelined")
	}
	if c := mustExec2("loc"); len(c.notices) != 1 {
		t.Errorf("SET LOCAL as the first statement of the next group: %d notices, want 1", len(c.notices))
	}
	mustSync(t, s)
	if _, err := execOne("vac"); err != nil {
		t.Errorf("VACUUM as the first statement of the next group: %v", err)
	}
	mustSync(t, s)
}

// A transaction ends its portals, whichever way it ends: Sync of an implicit transaction, COMMIT and ROLLBACK, and
// COMMIT and ROLLBACK as the statement that a portal runs.
func TestPortalsDroppedAtCommit(t *testing.T) {
	s := open(t, nil)
	mustParse(t, s, "st", "SELECT $1::text")
	mustParse(t, s, "commit", "COMMIT")
	mustParse(t, s, "rollback", "ROLLBACK")
	base := s.retain.used
	refs := s.stmts["st"].refs
	gone := func(names ...string) {
		t.Helper()
		for _, n := range names {
			_, err := execPortal(s, n)
			wantErr(t, err, "34000", `portal "`+n+`" does not exist`)
		}
		if s.retain.used != base || s.stmts["st"].refs != refs || len(s.portals) != 0 || s.unnamedPortal != nil {
			t.Errorf("after the end: budget used %d (was %d), %d references (was %d), %d portals, unnamed %v",
				s.retain.used, base, s.stmts["st"].refs, refs, len(s.portals), s.unnamedPortal)
		}
	}
	for _, end := range []string{"commit", "rollback"} {
		mustRun(t, s, "BEGIN")
		mustBind(t, s, "a", "st", "1")
		mustBind(t, s, "b", "st", strings.Repeat("x", 100))
		mustBind(t, s, "", "st", "2")
		mustBind(t, s, "end", end)
		mustSync(t, s) // the block stays
		if s.TxStatus() != 'T' || len(s.portals) != 3 {
			t.Fatalf("%s: status %c, %d portals after Sync in a block", end, s.TxStatus(), len(s.portals))
		}
		if tag := rowsAndTagOf(t, mustExec(t, s, "end")); strings.ToUpper(end) != tag {
			t.Errorf("tag %q, want %s", tag, strings.ToUpper(end))
		}
		if s.TxStatus() != 'I' {
			t.Errorf("%s: status %c, want I", end, s.TxStatus())
		}
		gone("a", "b", "", "end")
		mustSync(t, s)
	}
	// Outside a block Sync ends them.
	mustBind(t, s, "a", "st", "1")
	mustExec(t, s, "a")
	mustBind(t, s, "b", "st", "1")
	mustSync(t, s)
	gone("a", "b")
}

// rowsAndTagOf is the command tag of the only statement that c holds.
func rowsAndTagOf(t *testing.T, c *capture) string {
	t.Helper()
	_, tag := rowsAndTag(t, c)
	return tag
}

// Between an error in a block and the ROLLBACK the portals exist, but hold nothing, and only COMMIT and ROLLBACK run
// (P6, P8, P10).
func TestPortalInFailedTx(t *testing.T) {
	s := open(t, nil)
	ctx := context.Background()
	mustParse(t, s, "sel", "SELECT $1::text")
	mustParse(t, s, "set", "SET application_name = 'x'")
	mustParse(t, s, "rollback", "ROLLBACK")
	base := s.retain.used
	mustRun(t, s, "BEGIN")
	mustBind(t, s, "p", "sel", strings.Repeat("x", 1000))
	mustBind(t, s, "norows", "set")
	if s.retain.used < base+1000 {
		t.Fatalf("budget used %d with a value of 1000 bytes, was %d", s.retain.used, base)
	}
	if _, err := run(s, "SELECT 1/0"); err == nil || s.TxStatus() != 'E' {
		t.Fatalf("SELECT 1/0: %v, status %c", err, s.TxStatus())
	}
	if s.retain.used != base || len(s.portals) != 2 {
		t.Errorf("after the error: budget used %d (was %d), %d named portals: the values go, the names stay", s.retain.used, base, len(s.portals))
	}
	_, err := execPortal(s, "p")
	wantErr(t, err, "25P02", errFailedTxMsg)
	_, _, err = s.DescribePortal(ctx, "p")
	wantErr(t, err, "25P02", errFailedTxMsg)
	_, err = execPortal(s, "norows")
	wantErr(t, err, "25P02", errFailedTxMsg)
	if cols, rows, err := s.DescribePortal(ctx, "norows"); err != nil || rows || len(cols) != 0 {
		t.Errorf("Describe P of a portal without rows: %v, %v, %v", cols, rows, err)
	}
	wantErr(t, bindTo(s, "", "sel", "1"), "25P02", errFailedTxMsg)
	if err := s.ClosePortal("p"); err != nil {
		t.Errorf("Close P in a failed transaction: %v", err)
	}
	_, err = execPortal(s, "p")
	wantErr(t, err, "34000", `portal "p" does not exist`)
	if s.TxStatus() != 'E' {
		t.Errorf("status %c after the refusals, want E", s.TxStatus())
	}
	// ROLLBACK binds and runs, and takes the rest of the portals with it.
	mustBind(t, s, "end", "rollback")
	if tag := rowsAndTagOf(t, mustExec(t, s, "end")); tag != "ROLLBACK" || s.TxStatus() != 'I' {
		t.Errorf("ROLLBACK: tag %q, status %c", tag, s.TxStatus())
	}
	_, err = execPortal(s, "norows")
	wantErr(t, err, "34000", `portal "norows" does not exist`)
	if s.retain.used != base || len(s.portals) != 0 {
		t.Errorf("after ROLLBACK: budget used %d (was %d), %d portals", s.retain.used, base, len(s.portals))
	}
	mustSync(t, s)
}

// A failed transaction binds COMMIT and ROLLBACK, and runs them; Parse of them is accepted (P1) and so is
// Execute of a bound one (P6). The statement carries the flag from Parse.
func TestTransactionStatementsExtended(t *testing.T) {
	s := open(t, nil)
	mustParse(t, s, "b", "BEGIN")
	mustParse(t, s, "c", "COMMIT")
	mustParse(t, s, "e", "END")
	mustParse(t, s, "r", "ROLLBACK")
	mustParse(t, s, "q", "SELECT 1")
	for name, want := range map[string]bool{"b": false, "c": true, "e": true, "r": true, "q": false} {
		if s.stmts[name].exit != want {
			t.Errorf("statement %s: exit %v, want %v", name, s.stmts[name].exit, want)
		}
	}
	mustSync(t, s)
	exec := func(stmt string) (string, []string) {
		t.Helper()
		mustBind(t, s, "", stmt)
		c := mustExec(t, s, "")
		var warns []string
		for _, n := range c.notices {
			warns = append(warns, n.Code)
		}
		return rowsAndTagOf(t, c), warns
	}
	if tag, warns := exec("b"); tag != "BEGIN" || s.TxStatus() != 'T' || len(warns) != 0 {
		t.Errorf("BEGIN: %q, status %c, warnings %v", tag, s.TxStatus(), warns)
	}
	mustSync(t, s)
	if s.TxStatus() != 'T' {
		t.Errorf("Sync ended the block: status %c", s.TxStatus())
	}
	if _, warns := exec("b"); !slices.Equal(warns, []string{"25001"}) {
		t.Errorf("BEGIN in a block: warnings %v", warns)
	}
	mustRun(t, s, "CREATE TABLE ext_ts_t (a integer)")
	mustRun(t, s, "INSERT INTO ext_ts_t VALUES (1)")
	if tag, _ := exec("c"); tag != "COMMIT" || s.TxStatus() != 'I' {
		t.Errorf("COMMIT: %q, status %c", tag, s.TxStatus())
	}
	if got := rowsOf(t, s, "SELECT count(*) FROM ext_ts_t"); got[0] != "1" {
		t.Errorf("the COMMIT did not commit: %v", got)
	}
	mustSync(t, s)
	// COMMIT of a failed transaction rolls back and says so.
	mustRun(t, s, "BEGIN")
	mustRun(t, s, "INSERT INTO ext_ts_t VALUES (2)")
	if _, err := run(s, "SELECT 1/0"); err == nil {
		t.Fatal("SELECT 1/0 succeeded")
	}
	mustBind(t, s, "end", "c") // bound in the failed transaction
	if tag := rowsAndTagOf(t, mustExec(t, s, "end")); tag != "ROLLBACK" || s.TxStatus() != 'I' {
		t.Errorf("COMMIT of a failed transaction: tag %q, status %c, want ROLLBACK and I", tag, s.TxStatus())
	}
	if got := rowsOf(t, s, "SELECT count(*) FROM ext_ts_t"); got[0] != "1" {
		t.Errorf("the failed transaction committed: %v", got)
	}
	// Outside a block they warn and end the implicit transaction.
	for _, stmt := range []string{"c", "r"} {
		if _, warns := exec(stmt); !slices.Equal(warns, []string{"25P01"}) || s.TxStatus() != 'I' {
			t.Errorf("%s outside a block: warnings %v, status %c", stmt, warns, s.TxStatus())
		}
		mustSync(t, s)
	}
	// BEGIN in a pipeline turns the group into a block: Sync keeps it, ROLLBACK undoes its work.
	mustParse(t, s, "ins", "INSERT INTO ext_ts_t VALUES ($1)")
	exec("b")
	mustBind(t, s, "", "ins", "3")
	mustExec(t, s, "")
	mustSync(t, s)
	if s.TxStatus() != 'T' {
		t.Fatalf("status %c after BEGIN and an INSERT in one group, want T", s.TxStatus())
	}
	exec("r")
	if got := rowsOf(t, s, "SELECT count(*) FROM ext_ts_t"); got[0] != "1" {
		t.Errorf("ROLLBACK left the row of the block: %v", got)
	}
}

// DDL and DML change the result of a statement that was prepared before (D14, R4). A Bind or a Describe S that
// follows the change gives 0A000, or the error of the analysis; a statement whose result is the same goes on.
func TestCachedPlanResultChange(t *testing.T) {
	a, b := openTwo(t)
	ctx := context.Background()
	mustRun(t, a, "CREATE TABLE ext_rc_t (a integer PRIMARY KEY, b text, c integer)")
	mustRun(t, a, "INSERT INTO ext_rc_t VALUES (1, 'one', 10)")
	mustParse(t, a, "star", "SELECT * FROM ext_rc_t")
	mustParse(t, a, "ab", "SELECT a, b FROM ext_rc_t WHERE a > $1")
	mustParse(t, a, "ins", "INSERT INTO ext_rc_t (a, b) VALUES ($1, $2)")
	mustParse(t, a, "bye", "SELECT a, c FROM ext_rc_t")
	mustSync(t, a)
	before := a.cat.HighWater()
	if got := a.stmts["ab"].checked; got != before {
		t.Errorf("checked %d after Parse, want the high-water mark %d: the first Bind would analyse again", got, before)
	}
	const changed = "cached plan must not change result type"

	mustRun(t, b, "ALTER TABLE ext_rc_t ADD COLUMN d integer")
	if a.cat.HighWater() == before {
		t.Fatal("DDL by another session did not move the high-water mark")
	}
	// Bind: the star statement has a column more; the statements that do not name it are the same.
	wantErr(t, bindTo(a, "", "star"), "0A000", changed)
	wantErr(t, bindTo(a, "", "star"), "0A000", changed) // and again: the statement stays invalid
	if types, cols, rows, err := a.DescribeStatement(ctx, "star"); err == nil || types == nil || cols != nil || rows {
		t.Errorf("Describe S of star: %v, %v, %v, %v", types, cols, rows, err)
	} else {
		wantErr(t, err, "0A000", changed)
	}
	mustBind(t, a, "", "ab", "0")
	mustBind(t, a, "", "ins", "2", "two")
	if got := describe(t, a, "ab"); len(got.cols) != 2 || !got.rows {
		t.Errorf("Describe S of ab: %+v", got)
	}
	if want := a.cat.HighWater(); a.stmts["ab"].checked != want {
		t.Errorf("checked %d after a Bind that revalidated, want %d", a.stmts["ab"].checked, want)
	}
	// Execute: nothing changed for ab, and the INSERT runs against the new table.
	if rows, tag := rowsAndTag(t, mustExec(t, a, "")); len(rows) != 0 || tag != "INSERT 0 1" {
		t.Errorf("INSERT: %q, %q", rows, tag)
	}
	mustBind(t, a, "", "ab", "0")
	if rows, tag := rowsAndTag(t, mustExec(t, a, "")); !slices.Equal(rows, []string{"1|one", "2|two"}) || tag != "SELECT 2" {
		t.Errorf("ab: %q, %q", rows, tag)
	}
	mustSync(t, a)

	// A portal that was bound before the change is refused at Execute, which compares the columns again.
	mustParse(t, a, "ab2", "SELECT a, b FROM ext_rc_t WHERE a > $1")
	mustBind(t, a, "late", "ab2", "0")
	mustSync(t, a) // outside a block: gone
	mustRun(t, a, "BEGIN")
	mustBind(t, a, "late", "ab2", "0")
	mustRun(t, b, "ALTER TABLE ext_rc_t ALTER COLUMN b TYPE varchar(10)")
	_, err := execPortal(a, "late")
	wantErr(t, err, "0A000", changed)
	mustRun(t, a, "ROLLBACK")

	// The analysis error is the error: a dropped column.
	mustRun(t, b, "ALTER TABLE ext_rc_t DROP COLUMN c")
	wantErr(t, bindTo(a, "", "bye"), "42703", `column "c" does not exist`)
	// A new Parse sees the table as it is.
	if err := a.CloseStatement("star"); err != nil {
		t.Fatal(err)
	}
	mustParse(t, a, "star", "SELECT * FROM ext_rc_t")
	if got := describe(t, a, "star"); len(got.cols) != 3 {
		t.Errorf("star after Parse again: %v", got.cols)
	}
	mustBind(t, a, "", "star")
	mustExec(t, a, "")
	mustSync(t, a)
}

// checkResult compares what equalRowTypes does: count, name, type, type modifier and collation. The table
// origin of a column is not part of it.
func TestCheckResult(t *testing.T) {
	col := rewrite.Column{Name: "a", Type: 25, TypMod: -1, Coll: 100, TypLen: -1, TableOID: 5, AttNum: 1}
	p := &prepared{cols: []rewrite.Column{col}}
	other := func(f func(*rewrite.Column)) []rewrite.Column { c := col; f(&c); return []rewrite.Column{c} }
	for _, c := range []struct {
		name string
		cols []rewrite.Column
		same bool
	}{
		{"same", []rewrite.Column{col}, true},
		{"another table", other(func(c *rewrite.Column) { c.TableOID, c.AttNum, c.TypLen = 9, 3, 4 }), true},
		{"no columns", nil, false},
		{"one more", []rewrite.Column{col, col}, false},
		{"name", other(func(c *rewrite.Column) { c.Name = "b" }), false},
		{"type", other(func(c *rewrite.Column) { c.Type = 23 }), false},
		{"typmod", other(func(c *rewrite.Column) { c.TypMod = 14 }), false},
		{"collation", other(func(c *rewrite.Column) { c.Coll = 950 }), false},
	} {
		err := checkResult(p, c.cols)
		if (err == nil) != c.same {
			t.Errorf("%s: %v, want same %v", c.name, err, c.same)
		}
		if err != nil {
			wantErr(t, err, "0A000", "cached plan must not change result type")
		}
	}
	if err := checkResult(&prepared{}, nil); err != nil {
		t.Errorf("no columns on both sides: %v", err)
	}
}

// SHOW runs through Execute: the columns that Describe sent, the rows, and the tag SHOW.
func TestShowExtended(t *testing.T) {
	s := open(t, map[string]string{"application_name": "ext_show"})
	ctx := context.Background()
	mustParse(t, s, "one", "SHOW application_name")
	mustParse(t, s, "all", "SHOW ALL")
	mustBind(t, s, "p", "one")
	cols, rows, err := s.DescribePortal(ctx, "p")
	if err != nil || !rows || len(cols) != 1 || string(cols[0].Name) != "application_name" || cols[0].DataTypeOID != 25 {
		t.Errorf("Describe P: %v, %v, %v", cols, rows, err)
	}
	if got, tag := rowsAndTag(t, mustExec(t, s, "p")); !slices.Equal(got, []string{"ext_show"}) || tag != "SHOW" {
		t.Errorf("SHOW application_name: %q, %q", got, tag)
	}
	mustBind(t, s, "", "all")
	rowsAll, tag := rowsAndTag(t, mustExec(t, s, ""))
	if want := rowsOf(t, s, "SHOW ALL"); len(rowsAll) < 10 || tag != "SHOW" || !slices.Equal(rowsAll, want) {
		t.Errorf("SHOW ALL: %d rows, tag %q, want the %d rows of the simple query", len(rowsAll), tag, len(want))
	}
	// The setting is read when Execute runs, not when Parse ran.
	mustRun(t, s, "SET application_name = 'later'")
	mustBind(t, s, "", "one")
	if got, _ := rowsAndTag(t, mustExec(t, s, "")); !slices.Equal(got, []string{"later"}) {
		t.Errorf("SHOW after SET: %q", got)
	}
	// A failed transaction refuses it, as it does any statement with rows.
	mustRun(t, s, "BEGIN")
	mustBind(t, s, "q", "one")
	if _, err := run(s, "SELECT 1/0"); err == nil {
		t.Fatal("SELECT 1/0 succeeded")
	}
	_, err = execPortal(s, "q")
	wantErr(t, err, "25P02", errFailedTxMsg)
	mustRun(t, s, "ROLLBACK")
	wantErr(t, parse(s, "", "SHOW ext_no_such_setting"), "42704", `unrecognized configuration parameter "ext_no_such_setting"`)
}

// DDL, SET and RESET run through Execute in the transaction of the group: an implicit one commits at Sync, a
// block's with the block; an error ends the group.
func TestDDLExtended(t *testing.T) {
	a, b := openTwo(t)
	has := func(s *Session, name string) bool {
		return len(rowsOf(t, s, "SELECT relname FROM pg_class WHERE relname = '"+name+"'")) == 1
	}
	exec := func(s *Session, sql string) (string, error) {
		if err := parse(s, "", sql); err != nil {
			return "", err
		}
		mustBind(t, s, "", "")
		c, err := execPortal(s, "")
		if err != nil {
			return "", err
		}
		return rowsAndTagOf(t, c), nil
	}
	if tag, err := exec(a, "CREATE TABLE ext_ddl_t (a integer PRIMARY KEY, b text)"); err != nil || tag != "CREATE TABLE" {
		t.Fatalf("CREATE TABLE: %q, %v", tag, err)
	}
	if has(b, "ext_ddl_t") { // a simple query of a would end the group
		t.Error("another session sees the table before Sync")
	}
	mustSync(t, a)
	if !has(b, "ext_ddl_t") {
		t.Error("Sync did not commit the table")
	}
	// Two statements of a group, the second a DDL: both in one transaction.
	mustParse(t, a, "ins", "INSERT INTO ext_ddl_t VALUES ($1, $2)")
	mustBind(t, a, "", "ins", "1", "one")
	mustExec(t, a, "")
	if tag, err := exec(a, "CREATE INDEX ext_ddl_x ON ext_ddl_t (b)"); err != nil || tag != "CREATE INDEX" {
		t.Fatalf("CREATE INDEX: %q, %v", tag, err)
	}
	if _, err := exec(a, "CREATE TABLE ext_ddl_t (a integer)"); err == nil {
		t.Fatal("CREATE TABLE of an existing table succeeded")
	} else {
		wantErr(t, err, "42P07", `relation "ext_ddl_t" already exists`)
	}
	if rows := rowsOf(t, b, "SELECT a FROM ext_ddl_t"); len(rows) != 0 || has(b, "ext_ddl_x") {
		t.Errorf("the failed group left the row %v or the index", rows)
	}
	mustSync(t, a)
	if has(a, "ext_ddl_x") {
		t.Error("the index of the failed group exists")
	}
	// SET and RESET, and SET LOCAL's warning outside a block.
	if tag, err := exec(a, "SET application_name = 'ext_ddl'"); err != nil || tag != "SET" || show(t, a, "application_name") != "ext_ddl" {
		t.Errorf("SET: %q, %v", tag, err)
	}
	if tag, err := exec(a, "RESET application_name"); err != nil || tag != "RESET" || show(t, a, "application_name") != "" {
		t.Errorf("RESET: %q, %v", tag, err)
	}
	mustSync(t, a)
	// In a block the DDL waits for COMMIT, and an error fails the block.
	mustRun(t, a, "BEGIN")
	if _, err := exec(a, "DROP TABLE ext_ddl_t"); err != nil {
		t.Fatal(err)
	}
	mustSync(t, a)
	if !has(b, "ext_ddl_t") || has(a, "ext_ddl_t") {
		t.Errorf("in a block: other %v, own %v, want true and false", has(b, "ext_ddl_t"), has(a, "ext_ddl_t"))
	}
	if _, err := exec(a, "DROP TABLE ext_ddl_nope"); err == nil || a.TxStatus() != 'E' {
		t.Fatalf("DROP of a missing table in a block: %v, status %c", err, a.TxStatus())
	}
	_, err := exec(a, "CREATE TABLE ext_ddl_u (a integer)")
	wantErr(t, err, "25P02", errFailedTxMsg) // refused by Parse
	mustRun(t, a, "ROLLBACK")
	if !has(a, "ext_ddl_t") || has(a, "ext_ddl_u") {
		t.Error("ROLLBACK did not undo the block")
	}
	// A portal of a utility statement cannot run twice (P7).
	mustRun(t, a, "BEGIN")
	mustParse(t, a, "", "SET application_name = 'x'")
	mustBind(t, a, "u", "")
	mustExec(t, a, "u")
	_, err = execPortal(a, "u")
	wantErr(t, err, "55000", `portal "u" cannot be run`)
	mustRun(t, a, "ROLLBACK")
	if _, err := exec(a, "DROP TABLE ext_ddl_t"); err != nil {
		t.Fatal(err)
	}
	mustSync(t, a)
}

// Execute compares the columns that analysis described with the columns of the plan's statement as the rewriter
// gives them, not with those of the folded plan: folding CASE and COALESCE may change a type modifier, which must
// not make a statement fail on every Execute (plancache.c:856).
func TestExecuteFoldedColumns(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE ext_fc_t (c varchar(5))")
	mustRun(t, s, "INSERT INTO ext_fc_t VALUES ('abc')")
	for i, sql := range []string{
		"SELECT CASE WHEN true THEN 'abc'::varchar(5) ELSE 'x' END",
		"SELECT COALESCE(NULL, c) FROM ext_fc_t",
		"SELECT CASE WHEN 1 = 1 THEN c ELSE NULL END FROM ext_fc_t",
	} {
		mustParse(t, s, "fc", sql)
		for run := 1; run <= 2; run++ { // the second Execute finds the plan in the cache
			mustBind(t, s, "", "fc")
			if rows, tag := rowsAndTag(t, mustExec(t, s, "")); !slices.Equal(rows, []string{"abc"}) || tag != "SELECT 1" {
				t.Errorf("statement %d, Execute %d: %q, %q", i, run, rows, tag)
			}
			mustSync(t, s)
		}
		if err := s.CloseStatement("fc"); err != nil {
			t.Fatal(err)
		}
	}
}

// AtAbort_Portals marks every portal of the failed transaction failed, and a failed portal cannot run, not even
// COMMIT or ROLLBACK that the transaction would accept (portalmem.c:398): status stays E.
func TestFailedPortalCannotRun(t *testing.T) {
	s := open(t, nil)
	mustParse(t, s, "commit", "COMMIT")
	mustRun(t, s, "BEGIN")
	mustBind(t, s, "c", "commit")
	if _, err := run(s, "SELECT 1/0"); err == nil {
		t.Fatal("SELECT 1/0 succeeded")
	}
	_, err := execPortal(s, "c")
	wantErr(t, err, "55000", `portal "c" cannot be run`)
	if s.TxStatus() != 'E' {
		t.Errorf("status %c, want E", s.TxStatus())
	}
	// A portal bound after the error runs.
	mustBind(t, s, "d", "commit")
	if tag := rowsAndTagOf(t, mustExec(t, s, "d")); tag != "ROLLBACK" || s.TxStatus() != 'I' {
		t.Errorf("COMMIT bound in the failed transaction: %q, status %c", tag, s.TxStatus())
	}
}

// Describe S revalidates only a statement that returns rows (plancache.c:1776): one without rows describes
// itself, and the error comes at Bind.
func TestDescribeWithoutRowsDoesNotRevalidate(t *testing.T) {
	a, b := openTwo(t)
	mustRun(t, a, "CREATE TABLE ext_dn_t (a integer)")
	mustParse(t, a, "ins", "INSERT INTO ext_dn_t VALUES ($1)")
	mustSync(t, a)
	mustRun(t, b, "DROP TABLE ext_dn_t")
	if got := describe(t, a, "ins"); got.rows || len(got.types) != 1 || len(got.cols) != 0 {
		t.Errorf("Describe S of the INSERT: %+v", got)
	}
	wantErr(t, bindTo(a, "", "ins", "1"), "42P01", `relation "ext_dn_t" does not exist`)
}

// Bind revalidates before it counts the result formats (postgres.c:2010).
func TestBindRevalidatesBeforeFormatCount(t *testing.T) {
	a, b := openTwo(t)
	mustRun(t, a, "CREATE TABLE ext_rf_t (a integer)")
	mustParse(t, a, "star", "SELECT * FROM ext_rf_t")
	mustSync(t, a)
	mustRun(t, b, "ALTER TABLE ext_rf_t ADD COLUMN b integer")
	wantErr(t, a.Bind(context.Background(), "", "star", nil, nil, []int16{0, 0, 0}), "0A000", "cached plan must not change result type")
}

// The check of Bind is a high-water mark: a transaction that has changed the catalog but not committed raised it before
// Parse, and a statement analysed while it is open is checked again, so a Bind after its COMMIT gives the error, and
// Execute, which compares the columns of the plan, is the backstop. A rolled-back change leaves the mark up, which the
// next Parse settles at once.
func TestRevalidateMarkAndExecuteBackstop(t *testing.T) {
	a, b := openTwo(t)
	mustRun(t, a, "CREATE TABLE ext_hw_t (a integer)")
	mustRun(t, b, "BEGIN")
	mustRun(t, b, "ALTER TABLE ext_hw_t ADD COLUMN b integer")
	mustParse(t, a, "star", "SELECT * FROM ext_hw_t")
	if got := describe(t, a, "star"); len(got.cols) != 1 {
		t.Fatalf("Parse saw %v while the change was uncommitted", got.cols)
	}
	mustRun(t, b, "COMMIT")
	wantErr(t, bindTo(a, "p", "star"), "0A000", "cached plan must not change result type")

	mustRun(t, b, "BEGIN")
	mustRun(t, b, "ALTER TABLE ext_hw_t ADD COLUMN c integer")
	mustRun(t, b, "ROLLBACK")
	mustParse(t, a, "again", "SELECT * FROM ext_hw_t")
	if a.stmts["again"].checked != a.cat.HighWater() {
		t.Errorf("checked %d after Parse, want the mark %d: a rolled-back change must not make every Bind analyse again", a.stmts["again"].checked, a.cat.HighWater())
	}
	mustBind(t, a, "", "again")
	if a.stmts["again"].checked != a.cat.HighWater() {
		t.Errorf("checked %d after Bind, want the mark %d", a.stmts["again"].checked, a.cat.HighWater())
	}
	mustExec(t, a, "")
	mustSync(t, a)
}

// A statement that Parse analysed in a transaction whose catalog change is rolled back, or while another session's
// change is not committed, is analysed again by the next Describe S and Bind, which give 0A000 once the columns differ
// (RevalidateCachedQuery, plancache.c:675), and not after that (S3-3).
func TestRevalidateAfterRolledBackAndCommittedChange(t *testing.T) {
	const changed = "cached plan must not change result type"
	a, b := openTwo(t)
	ctx := context.Background()
	mustRun(t, a, "CREATE TABLE ext_rb_t (a integer)")
	mustRun(t, a, "BEGIN")
	mustRun(t, a, "ALTER TABLE ext_rb_t ADD COLUMN b integer")
	mustParse(t, a, "own", "SELECT * FROM ext_rb_t")
	mustRun(t, a, "ROLLBACK")
	_, _, _, err := a.DescribeStatement(ctx, "own")
	wantErr(t, err, "0A000", changed)
	wantErr(t, bindTo(a, "", "own"), "0A000", changed)

	mustParse(t, a, "other", "SELECT * FROM ext_rb_t")
	mustRun(t, b, "BEGIN")
	mustRun(t, b, "ALTER TABLE ext_rb_t ADD COLUMN c integer")
	if got := describe(t, a, "other"); len(got.cols) != 1 {
		t.Fatalf("Describe while the change is uncommitted: %v", got.cols)
	}
	mustRun(t, b, "COMMIT")
	_, _, _, err = a.DescribeStatement(ctx, "other")
	wantErr(t, err, "0A000", changed)
	mustSync(t, a)
}
