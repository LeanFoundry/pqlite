package session

import (
	"slices"
	"strings"
	"testing"
)

// showAll returns the value of SHOW for each name, one query per name.
func showAll(t *testing.T, s *Session, names ...string) []string {
	t.Helper()
	var out []string
	for _, n := range names {
		out = append(out, show(t, s, n))
	}
	return out
}

var txModeNames = []string{"transaction_isolation", "transaction_read_only", "transaction_deferrable"}

// Each transaction starts from the default_* settings (xact.c:2146-2149), and BEGIN and START TRANSACTION
// set the modes of the block locally, in the order written (utility.c:607-631): a later mode wins.
func TestTxModesBegin(t *testing.T) {
	for _, c := range []struct {
		sql  string
		want []string // isolation, read only, deferrable
	}{
		{"BEGIN", []string{"read committed", "off", "off"}},
		{"BEGIN ISOLATION LEVEL SERIALIZABLE", []string{"serializable", "off", "off"}},
		{"BEGIN ISOLATION LEVEL REPEATABLE READ", []string{"repeatable read", "off", "off"}},
		{"BEGIN ISOLATION LEVEL READ UNCOMMITTED", []string{"read uncommitted", "off", "off"}},
		{"BEGIN ISOLATION LEVEL READ COMMITTED", []string{"read committed", "off", "off"}},
		{"BEGIN READ ONLY", []string{"read committed", "on", "off"}},
		{"BEGIN READ WRITE", []string{"read committed", "off", "off"}},
		{"BEGIN DEFERRABLE", []string{"read committed", "off", "on"}},
		{"BEGIN NOT DEFERRABLE", []string{"read committed", "off", "off"}},
		{"BEGIN ISOLATION LEVEL SERIALIZABLE, READ ONLY, DEFERRABLE", []string{"serializable", "on", "on"}},
		{"BEGIN READ ONLY READ WRITE", []string{"read committed", "off", "off"}},
		{"BEGIN READ WRITE, READ ONLY", []string{"read committed", "on", "off"}},
		{"BEGIN DEFERRABLE, NOT DEFERRABLE", []string{"read committed", "off", "off"}},
		{"BEGIN ISOLATION LEVEL SERIALIZABLE, ISOLATION LEVEL READ COMMITTED", []string{"read committed", "off", "off"}},
		{"START TRANSACTION ISOLATION LEVEL REPEATABLE READ READ ONLY", []string{"repeatable read", "on", "off"}},
		{"BEGIN TRANSACTION ISOLATION LEVEL SERIALIZABLE", []string{"serializable", "off", "off"}},
	} {
		t.Run(c.sql, func(t *testing.T) {
			s := open(t, nil)
			mustRun(t, s, c.sql)
			if got := showAll(t, s, txModeNames...); !slices.Equal(got, c.want) {
				t.Errorf("in the block: %v, want %v", got, c.want)
			}
			for _, end := range []string{"COMMIT", "ROLLBACK"} {
				mustRun(t, s, end)
				if got := showAll(t, s, txModeNames...); !slices.Equal(got, []string{"read committed", "off", "off"}) {
					t.Errorf("after %s: %v, want the defaults", end, got)
				}
				mustRun(t, s, c.sql)
			}
			mustRun(t, s, "ROLLBACK")
		})
	}
}

// BEGIN with options in an implicit transaction (the second statement of a string, or a pipeline) turns it
// into a block that keeps them.
func TestTxModesBeginInString(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "SHOW work_mem; BEGIN ISOLATION LEVEL SERIALIZABLE READ ONLY")
	if s.TxStatus() != 'T' {
		t.Fatalf("status %c, want T", s.TxStatus())
	}
	if got := showAll(t, s, txModeNames...); !slices.Equal(got, []string{"serializable", "on", "off"}) {
		t.Errorf("in the block: %v", got)
	}
	// BEGIN in a block warns and still sets its options.
	c := mustRun(t, s, "BEGIN ISOLATION LEVEL READ COMMITTED")
	if len(c.notices) != 1 || c.notices[0].Code != "25001" {
		t.Errorf("BEGIN in a block: notices %v", c.notices)
	}
	if got := show(t, s, "transaction_isolation"); got != "read committed" {
		t.Errorf("after the second BEGIN: %q", got)
	}
	mustRun(t, s, "ROLLBACK")
}

// The defaults are copied at the start of every transaction, implicit ones too; SET SESSION CHARACTERISTICS
// sets them (guc_funcs.c:101-122) and does not change the transaction that runs it.
func TestTxModesDefaults(t *testing.T) {
	s := open(t, nil)
	if got := showAll(t, s, "default_transaction_isolation", "default_transaction_read_only", "default_transaction_deferrable"); !slices.Equal(got, []string{"read committed", "off", "off"}) {
		t.Fatalf("defaults: %v", got)
	}
	mustRun(t, s, "BEGIN")
	mustRun(t, s, "SET SESSION CHARACTERISTICS AS TRANSACTION ISOLATION LEVEL SERIALIZABLE, READ ONLY, DEFERRABLE")
	if got := showAll(t, s, txModeNames...); !slices.Equal(got, []string{"read committed", "off", "off"}) {
		t.Errorf("the running transaction changed: %v", got)
	}
	mustRun(t, s, "ROLLBACK") // SET SESSION CHARACTERISTICS is rolled back with the transaction, as any SET
	if got := show(t, s, "default_transaction_isolation"); got != "read committed" {
		t.Errorf("default_transaction_isolation after ROLLBACK: %q", got)
	}
	mustRun(t, s, "SET SESSION CHARACTERISTICS AS TRANSACTION ISOLATION LEVEL SERIALIZABLE, READ ONLY, DEFERRABLE")
	if got := showAll(t, s, "default_transaction_isolation", "default_transaction_read_only", "default_transaction_deferrable"); !slices.Equal(got, []string{"serializable", "on", "on"}) {
		t.Errorf("defaults after SET SESSION CHARACTERISTICS: %v", got)
	}
	// The next transaction, implicit or not, starts from them.
	if got := showAll(t, s, txModeNames...); !slices.Equal(got, []string{"serializable", "on", "on"}) {
		t.Errorf("implicit transaction: %v", got)
	}
	mustRun(t, s, "BEGIN")
	if got := showAll(t, s, txModeNames...); !slices.Equal(got, []string{"serializable", "on", "on"}) {
		t.Errorf("block: %v", got)
	}
	mustRun(t, s, "BEGIN READ WRITE NOT DEFERRABLE ISOLATION LEVEL READ COMMITTED")
	if got := showAll(t, s, txModeNames...); !slices.Equal(got, []string{"read committed", "off", "off"}) {
		t.Errorf("block with options: %v", got)
	}
	mustRun(t, s, "COMMIT")
	// The GUCs themselves work the same.
	mustRun(t, s, "SET default_transaction_isolation = 'repeatable read'")
	mustRun(t, s, "SET default_transaction_read_only = off")
	mustRun(t, s, "SET default_transaction_deferrable = off")
	if got := showAll(t, s, txModeNames...); !slices.Equal(got, []string{"repeatable read", "off", "off"}) {
		t.Errorf("after SET of the defaults: %v", got)
	}
	mustRun(t, s, "RESET default_transaction_isolation")
	if got := show(t, s, "transaction_isolation"); got != "read committed" {
		t.Errorf("after RESET of the default: %q", got)
	}
}

// SET TRANSACTION sets the modes of the running transaction (guc_funcs.c:77-100) and warns outside a block;
// the next transaction starts from the defaults again.
func TestTxModesSetTransaction(t *testing.T) {
	s := open(t, nil)
	c, err := run(s, "SET TRANSACTION ISOLATION LEVEL SERIALIZABLE")
	if err != nil {
		t.Fatal(err)
	}
	if len(c.notices) != 1 || c.notices[0].Code != "25P01" || c.notices[0].Severity != "WARNING" ||
		c.notices[0].Message != "SET TRANSACTION can only be used in transaction blocks" {
		t.Errorf("SET TRANSACTION outside a block: notices %+v", c.notices)
	}
	if len(c.tags) != 1 || c.tags[0] != "SET" {
		t.Errorf("tags %v, want SET", c.tags)
	}
	// In the second statement of a string the implicit transaction is a block: no warning.
	c = mustRun(t, s, "SHOW work_mem; SET TRANSACTION READ ONLY; SHOW transaction_read_only")
	if len(c.notices) != 0 {
		t.Errorf("SET TRANSACTION in a string of several statements: notices %v", c.notices)
	}
	if got := c.sets[1].rows[0][0]; got != "on" {
		t.Errorf("transaction_read_only in the string: %q", got)
	}
	if got := show(t, s, "transaction_read_only"); got != "off" {
		t.Errorf("after the string: %q", got)
	}

	mustRun(t, s, "BEGIN")
	c = mustRun(t, s, "SET TRANSACTION ISOLATION LEVEL REPEATABLE READ, READ ONLY, DEFERRABLE")
	if len(c.notices) != 0 {
		t.Errorf("SET TRANSACTION in a block: notices %v", c.notices)
	}
	if got := showAll(t, s, txModeNames...); !slices.Equal(got, []string{"repeatable read", "on", "on"}) {
		t.Errorf("in the block: %v", got)
	}
	mustRun(t, s, "COMMIT")
	if got := showAll(t, s, txModeNames...); !slices.Equal(got, []string{"read committed", "off", "off"}) {
		t.Errorf("after COMMIT: %v", got)
	}
	// The generic SET reaches the same settings.
	mustRun(t, s, "BEGIN")
	mustRun(t, s, "SET transaction_isolation = 'serializable'")
	mustRun(t, s, "SET transaction_read_only = on")
	if got := showAll(t, s, txModeNames...); !slices.Equal(got, []string{"serializable", "on", "off"}) {
		t.Errorf("after SET of the settings: %v", got)
	}
	mustRun(t, s, "ROLLBACK")

	// A transaction that SET TRANSACTION was called in keeps the extended protocol's text too.
	mustParse(t, s, "st", "SET TRANSACTION READ ONLY")
	mustRun(t, s, "BEGIN")
	mustBind(t, s, "", "st")
	mustExec(t, s, "")
	if got := show(t, s, "transaction_read_only"); got != "on" {
		t.Errorf("after the Execute: %q", got)
	}
	mustRun(t, s, "ROLLBACK")
}

// transaction_* cannot be reset, and RESET ALL leaves them (GUC_NO_RESET, GUC_NO_RESET_ALL, guc_tables.c).
func TestTxModesNoReset(t *testing.T) {
	s := open(t, nil)
	for _, n := range txModeNames {
		_, err := run(s, "RESET "+n)
		wantErr(t, err, "0A000", `parameter "`+n+`" cannot be reset`)
	}
	mustRun(t, s, "BEGIN ISOLATION LEVEL SERIALIZABLE, READ ONLY, DEFERRABLE")
	mustRun(t, s, "RESET ALL")
	if got := showAll(t, s, txModeNames...); !slices.Equal(got, []string{"serializable", "on", "on"}) {
		t.Errorf("after RESET ALL: %v", got)
	}
	mustRun(t, s, "ROLLBACK")

	_, err := run(s, "SET default_transaction_isolation = 'nope'")
	e := wantErr(t, err, "22023", `invalid value for parameter "default_transaction_isolation": "nope"`)
	if want := "Available values: serializable, repeatable read, read committed, read uncommitted."; e.Hint != want {
		t.Errorf("hint %q, want %q", e.Hint, want)
	}
	_, err = run(s, "SET transaction_deferrable = 'maybe'")
	wantErr(t, err, "22023", `parameter "transaction_deferrable" requires a Boolean value`)
}

// What stays unsupported: AND CHAIN and SET TRANSACTION SNAPSHOT (D15).
func TestTxModesUnsupported(t *testing.T) {
	s := open(t, nil)
	for sql, want := range map[string]string{
		"COMMIT AND CHAIN":   "COMMIT AND CHAIN is not supported in pqlite yet",
		"ROLLBACK AND CHAIN": "ROLLBACK AND CHAIN is not supported in pqlite yet",
		"SET TRANSACTION SNAPSHOT '00000003-0000001B-1'": "this form of SET is not supported in pqlite yet",
	} {
		_, err := run(s, sql)
		wantErr(t, err, "0A000", want)
		if s.TxStatus() != 'I' {
			t.Errorf("%s: status %c", sql, s.TxStatus())
		}
	}
}

// The check hooks of variable.c:535-640. Statements run in a block opened by the first of each case.
func TestTxModesHooks(t *testing.T) {
	const (
		isoMsg   = "SET TRANSACTION ISOLATION LEVEL must be called before any query"
		rwMsg    = "transaction read-write mode must be set before any query"
		deferMsg = "SET TRANSACTION [NOT] DEFERRABLE must be called before any query"
	)
	for _, c := range []struct {
		name  string
		stmts []string // the last one is the one under test
		msg   string   // the error of the last statement, "" for none
	}{
		{"isolation after SELECT", []string{"BEGIN", "SELECT 1", "SET TRANSACTION ISOLATION LEVEL SERIALIZABLE"}, isoMsg},
		{"isolation after SELECT, generic SET", []string{"BEGIN", "SELECT 1", "SET transaction_isolation = 'serializable'"}, isoMsg},
		{"same isolation after SELECT", []string{"BEGIN", "SELECT 1", "SET TRANSACTION ISOLATION LEVEL READ COMMITTED"}, ""},
		{"same isolation set by BEGIN", []string{"BEGIN ISOLATION LEVEL SERIALIZABLE", "SELECT 1", "SET TRANSACTION ISOLATION LEVEL SERIALIZABLE"}, ""},
		{"isolation after SHOW and SET", []string{"BEGIN", "SHOW work_mem", "SET work_mem = '8MB'", "SET TRANSACTION ISOLATION LEVEL SERIALIZABLE"}, ""},
		{"isolation after DML", []string{"BEGIN", "INSERT INTO txm_h VALUES (1)", "SET TRANSACTION ISOLATION LEVEL REPEATABLE READ"}, isoMsg},
		{"isolation after DDL", []string{"BEGIN", "CREATE TABLE txm_h2 (a int)", "SET TRANSACTION ISOLATION LEVEL REPEATABLE READ"}, isoMsg},
		{"isolation after a Parse", []string{"BEGIN", "PARSE SELECT 1", "SET TRANSACTION ISOLATION LEVEL REPEATABLE READ"}, isoMsg},
		{"isolation after a Parse of SHOW", []string{"BEGIN", "PARSE SHOW work_mem", "SET TRANSACTION ISOLATION LEVEL REPEATABLE READ"}, ""},
		{"read only after SELECT", []string{"BEGIN", "SELECT 1", "SET TRANSACTION READ ONLY"}, ""},
		{"read write after SELECT in a read-write transaction", []string{"BEGIN", "SELECT 1", "SET TRANSACTION READ WRITE"}, ""},
		{"read write after SELECT in a read-only one", []string{"BEGIN READ ONLY", "SELECT 1", "SET TRANSACTION READ WRITE"}, rwMsg},
		{"read write after SELECT, generic SET", []string{"BEGIN READ ONLY", "SELECT 1", "SET transaction_read_only = off"}, rwMsg},
		{"read write before any query", []string{"BEGIN READ ONLY", "SHOW work_mem", "SET TRANSACTION READ WRITE"}, ""},
		{"read write after SELECT, read-only default", []string{"SET default_transaction_read_only = on", "BEGIN", "SELECT 1", "SET TRANSACTION READ WRITE"}, rwMsg},
		{"BEGIN READ WRITE, read-only default", []string{"SET default_transaction_read_only = on", "BEGIN READ WRITE"}, ""},
		{"deferrable after SELECT", []string{"BEGIN", "SELECT 1", "SET TRANSACTION DEFERRABLE"}, deferMsg},
		{"the same deferrable after SELECT", []string{"BEGIN", "SELECT 1", "SET TRANSACTION NOT DEFERRABLE"}, deferMsg},
		{"deferrable after SELECT, generic SET", []string{"BEGIN", "SELECT 1", "SET transaction_deferrable = on"}, deferMsg},
		{"deferrable before any query", []string{"BEGIN", "SET TRANSACTION DEFERRABLE"}, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := open(t, nil)
			mustRun(t, s, "CREATE TABLE IF NOT EXISTS txm_h (a int)")
			last := len(c.stmts) - 1
			for i, sql := range c.stmts {
				var err error
				if rest, ok := strings.CutPrefix(sql, "PARSE "); ok {
					err = parse(s, "", rest)
				} else {
					_, err = run(s, sql)
				}
				if i < last {
					if err != nil {
						t.Fatalf("%s: %v", sql, err)
					}
					continue
				}
				if c.msg == "" {
					if err != nil {
						t.Fatalf("%s: %v", sql, err)
					}
					if s.TxStatus() != 'T' {
						t.Errorf("status %c, want T", s.TxStatus())
					}
					continue
				}
				wantErr(t, err, "25001", c.msg)
				if s.TxStatus() != 'E' {
					t.Errorf("status %c after the error, want E", s.TxStatus())
				}
			}
			mustRun(t, s, "ROLLBACK")
		})
	}
}

// A query takes the first snapshot of the transaction: that includes the second statement of a string
// and an implicit transaction; BEGIN with options after a query is refused.
func TestTxModesFirstSnapshot(t *testing.T) {
	s := open(t, nil)
	// An implicit transaction that has run a query.
	_, err := run(s, "SELECT 1; SET TRANSACTION ISOLATION LEVEL SERIALIZABLE")
	wantErr(t, err, "25001", "SET TRANSACTION ISOLATION LEVEL must be called before any query")
	if s.TxStatus() != 'I' {
		t.Errorf("status %c, want I", s.TxStatus())
	}
	// ... and does not carry over to the next one.
	mustRun(t, s, "SET TRANSACTION ISOLATION LEVEL SERIALIZABLE; SHOW transaction_isolation")

	// BEGIN with options after a query in an implicit block: the BEGIN fails and the session is idle
	// (AbortCurrentTransaction in TBLOCK_BEGIN, xact.c:3527), so a ROLLBACK has nothing to end.
	_, err = run(s, "SELECT 1; BEGIN ISOLATION LEVEL SERIALIZABLE")
	wantErr(t, err, "25001", "SET TRANSACTION ISOLATION LEVEL must be called before any query")
	if s.TxStatus() != 'I' || s.block {
		t.Errorf("status %c, block %v, want I and false", s.TxStatus(), s.block)
	}
	mustRun(t, s, "SELECT 2")
	if c := mustRun(t, s, "ROLLBACK"); len(c.notices) != 1 || c.notices[0].Message != "there is no transaction in progress" {
		t.Errorf("ROLLBACK after the failed BEGIN: notices %+v", c.notices)
	}
	// ... but in an explicit block the failed BEGIN fails the block.
	mustRun(t, s, "BEGIN")
	mustRun(t, s, "SELECT 1")
	_, err = run(s, "BEGIN ISOLATION LEVEL SERIALIZABLE")
	wantErr(t, err, "25001", "SET TRANSACTION ISOLATION LEVEL must be called before any query")
	if s.TxStatus() != 'E' {
		t.Errorf("status %c, want E", s.TxStatus())
	}
	mustRun(t, s, "ROLLBACK")
	// The same in a pipeline: the Execute of the first statement makes the group an implicit block.
	mustParse(t, s, "q", "SELECT 1")
	mustParse(t, s, "b", "BEGIN ISOLATION LEVEL SERIALIZABLE")
	mustBind(t, s, "", "q")
	mustExec(t, s, "")
	mustBind(t, s, "", "b")
	_, err = execPortal(s, "")
	wantErr(t, err, "25001", "SET TRANSACTION ISOLATION LEVEL must be called before any query")
	if s.TxStatus() != 'I' || s.block {
		t.Errorf("pipeline: status %c, block %v, want I and false", s.TxStatus(), s.block)
	}
	mustSync(t, s)
	mustRun(t, s, "SELECT 1; BEGIN READ ONLY") // read only is always allowed
	mustRun(t, s, "ROLLBACK")
	mustRun(t, s, "SELECT 1; BEGIN ISOLATION LEVEL READ COMMITTED") // and so is the level that is set
	mustRun(t, s, "ROLLBACK")

	// A new transaction starts without a snapshot.
	mustRun(t, s, "BEGIN")
	mustRun(t, s, "SELECT 1")
	mustRun(t, s, "COMMIT")
	mustRun(t, s, "BEGIN")
	mustRun(t, s, "SET TRANSACTION ISOLATION LEVEL SERIALIZABLE")
	mustRun(t, s, "ROLLBACK")
}

// A read-only transaction refuses writes with 25006 before it takes the writer, whoever holds it; reads go on.
func TestTxModesReadOnly(t *testing.T) {
	a, b := openTwo(t)
	mustRun(t, a, "CREATE TABLE txm_ro (a integer)")
	mustRun(t, a, "INSERT INTO txm_ro VALUES (1)")
	mustRun(t, a, "CREATE SEQUENCE txm_ro_seq")

	for _, c := range []struct{ sql, tag string }{
		{"INSERT INTO txm_ro VALUES (2)", "INSERT"},
		{"UPDATE txm_ro SET a = 3", "UPDATE"},
		{"DELETE FROM txm_ro", "DELETE"},
		{"CREATE TABLE txm_ro2 (a int)", "CREATE TABLE"},
		{"DROP TABLE txm_ro", "DROP TABLE"},
		{"SELECT nextval('txm_ro_seq')", "nextval()"},
	} {
		for _, begin := range []string{"BEGIN READ ONLY", "BEGIN; SET TRANSACTION READ ONLY", "START TRANSACTION READ ONLY"} {
			mustRun(t, b, begin)
			if got := rowsOf(t, b, "SELECT a FROM txm_ro"); !slices.Equal(got, []string{"1"}) {
				t.Fatalf("SELECT in a read-only transaction: %v", got)
			}
			_, err := run(b, c.sql)
			wantErr(t, err, "25006", "cannot execute "+c.tag+" in a read-only transaction")
			if b.write != nil {
				t.Errorf("%s (%s): the writer is held", c.sql, begin)
			}
			if b.TxStatus() != 'E' {
				t.Errorf("%s: status %c, want E", c.sql, b.TxStatus())
			}
			mustRun(t, b, "ROLLBACK")
		}
	}

	// The writer is held by a, and b is refused at once, not after lock_timeout (30s).
	mustRun(t, a, "BEGIN")
	mustRun(t, a, "INSERT INTO txm_ro VALUES (2)")
	mustRun(t, b, "BEGIN READ ONLY")
	if got := rowsOf(t, b, "SELECT a FROM txm_ro"); !slices.Equal(got, []string{"1"}) {
		t.Errorf("SELECT while a holds the writer: %v", got)
	}
	_, err := run(b, "INSERT INTO txm_ro VALUES (3)")
	wantErr(t, err, "25006", "cannot execute INSERT in a read-only transaction")
	mustRun(t, b, "ROLLBACK")
	mustRun(t, a, "COMMIT")

	// The default makes every transaction read-only; READ WRITE lifts it.
	mustRun(t, b, "SET default_transaction_read_only = on")
	_, err = run(b, "INSERT INTO txm_ro VALUES (4)")
	wantErr(t, err, "25006", "cannot execute INSERT in a read-only transaction")
	mustRun(t, b, "BEGIN READ WRITE")
	mustRun(t, b, "INSERT INTO txm_ro VALUES (4)")
	mustRun(t, b, "COMMIT")
	mustRun(t, b, "SET SESSION CHARACTERISTICS AS TRANSACTION READ WRITE")
	mustRun(t, b, "INSERT INTO txm_ro VALUES (5)")
	if got := rowsOf(t, b, "SELECT a FROM txm_ro ORDER BY a"); !slices.Equal(got, []string{"1", "2", "4", "5"}) {
		t.Errorf("rows %v", got)
	}

	// A transaction that has written may become read-only: the writer stays with it until the end.
	mustRun(t, b, "BEGIN")
	mustRun(t, b, "INSERT INTO txm_ro VALUES (6)")
	mustRun(t, b, "SET TRANSACTION READ ONLY")
	_, err = run(b, "INSERT INTO txm_ro VALUES (7)")
	wantErr(t, err, "25006", "cannot execute INSERT in a read-only transaction")
	mustRun(t, b, "ROLLBACK")
}

// PREPARE TRANSACTION with max_prepared_transactions = 0 fails with 55000 and a hint (twophase.c:366-377),
// which aborts the transaction and leaves the session idle (xact.c:3592-3601).
func TestPrepareTransactionInBlock(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE txm_pt (a integer)")
	mustRun(t, s, "BEGIN")
	mustRun(t, s, "INSERT INTO txm_pt VALUES (1)")
	c, err := run(s, "PREPARE TRANSACTION 'x'")
	e := wantErr(t, err, "55000", "prepared transactions are disabled")
	if want := `Set "max_prepared_transactions" to a nonzero value.`; e.Hint != want {
		t.Errorf("hint %q, want %q", e.Hint, want)
	}
	if len(c.notices) != 0 || len(c.tags) != 0 {
		t.Errorf("notices %v, tags %v", c.notices, c.tags)
	}
	if s.TxStatus() != 'I' || s.write != nil {
		t.Errorf("status %c, writer held %v, want I and false", s.TxStatus(), s.write != nil)
	}
	if got := rowsOf(t, s, "SELECT count(*) FROM txm_pt"); got[0] != "0" {
		t.Errorf("the INSERT survived: %v", got)
	}

	// The same through a block that START TRANSACTION began and a string of several statements.
	mustRun(t, s, "START TRANSACTION")
	_, err = run(s, "PREPARE TRANSACTION 'x'")
	wantErr(t, err, "55000", "prepared transactions are disabled")
	if s.TxStatus() != 'I' {
		t.Errorf("status %c, want I", s.TxStatus())
	}
	// In an implicit block that holds several statements PREPARE warns, like COMMIT, and then fails.
	c, err = run(s, "SELECT 1; PREPARE TRANSACTION 'x'")
	wantErr(t, err, "55000", "prepared transactions are disabled")
	if len(c.notices) != 1 || c.notices[0].Code != "25P01" || c.notices[0].Message != "there is no transaction in progress" {
		t.Errorf("notices %+v", c.notices)
	}
	if s.TxStatus() != 'I' {
		t.Errorf("status %c, want I", s.TxStatus())
	}
}

// An identifier of 200 bytes (GIDSIZE) or more is 22023 before the 55000 (MarkAsPreparing, twophase.c:366-370):
// the transaction is aborted and the session idle as in the 55000 case, and the length counts bytes.
func TestPrepareTransactionIdentifierTooLong(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE txm_gid (a integer)")
	for _, c := range []struct{ gid, code, msg string }{
		{strings.Repeat("g", 199), "55000", "prepared transactions are disabled"},
		{strings.Repeat("g", 200), "22023", `transaction identifier "` + strings.Repeat("g", 200) + `" is too long`},
		{strings.Repeat("g", 300), "22023", `transaction identifier "` + strings.Repeat("g", 300) + `" is too long`},
		{strings.Repeat("\u00e9", 100), "22023", `transaction identifier "` + strings.Repeat("\u00e9", 100) + `" is too long`},
		{strings.Repeat("\u00e9", 99), "55000", "prepared transactions are disabled"},
	} {
		mustRun(t, s, "BEGIN")
		mustRun(t, s, "INSERT INTO txm_gid VALUES (1)")
		c1, err := run(s, "PREPARE TRANSACTION '"+c.gid+"'")
		wantErr(t, err, c.code, c.msg)
		if len(c1.notices) != 0 || len(c1.tags) != 0 {
			t.Errorf("%d bytes: notices %v, tags %v", len(c.gid), c1.notices, c1.tags)
		}
		if s.TxStatus() != 'I' || s.write != nil {
			t.Errorf("%d bytes: status %c, writer held %v, want I and false", len(c.gid), s.TxStatus(), s.write != nil)
		}
		if got := rowsOf(t, s, "SELECT count(*) FROM txm_gid"); got[0] != "0" {
			t.Errorf("%d bytes: the INSERT survived: %v", len(c.gid), got)
		}
	}
	// In an implicit block of several statements the warning comes first, as before the 55000.
	long := strings.Repeat("g", 200)
	c, err := run(s, "SELECT 1; PREPARE TRANSACTION '"+long+"'")
	wantErr(t, err, "22023", `transaction identifier "`+long+`" is too long`)
	if len(c.notices) != 1 || s.TxStatus() != 'I' {
		t.Errorf("notices %v, status %c", c.notices, s.TxStatus())
	}
}

// In a failed block PREPARE TRANSACTION is an exit statement: it rolls back and answers ROLLBACK
// (utility.c:642-649, xact.c:4017-4023, postgres.c:2862-2871).
func TestPrepareTransactionInFailedBlock(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "BEGIN")
	if _, err := run(s, "SELECT 1/0"); err == nil {
		t.Fatal("SELECT 1/0 succeeded")
	}
	c := mustRun(t, s, "PREPARE TRANSACTION 'x'")
	if !slices.Equal(c.tags, []string{"ROLLBACK"}) || len(c.notices) != 0 {
		t.Errorf("tags %v, notices %v, want ROLLBACK and none", c.tags, c.notices)
	}
	if s.TxStatus() != 'I' {
		t.Errorf("status %c, want I", s.TxStatus())
	}
}

// Outside a block PREPARE TRANSACTION warns and answers ROLLBACK (xact.c:4011-4048).
func TestPrepareTransactionOutsideBlock(t *testing.T) {
	s := open(t, nil)
	c, err := run(s, "PREPARE TRANSACTION 'x'")
	if err != nil {
		t.Fatal(err)
	}
	if len(c.notices) != 1 || c.notices[0].Code != "25P01" || c.notices[0].Severity != "WARNING" ||
		c.notices[0].Message != "there is no transaction in progress" {
		t.Errorf("notices %+v", c.notices)
	}
	if !slices.Equal(c.tags, []string{"ROLLBACK"}) || s.TxStatus() != 'I' {
		t.Errorf("tags %v, status %c, want ROLLBACK and I", c.tags, s.TxStatus())
	}
}

// COMMIT PREPARED and ROLLBACK PREPARED: 25001 in a block, else 42704 for the unknown gid (utility.c:651-659,
// xact.c:3674-3676, twophase.c:613-615).
func TestPrepareTransactionFinish(t *testing.T) {
	s := open(t, nil)
	for _, verb := range []string{"COMMIT PREPARED", "ROLLBACK PREPARED"} {
		sql := verb + " 'x'"
		mustRun(t, s, "BEGIN")
		_, err := run(s, sql)
		wantErr(t, err, "25001", verb+" cannot run inside a transaction block")
		if s.TxStatus() != 'E' {
			t.Errorf("%s in a block: status %c, want E", verb, s.TxStatus())
		}
		mustRun(t, s, "ROLLBACK")

		_, err = run(s, "SELECT 1; "+sql) // the implicit block of a string is a block
		wantErr(t, err, "25001", verb+" cannot run inside a transaction block")
		if s.TxStatus() != 'I' {
			t.Errorf("%s in a string: status %c, want I", verb, s.TxStatus())
		}

		_, err = run(s, sql)
		wantErr(t, err, "42704", `prepared transaction with identifier "x" does not exist`)
		if s.TxStatus() != 'I' {
			t.Errorf("%s outside a block: status %c, want I", verb, s.TxStatus())
		}

		// Not an exit statement: a failed block refuses it.
		mustRun(t, s, "BEGIN")
		if _, err := run(s, "SELECT 1/0"); err == nil {
			t.Fatal("SELECT 1/0 succeeded")
		}
		_, err = run(s, sql)
		wantErr(t, err, "25P02", errFailedTxMsg)
		mustRun(t, s, "ROLLBACK")
	}
}

// The statements that a failed block accepts are COMMIT, END, ROLLBACK, ABORT and PREPARE TRANSACTION (P1);
// Parse records it as the flag of the statement, and Execute of a bound one runs.
func TestExitStatements(t *testing.T) {
	s := open(t, nil)
	for sql, want := range map[string]bool{
		"COMMIT": true, "END": true, "ROLLBACK": true, "ABORT": true, "PREPARE TRANSACTION 'x'": true,
		"BEGIN": false, "START TRANSACTION": false, "COMMIT PREPARED 'x'": false, "ROLLBACK PREPARED 'x'": false,
		"SELECT 1": false, "SET work_mem = '8MB'": false,
	} {
		mustParse(t, s, "", sql)
		if got := s.unnamed.exit; got != want {
			t.Errorf("%s: exit %v, want %v", sql, got, want)
		}
	}
	mustSync(t, s)

	// In a failed block through the simple protocol.
	for _, sql := range []string{"COMMIT", "END", "ROLLBACK", "ABORT", "PREPARE TRANSACTION 'x'"} {
		mustRun(t, s, "BEGIN")
		if _, err := run(s, "SELECT 1/0"); err == nil {
			t.Fatal("SELECT 1/0 succeeded")
		}
		c := mustRun(t, s, sql)
		if len(c.tags) != 1 || s.TxStatus() != 'I' {
			t.Errorf("%s: tags %v, status %c", sql, c.tags, s.TxStatus())
		}
	}
	for _, sql := range []string{"BEGIN", "COMMIT PREPARED 'x'", "ROLLBACK PREPARED 'x'", "SELECT 1"} {
		mustRun(t, s, "BEGIN")
		if _, err := run(s, "SELECT 1/0"); err == nil {
			t.Fatal("SELECT 1/0 succeeded")
		}
		_, err := run(s, sql)
		wantErr(t, err, "25P02", errFailedTxMsg)
		mustRun(t, s, "ROLLBACK")
	}

	// In a failed block through the extended protocol: Parse accepts it, Execute rolls back.
	mustParse(t, s, "p", "PREPARE TRANSACTION 'x'")
	mustParse(t, s, "cp", "COMMIT PREPARED 'x'")
	mustRun(t, s, "BEGIN")
	if _, err := run(s, "SELECT 1/0"); err == nil {
		t.Fatal("SELECT 1/0 succeeded")
	}
	wantErr(t, parse(s, "", "COMMIT PREPARED 'x'"), "25P02", errFailedTxMsg)
	mustBind(t, s, "", "p")
	if tag := rowsAndTagOf(t, mustExec(t, s, "")); tag != "ROLLBACK" || s.TxStatus() != 'I' {
		t.Errorf("Execute of PREPARE TRANSACTION in a failed block: tag %q, status %c", tag, s.TxStatus())
	}
	mustSync(t, s)

	// In a healthy block it fails and leaves the session idle; outside one it warns.
	mustRun(t, s, "BEGIN")
	mustBind(t, s, "", "p")
	_, err := execPortal(s, "")
	wantErr(t, err, "55000", "prepared transactions are disabled")
	if s.TxStatus() != 'I' {
		t.Errorf("status %c after the error, want I", s.TxStatus())
	}
	mustSync(t, s)
	mustBind(t, s, "", "p")
	c := mustExec(t, s, "")
	if tag := rowsAndTagOf(t, c); tag != "ROLLBACK" || len(c.notices) != 1 || c.notices[0].Code != "25P01" {
		t.Errorf("outside a block: tag %q, notices %v", tag, c.notices)
	}
	mustSync(t, s)
	mustRun(t, s, "BEGIN")
	mustBind(t, s, "", "cp")
	_, err = execPortal(s, "")
	wantErr(t, err, "25001", "COMMIT PREPARED cannot run inside a transaction block")
	mustRun(t, s, "ROLLBACK")
	mustBind(t, s, "", "cp")
	_, err = execPortal(s, "")
	wantErr(t, err, "42704", `prepared transaction with identifier "x" does not exist`)
}

// Bind takes the snapshot of a query statement and of any statement with parameters (postgres.c:1786-1792),
// a utility statement without parameters does not.
func TestTxModesBindSnapshot(t *testing.T) {
	s := open(t, nil)
	mustParse(t, s, "q", "SELECT 1")
	mustParse(t, s, "p", "SELECT $1::int")
	mustParse(t, s, "u", "SHOW work_mem")
	mustSync(t, s)
	const msg = "SET TRANSACTION ISOLATION LEVEL must be called before any query"
	for _, c := range []struct {
		stmt   string
		vals   []any
		failed bool
	}{{"q", nil, true}, {"p", []any{"1"}, true}, {"u", nil, false}} {
		mustRun(t, s, "BEGIN")
		mustBind(t, s, "", c.stmt, c.vals...)
		_, err := run(s, "SET TRANSACTION ISOLATION LEVEL REPEATABLE READ")
		if c.failed {
			wantErr(t, err, "25001", msg)
		} else if err != nil {
			t.Errorf("after Bind of %s: %v", c.stmt, err)
		}
		mustRun(t, s, "ROLLBACK")
	}
}

// SET LOCAL TRANSACTION warns as SET TRANSACTION does and not as SET LOCAL; SET LOCAL SESSION
// CHARACTERISTICS does not warn (guc_funcs.c:57-60, 80).
func TestTxModesSetLocalWarnings(t *testing.T) {
	s := open(t, nil)
	for sql, want := range map[string][]string{
		"SET LOCAL TRANSACTION READ ONLY":                            {"SET TRANSACTION can only be used in transaction blocks"},
		"SET LOCAL SESSION CHARACTERISTICS AS TRANSACTION READ ONLY": nil,
		"SET LOCAL work_mem = '8MB'":                                 {"SET LOCAL can only be used in transaction blocks"},
	} {
		c := mustRun(t, s, sql)
		var got []string
		for _, n := range c.notices {
			got = append(got, n.Message)
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s: notices %v, want %v", sql, got, want)
		}
	}
}
