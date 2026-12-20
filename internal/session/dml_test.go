package session

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/rewrite"
	"github.com/LeanFoundry/pqlite/internal/sqlitex"
)

// spRows returns the values of column a of table sp, in order, as one string.
func spRows(t *testing.T, conn *sqlitex.Conn) string {
	t.Helper()
	rows, err := conn.Query(context.Background(), "SELECT group_concat(a) FROM (SELECT a FROM sp ORDER BY a)")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	dest := make([]driver.Value, 1)
	if err := rows.Next(dest); err != nil {
		t.Fatal(err)
	}
	if dest[0] == nil {
		return ""
	}
	return dest[0].(string)
}

// stmtRollback undoes the statement and nothing before it; the next statement can take a savepoint again.
func TestStatementSavepoint(t *testing.T) {
	ctx := context.Background()
	s := open(t, nil)
	mustRun(t, s, "BEGIN")
	conn, err := s.writer(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, sql := range []string{"CREATE TABLE sp (a INTEGER UNIQUE)", "INSERT INTO sp VALUES (1)"} {
		if _, err := conn.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.stmtSavepoint(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, "INSERT INTO sp VALUES (2)"); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, "INSERT INTO sp VALUES (3), (1)"); err == nil {
		t.Fatal("the duplicate was accepted")
	}
	if err := s.stmtRollback(ctx); err != nil {
		t.Fatal(err)
	}
	if got := spRows(t, conn); got != "1" {
		t.Errorf("after stmtRollback: %q, want 1", got)
	}
	// The savepoint is gone, and a released one keeps the statement's work.
	if err := s.stmtSavepoint(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, "INSERT INTO sp VALUES (4)"); err != nil {
		t.Fatal(err)
	}
	if err := s.stmtRelease(ctx); err != nil {
		t.Fatal(err)
	}
	if got := spRows(t, conn); got != "1,4" {
		t.Errorf("after stmtRelease: %q, want 1,4", got)
	}
	// SQLite left the transaction (an interrupt does that): stmtRollback reports it.
	if err := s.stmtSavepoint(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, "ROLLBACK"); err != nil {
		t.Fatal(err)
	}
	if err := s.stmtRollback(ctx); err == nil {
		t.Error("stmtRollback after the transaction ended returned nil")
	}
	mustRun(t, s, "ROLLBACK")
}

// A DML plan in a read-only transaction is 25006 before it takes the writer; without a writer it asks for one.
func TestDMLReadOnly(t *testing.T) {
	ctx := context.Background()
	s := open(t, nil)
	refuse := func(name string) {
		for _, tag := range []string{"INSERT", "UPDATE", "DELETE"} {
			_, err := s.runPlan(ctx, nil, nil, &rewrite.Plan{Tag: tag, Writes: true}, nil, nil, &capture{})
			wantErr(t, err, pgerr.ReadOnlySqlTransaction, "cannot execute "+tag+" in a read-only transaction")
			if s.write != nil {
				t.Fatalf("%s: %s took the writer", name, tag)
			}
		}
	}
	mustRun(t, s, "BEGIN")
	mustRun(t, s, "SET transaction_read_only = on")
	refuse("SET transaction_read_only")
	mustRun(t, s, "ROLLBACK")
	mustRun(t, s, "SET default_transaction_read_only = on")
	mustRun(t, s, "BEGIN")
	refuse("SET default_transaction_read_only")
	mustRun(t, s, "ROLLBACK")
	mustRun(t, s, "SET default_transaction_read_only = off")
	mustRun(t, s, "BEGIN")
	if _, err := s.runPlan(ctx, nil, nil, &rewrite.Plan{Tag: "INSERT", Writes: true}, nil, nil, &capture{}); !errors.Is(err, errNeedWriter) {
		t.Errorf("without a writer: %v, want errNeedWriter", err)
	}
	mustRun(t, s, "ROLLBACK")
}

// runDML gives the tag, keeps what an earlier statement did, and undoes a statement that fails halfway.
func TestRunDMLSavepoint(t *testing.T) {
	ctx := context.Background()
	s := open(t, nil)
	mustRun(t, s, "BEGIN")
	conn, err := s.writer(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, "CREATE TABLE sp (a INTEGER UNIQUE)"); err != nil {
		t.Fatal(err)
	}
	insert := func(sql string) (string, error) {
		p := &rewrite.Plan{Tag: "INSERT", Writes: true, Steps: []rewrite.Step{rewrite.ExecSQL{SQL: sql, Counts: true}}}
		return s.runPlan(ctx, conn, nil, p, nil, nil, &capture{})
	}
	noSavepoint := func(when string) {
		t.Helper()
		if _, err := conn.Exec(ctx, "RELEASE pqlite_s"); err == nil || !strings.Contains(err.Error(), "no such savepoint") {
			t.Errorf("RELEASE pqlite_s %s: %v, want no such savepoint", when, err)
		}
	}
	if tag, err := insert("INSERT INTO sp VALUES (1), (2)"); err != nil || tag != "INSERT 0 2" {
		t.Fatalf("first insert: %q, %v", tag, err)
	}
	noSavepoint("after a statement that succeeded")
	_, err = insert("INSERT INTO sp VALUES (3), (2)")
	var ce *sqlitex.ConstraintError
	var pe *pgerr.Error
	if !errors.As(err, &ce) || !errors.As(err, &pe) || pe.Code != pgerr.UniqueViolation {
		t.Errorf("error %v (%T), want a *sqlitex.ConstraintError over 23505", err, err)
	}
	if got := spRows(t, conn); got != "1,2" {
		t.Errorf("after the failed statement: %q, want 1,2", got)
	}
	noSavepoint("after a statement that failed")
	if tag, err := insert("INSERT INTO sp VALUES (5)"); err != nil || tag != "INSERT 0 1" {
		t.Fatalf("insert after the failure: %q, %v", tag, err)
	}
	mustRun(t, s, "ROLLBACK")
}

// stmtRollback drops what the catalog Tx cached, so a catalog row written inside the savepoint is gone.
func TestStatementRollbackInvalidatesCatalog(t *testing.T) {
	ctx := context.Background()
	s := open(t, nil)
	mustRun(t, s, "BEGIN")
	if _, err := s.writer(ctx); err != nil {
		t.Fatal(err)
	}
	nsOID := func() uint32 {
		t.Helper()
		ns, err := s.ctx.Snapshot.NamespaceByName(ctx, "dml_sp_ns")
		if err != nil {
			t.Fatal(err)
		}
		if ns == nil {
			return 0
		}
		return ns.OID
	}
	if err := s.stmtSavepoint(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ctx.InsertNamespace(ctx, "dml_sp_ns", 10); err != nil {
		t.Fatal(err)
	}
	if nsOID() == 0 {
		t.Fatal("the Tx does not see the namespace it wrote")
	}
	if err := s.stmtRollback(ctx); err != nil {
		t.Fatal(err)
	}
	if got := nsOID(); got != 0 {
		t.Errorf("the Tx still sees the namespace after stmtRollback: %d", got)
	}
	mustRun(t, s, "ROLLBACK")
}

// An INSERT, UPDATE and DELETE of a catalog table reach the plan stage: a read-only transaction refuses
// them with 25006, before the rewriter's 0A000, and otherwise that 0A000 is what is left.
func TestDMLThroughSimple(t *testing.T) {
	s := open(t, nil)
	stmts := []struct{ sql, tag string }{
		{"INSERT INTO pg_am (amname) VALUES ('x')", "INSERT"}, {"UPDATE pg_am SET amname = 'x'", "UPDATE"}, {"DELETE FROM pg_am", "DELETE"},
	}
	for _, c := range stmts {
		_, err := run(s, c.sql)
		wantErr(t, err, pgerr.FeatureNotSupported, "a change to the system catalog pg_am is not supported in pqlite yet")
	}
	mustRun(t, s, "SET default_transaction_read_only = on")
	for _, c := range stmts {
		_, err := run(s, c.sql)
		wantErr(t, err, pgerr.ReadOnlySqlTransaction, "cannot execute "+c.tag+" in a read-only transaction")
	}
	_, err := run(s, "INSERT INTO nosuch VALUES (1)") // analysis comes first
	wantErr(t, err, pgerr.UndefinedTable, `relation "nosuch" does not exist`)
}

// A MERGE is analysed first, and runs through PREPARE and EXECUTE; a read-only transaction refuses it with 25006 and the
// tag MERGE before that.
func TestMergeThroughSimple(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE mg_t (a integer)")
	mustRun(t, s, "INSERT INTO mg_t VALUES (1), (2)")
	const merge = "MERGE INTO mg_t t USING (SELECT 1 AS x) s ON t.a = s.x WHEN MATCHED THEN DELETE"
	_, err := run(s, "MERGE INTO nosuch t USING (SELECT 1 AS x) s ON true WHEN MATCHED THEN DELETE")
	wantErr(t, err, pgerr.UndefinedTable, `relation "nosuch" does not exist`)
	mustRun(t, s, "PREPARE mg AS "+merge)
	got, err := run(s, "EXECUTE mg")
	if err != nil || len(got.tags) != 1 || got.tags[0] != "MERGE 1" {
		t.Fatalf("EXECUTE mg: tags %v, %v, want MERGE 1", got.tags, err)
	}
	if got, err = run(s, "EXECUTE mg"); err != nil || got.tags[0] != "MERGE 0" {
		t.Fatalf("EXECUTE mg again: tags %v, %v, want MERGE 0", got.tags, err)
	}
	mustRun(t, s, "SET default_transaction_read_only = on")
	_, err = run(s, merge)
	wantErr(t, err, pgerr.ReadOnlySqlTransaction, "cannot execute MERGE in a read-only transaction")
}

// INSERT answers INSERT 0 n with the number of rows it inserted, also for a source that has none.
func TestInsertTag(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE ins_tag (a integer, b text DEFAULT 'x')")
	for _, c := range []struct{ sql, tag string }{
		{"INSERT INTO ins_tag VALUES (1), (2), (3)", "INSERT 0 3"},
		{"INSERT INTO ins_tag (a) VALUES (4)", "INSERT 0 1"},
		{"INSERT INTO ins_tag DEFAULT VALUES", "INSERT 0 1"},
		{"INSERT INTO ins_tag SELECT a, b FROM ins_tag WHERE a > 100", "INSERT 0 0"},
		{"INSERT INTO ins_tag SELECT a, b FROM ins_tag WHERE a < 3", "INSERT 0 2"},
	} {
		c2, err := run(s, c.sql)
		if err != nil || len(c2.tags) != 1 || c2.tags[0] != c.tag {
			t.Errorf("%s: tags %v, %v, want %s", c.sql, c2.tags, err, c.tag)
		}
	}
	if c := mustRun(t, s, "SELECT count(*) FROM ins_tag"); c.sets[0].rows[0][0] != "7" {
		t.Errorf("count after the inserts: %v, want 7", c.sets[0].rows)
	}
}

// A serial default draws nextval inside the INSERT, on the writer, and the tag counts only the rows of the
// outer statement, not the writes of the sequence row (sqlite3_changes, spike S2).
func TestInsertSerialNextval(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE ins_ser (id serial, n text)")
	mustRun(t, s, "CREATE TABLE ins_src (n text)")
	mustRun(t, s, "INSERT INTO ins_src VALUES ('p'), ('q'), ('r')")
	for _, c := range []struct{ sql, tag, last string }{
		{"INSERT INTO ins_ser (n) VALUES ('a'), ('b')", "INSERT 0 2", "2"},
		{"INSERT INTO ins_ser VALUES (DEFAULT, 'c')", "INSERT 0 1", "3"},
		{"INSERT INTO ins_ser (n) SELECT n FROM ins_src", "INSERT 0 3", "6"},
	} {
		got, err := run(s, c.sql)
		if err != nil || len(got.tags) != 1 || got.tags[0] != c.tag {
			t.Fatalf("%s: tags %v, %v, want %s", c.sql, got.tags, err, c.tag)
		}
		if v := mustRun(t, s, "SELECT currval('ins_ser_id_seq')").sets[0].rows[0][0]; v != c.last {
			t.Errorf("%s: currval %s, want %s", c.sql, v, c.last)
		}
	}
	rows := mustRun(t, s, "SELECT id, n FROM ins_ser ORDER BY id").sets[0].rows
	if len(rows) != 6 || rows[0][0] != "1" || rows[5][0] != "6" || rows[5][1] != "r" {
		t.Errorf("rows %v, want ids 1 to 6", rows)
	}
}

// A decimal default is folded to a constant of the column's type before it is emitted.
func TestInsertFoldedDefault(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE ins_fl (a float8 DEFAULT 1.5, b integer, c integer DEFAULT 2.7::float8)")
	for _, sql := range []string{"INSERT INTO ins_fl (b) VALUES (1)", "INSERT INTO ins_fl VALUES (DEFAULT, 2, DEFAULT), (0.25, 3, 9)"} {
		if _, err := run(s, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	rows := mustRun(t, s, "SELECT a, b, c FROM ins_fl ORDER BY b").sets[0].rows
	if got := fmt.Sprint(rows); got != "[[1.5 1 3] [1.5 2 3] [0.25 3 9]]" {
		t.Errorf("rows %s, want [[1.5 1 3] [1.5 2 3] [0.25 3 9]]", got)
	}
}

// INSERT refuses a sequence (CheckValidResultRel, 42809) and a catalog table (0A000), and writes nothing.
func TestInsertRefusals(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE SEQUENCE ins_sq")
	_, err := run(s, "INSERT INTO ins_sq VALUES (100, 0, false)")
	wantErr(t, err, pgerr.WrongObjectType, `cannot change sequence "ins_sq"`)
	_, err = run(s, "INSERT INTO ins_sq VALUES (100, 0, false, 1)") // an analyzer error comes first
	wantErr(t, err, pgerr.SyntaxError, "INSERT has more expressions than target columns")
	_, err = run(s, "INSERT INTO pg_am (amname) VALUES ('ins_x')")
	wantErr(t, err, pgerr.FeatureNotSupported, "a change to the system catalog pg_am is not supported in pqlite yet")
	if got := mustRun(t, s, "SELECT count(*) FROM pg_am WHERE amname = 'ins_x'").sets[0].rows[0][0]; got != "0" {
		t.Errorf("pg_am rows named ins_x: %s, want 0", got)
	}
}

// The source of an INSERT sets the order and the number of the nextval draws, and a subquery on the target
// sees the table as it was before the statement.
func TestInsertSourceOrder(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE ins_o (id serial, n text)")
	mustRun(t, s, "CREATE TABLE ins_osrc (n text)")
	mustRun(t, s, "INSERT INTO ins_osrc VALUES ('c'), ('a'), ('d'), ('b')")
	rows := func() string {
		return fmt.Sprint(mustRun(t, s, "SELECT id, n FROM ins_o ORDER BY id").sets[0].rows)
	}
	mustRun(t, s, "INSERT INTO ins_o (n) SELECT n FROM ins_osrc ORDER BY n")
	if got := rows(); got != "[[1 a] [2 b] [3 c] [4 d]]" {
		t.Errorf("ORDER BY source: %s, want ids in the order of n", got)
	}
	c := mustRun(t, s, "INSERT INTO ins_o (n) SELECT n FROM ins_osrc ORDER BY n LIMIT 2")
	if c.tags[0] != "INSERT 0 2" {
		t.Errorf("LIMIT source tag %s, want INSERT 0 2", c.tags[0])
	}
	if got := mustRun(t, s, "SELECT currval('ins_o_id_seq')").sets[0].rows[0][0]; got != "6" {
		t.Errorf("currval after a LIMIT 2 source: %s, want 6 (two draws, not four)", got)
	}
	mustRun(t, s, "INSERT INTO ins_o (id, n) VALUES ((SELECT count(*) FROM ins_o), 'x'), ((SELECT count(*) FROM ins_o), 'y')")
	got := fmt.Sprint(mustRun(t, s, "SELECT id, n FROM ins_o WHERE n IN ('x', 'y') ORDER BY n").sets[0].rows)
	if got != "[[6 x] [6 y]]" {
		t.Errorf("subquery on the target: %s, want both rows to see 6 rows", got)
	}
}

// UPDATE and DELETE answer UPDATE n and DELETE n with the number of rows they changed, a row that
// UPDATE ... FROM matches twice counted once, as PostgreSQL does.
func TestUpdateDeleteTags(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE ud_t (a integer, b text DEFAULT 'dflt', c bigint)")
	mustRun(t, s, "CREATE TABLE ud_u (k integer, v text)")
	mustRun(t, s, "INSERT INTO ud_t VALUES (1, 'one', 10), (2, 'two', 20), (3, 'three', 30), (4, 'four', 40), (5, 'five', 50)")
	mustRun(t, s, "INSERT INTO ud_u VALUES (1, 'uno'), (1, 'eins'), (3, 'tres')")
	for _, c := range []struct{ sql, tag string }{
		{"UPDATE ud_t SET c = c + 1 WHERE a > 100", "UPDATE 0"},
		{"UPDATE ud_t SET c = c + 1 WHERE a <= 2", "UPDATE 2"},
		{"UPDATE ud_t SET b = DEFAULT", "UPDATE 5"},
		{"UPDATE ud_t SET (b, c) = ('p', -1) WHERE a = 5", "UPDATE 1"},
		// Row 1 of ud_t matches two rows of ud_u, and is updated once.
		{"UPDATE ud_t t SET b = u.v FROM ud_u u WHERE u.k = t.a AND t.a = 1", "UPDATE 1"},
		{"UPDATE ud_t t SET b = u.v FROM ud_u u WHERE u.k = t.a", "UPDATE 2"},
		{"DELETE FROM ud_t WHERE a > 100", "DELETE 0"},
		// Row 1 of ud_t matches two rows of ud_u, and is deleted once.
		{"DELETE FROM ud_t t USING ud_u u WHERE u.k = t.a", "DELETE 2"},
		{"DELETE FROM ud_t WHERE a IN (SELECT a FROM ud_t WHERE a >= 4)", "DELETE 2"},
		{"DELETE FROM ud_t", "DELETE 1"},
		{"DELETE FROM ud_t", "DELETE 0"},
	} {
		got, err := run(s, c.sql)
		if err != nil || len(got.tags) != 1 || got.tags[0] != c.tag {
			t.Errorf("%s: tags %v, %v, want %s", c.sql, got.tags, err, c.tag)
		}
	}
	mustRun(t, s, "INSERT INTO ud_t VALUES (1, 'one', 10), (2, 'two', 20), (3, 'three', 30)")
	mustRun(t, s, "DELETE FROM ud_t t USING ud_u u WHERE u.k = t.a")
	if got := fmt.Sprint(mustRun(t, s, "SELECT a, b, c FROM ud_t").sets[0].rows); got != "[[2 two 20]]" {
		t.Errorf("rows after DELETE ... USING: %s, want [[2 two 20]]", got)
	}
	mustRun(t, s, "INSERT INTO ud_t VALUES (1, 'one', 10), (3, 'three', 30)")
	mustRun(t, s, "UPDATE ud_t t SET b = 'x' || t.a, c = t.c * 2 FROM ud_u u WHERE u.k = t.a")
	if got := fmt.Sprint(mustRun(t, s, "SELECT a, b, c FROM ud_t ORDER BY a").sets[0].rows); got != "[[1 x1 20] [2 two 20] [3 x3 60]]" {
		t.Errorf("rows after UPDATE ... FROM: %s, want [[1 x1 20] [2 two 20] [3 x3 60]]", got)
	}
}

// UPDATE and DELETE refuse a sequence (CheckValidResultRel, 42809) and a catalog table (0A000), and change
// nothing; an error of the analyzer comes first.
func TestUpdateDeleteRefusals(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE SEQUENCE ud_sq")
	mustRun(t, s, "CREATE TABLE ud_r (a integer)")
	mustRun(t, s, "INSERT INTO ud_r VALUES (1)")
	// RETURNING does not change which refusal comes (m4).
	for _, sql := range []string{"UPDATE ud_sq SET last_value = 100", "DELETE FROM ud_sq",
		"UPDATE ud_sq SET last_value = 100 RETURNING last_value", "DELETE FROM ud_sq RETURNING 1"} {
		_, err := run(s, sql)
		wantErr(t, err, pgerr.WrongObjectType, `cannot change sequence "ud_sq"`)
	}
	_, err := run(s, "UPDATE ud_sq SET nosuch = 100") // an analyzer error comes first
	wantErr(t, err, pgerr.UndefinedColumn, `column "nosuch" of relation "ud_sq" does not exist`)
	for _, sql := range []string{"UPDATE pg_am SET amname = 'ud_x'", "DELETE FROM pg_am"} {
		_, err := run(s, sql)
		wantErr(t, err, pgerr.FeatureNotSupported, "a change to the system catalog pg_am is not supported in pqlite yet")
	}
	if got := mustRun(t, s, "SELECT count(*) FROM pg_am").sets[0].rows[0][0]; got == "0" {
		t.Errorf("pg_am lost its rows")
	}
	if got := fmt.Sprint(mustRun(t, s, "SELECT a FROM ud_r").sets[0].rows); got != "[[1]]" {
		t.Errorf("ud_r after the refusals: %s, want [[1]]", got)
	}
}

// A scalar subquery that returns two rows is 21000 in the SET list and in the WHERE condition, and the
// statement changes nothing.
func TestUpdateDeleteSubqueryRows(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE ud_s (a integer, b text)")
	mustRun(t, s, "CREATE TABLE ud_w (k integer)")
	mustRun(t, s, "INSERT INTO ud_s VALUES (1, 'one'), (2, 'two')")
	mustRun(t, s, "INSERT INTO ud_w VALUES (1), (1), (2)")
	const msg = "more than one row returned by a subquery used as an expression"
	for _, sql := range []string{
		"UPDATE ud_s SET b = 'x' || (SELECT k FROM ud_w WHERE k = ud_s.a)",
		"UPDATE ud_s SET b = 'x' WHERE a = (SELECT k FROM ud_w WHERE k = 1)",
		"DELETE FROM ud_s WHERE a = (SELECT k FROM ud_w WHERE k = 1)",
	} {
		_, err := run(s, sql)
		wantErr(t, err, pgerr.CardinalityViolation, msg)
	}
	if got := fmt.Sprint(mustRun(t, s, "SELECT a, b FROM ud_s ORDER BY a").sets[0].rows); got != "[[1 one] [2 two]]" {
		t.Errorf("rows after the failed statements: %s, want them unchanged", got)
	}
}

// A CHECK added NOT VALID is checked on every UPDATE of a row, also when the statement sets another
// column (R10), while a row that nothing updates stays as it is. The message is the generic one until Part E.
func TestUpdateAllChecks(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE ud_ck (a integer, b integer)")
	mustRun(t, s, "INSERT INTO ud_ck VALUES (1, -5), (2, 7)")
	mustRun(t, s, "ALTER TABLE ud_ck ADD CONSTRAINT k CHECK (b > 0) NOT VALID")
	_, err := run(s, "UPDATE ud_ck SET a = 10 WHERE a = 1")
	var pe *pgerr.Error
	if !errors.As(err, &pe) || pe.Code != pgerr.CheckViolation {
		t.Fatalf("UPDATE of another column of the violating row: %v, want %s", err, pgerr.CheckViolation)
	}
	if got := fmt.Sprint(mustRun(t, s, "SELECT a, b FROM ud_ck ORDER BY a").sets[0].rows); got != "[[1 -5] [2 7]]" {
		t.Errorf("rows after the failed UPDATE: %s, want them unchanged", got)
	}
	if c := mustRun(t, s, "UPDATE ud_ck SET a = 20 WHERE a = 2"); c.tags[0] != "UPDATE 1" {
		t.Errorf("UPDATE of a row that satisfies the CHECK: %v, want UPDATE 1", c.tags)
	}
	if c := mustRun(t, s, "UPDATE ud_ck SET b = 3 WHERE a = 1"); c.tags[0] != "UPDATE 1" {
		t.Errorf("UPDATE that repairs the row: %v, want UPDATE 1", c.tags)
	}
}

// A sub-select of the SET list that reads the target sees the table as the statement found it, not the rows
// that the statement has already changed (R20); one that reads another table, and a WHERE that reads the
// target, are not affected.
func TestUpdateSubqueryOnTarget(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE ud_g (id integer, g integer, a integer)")
	mustRun(t, s, "INSERT INTO ud_g VALUES (1, 1, 1), (2, 1, 2), (3, 1, 3), (4, 2, 10), (5, 2, 20)")
	rows := func() string {
		got := ""
		for _, r := range mustRun(t, s, "SELECT a FROM ud_g ORDER BY id").sets[0].rows {
			got += "," + r[0]
		}
		return got[1:]
	}
	if c := mustRun(t, s, "UPDATE ud_g SET a = (SELECT sum(a) FROM ud_g u2 WHERE u2.g = ud_g.g)"); c.tags[0] != "UPDATE 5" {
		t.Errorf("tag %v, want UPDATE 5", c.tags)
	}
	if got := rows(); got != "6,6,6,30,30" {
		t.Errorf("a after the UPDATE: %s, want 6,6,6,30,30", got)
	}
	// The values are computed before the first row changes, also with a WHERE and a FROM.
	mustRun(t, s, "UPDATE ud_g SET a = id")
	if c := mustRun(t, s, "UPDATE ud_g x SET a = (SELECT max(a) FROM ud_g) + y.id FROM ud_g y WHERE y.id = x.id AND x.id <= 3"); c.tags[0] != "UPDATE 3" {
		t.Errorf("tag %v, want UPDATE 3", c.tags)
	}
	if got := rows(); got != "6,7,8,4,5" {
		t.Errorf("a after the UPDATE ... FROM: %s, want 6,7,8,4,5", got)
	}
	mustRun(t, s, "CREATE TABLE ud_m (a integer)")
	mustRun(t, s, "INSERT INTO ud_m VALUES (1), (2), (3)")
	if c := mustRun(t, s, "UPDATE ud_m SET a = a + 1 WHERE a = (SELECT min(a) FROM ud_m)"); c.tags[0] != "UPDATE 1" {
		t.Errorf("tag %v, want UPDATE 1", c.tags)
	}
	if got := fmt.Sprint(mustRun(t, s, "SELECT a FROM ud_m ORDER BY a").sets[0].rows); got != "[[2] [2] [3]]" {
		t.Errorf("a after the WHERE subquery: %s, want [[2] [2] [3]]", got)
	}
}

// The SET list is evaluated in column order, whatever the order of the statement, so that nextval draws
// follow the columns (rewriteTargetListIU sorts it), also when R20 computes the values first.
func TestUpdateSetOrder(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE SEQUENCE ud_os")
	mustRun(t, s, "CREATE TABLE ud_ot (a integer, b integer, c integer)")
	mustRun(t, s, "INSERT INTO ud_ot VALUES (0, 0, 0)")
	mustRun(t, s, "UPDATE ud_ot SET b = nextval('ud_os'), a = nextval('ud_os'), c = (SELECT count(*) FROM ud_ot)")
	if got := fmt.Sprint(mustRun(t, s, "SELECT a, b, c FROM ud_ot").sets[0].rows); got != "[[1 2 1]]" {
		t.Errorf("a, b, c after the UPDATE: %s, want [[1 2 1]]", got)
	}
}

// returned runs a statement with RETURNING and gives the rows it sends, as one string, and its tag.
func returned(t *testing.T, s *Session, sql string) (rows, tag string) {
	t.Helper()
	c := mustRun(t, s, sql)
	if len(c.sets) != 1 || len(c.tags) != 1 {
		t.Fatalf("%s: %d result sets and %d tags, want one of each", sql, len(c.sets), len(c.tags))
	}
	return fmt.Sprint(c.sets[0].rows), c.tags[0]
}

// TestReturningRows: the rows and the tag of each form of RETURNING (plan WP2.6 Part D): the native RETURNING of
// SQLite for an INSERT, an UPDATE without FROM and a DELETE without USING, and the worklist for UPDATE ... FROM
// and DELETE ... USING.
func TestReturningRows(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE rr_t (id serial, a integer, b text DEFAULT 'd')")
	mustRun(t, s, "CREATE TABLE rr_u (k integer, v text)")
	mustRun(t, s, "INSERT INTO rr_u VALUES (11, 'eleven'), (12, 'twelve'), (13, 'thirteen')")
	mustRun(t, s, "CREATE TABLE rr_d (id serial, a integer, b text DEFAULT 'd')")
	for _, c := range []struct{ sql, rows, tag string }{
		{"INSERT INTO rr_t (a, b) VALUES (1, 'one') RETURNING *", "[[1 1 one]]", "INSERT 0 1"},
		{"INSERT INTO rr_t (a) VALUES (2), (3) RETURNING id, a, b, upper(b) AS ub", "[[2 2 d D] [3 3 d D]]", "INSERT 0 2"},
		{"INSERT INTO rr_t (a, b) SELECT a + 10, b || '+' FROM rr_t WHERE a <= 2 RETURNING id, a, b", "[[4 11 one+] [5 12 d+]]", "INSERT 0 2"},
		{"INSERT INTO rr_t (a) SELECT 99 WHERE false RETURNING *", "[]", "INSERT 0 0"},
		// A sub-select over the target gives the count before the statement (R21).
		{"INSERT INTO rr_t (a) VALUES (5) RETURNING (SELECT count(*) FROM rr_t) AS before_count", "[[5]]", "INSERT 0 1"},
		{"INSERT INTO rr_t (a) VALUES (6), (7) RETURNING id, (SELECT count(*) FROM rr_t), 5 IN (SELECT a FROM rr_t)", "[[7 6 t] [8 6 t]]", "INSERT 0 2"},
		{"UPDATE rr_t SET b = 'upd' WHERE a = 1 RETURNING id, a, b", "[[1 1 upd]]", "UPDATE 1"},
		{"UPDATE rr_t SET a = a + 100 WHERE a BETWEEN 2 AND 3 RETURNING a, b", "[[102 d] [103 d]]", "UPDATE 2"},
		{"UPDATE rr_t SET a = a WHERE false RETURNING *", "[]", "UPDATE 0"},
		// The SET list reads the target (R20): the values are those of the start of the statement.
		{"UPDATE rr_t SET a = (SELECT count(*) FROM rr_t) WHERE id <= 2 RETURNING id, a", "[[1 8] [2 8]]", "UPDATE 2"},
		{"UPDATE rr_t SET a = a + 1 WHERE id = 3 RETURNING (SELECT sum(a) FROM rr_t), a", "[[160 104]]", "UPDATE 1"},
		{"DELETE FROM rr_t WHERE id >= 7 RETURNING id, (SELECT count(*) FROM rr_t) AS n", "[[7 8] [8 8]]", "DELETE 2"},
		{"DELETE FROM rr_t WHERE false RETURNING *", "[]", "DELETE 0"},
		{"DELETE FROM rr_t WHERE id = 6 RETURNING *", "[[6 5 d]]", "DELETE 1"},
		{"SELECT id, a, b FROM rr_t ORDER BY id", "[[1 8 upd] [2 8 d] [3 104 d] [4 11 one+] [5 12 d+]]", "SELECT 5"},
		// A sub-select over another table stays in the RETURNING of SQLite, and sees the returned row as written (an
		// UPDATE) or as it was (a DELETE).
		{"UPDATE rr_t SET a = a + 1 WHERE id IN (4, 5) RETURNING id, (SELECT v FROM rr_u WHERE k = rr_t.a)", "[[4 twelve] [5 thirteen]]", "UPDATE 2"},
		{"DELETE FROM rr_t WHERE id IN (4, 5) RETURNING id, (SELECT v FROM rr_u WHERE k = rr_t.a)", "[[4 twelve] [5 thirteen]]", "DELETE 2"},
		{"SELECT id FROM rr_t ORDER BY id", "[[1] [2] [3]]", "SELECT 3"},
		{"INSERT INTO rr_d DEFAULT VALUES RETURNING *", "[[1  d]]", "INSERT 0 1"},
	} {
		got, tag := returned(t, s, c.sql)
		if got != c.rows || tag != c.tag {
			t.Errorf("%s:\n got %s, %s\nwant %s, %s", c.sql, got, tag, c.rows, c.tag)
		}
	}
}

// TestReturningFrom: UPDATE ... FROM and DELETE ... USING with RETURNING. A target row that the join matches
// twice is changed and returned once, a FROM column can be returned, and a volatile SET draws once for each
// row of the join (ExecUpdate then ignores the later updates of a target row).
func TestReturningFrom(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE rf_t (id serial, a integer, b text)")
	mustRun(t, s, "CREATE TABLE rf_u (k integer, v text)")
	mustRun(t, s, "CREATE SEQUENCE rf_sq START 10")
	mustRun(t, s, "INSERT INTO rf_t (a, b) VALUES (1, 'x'), (2, 'y'), (3, 'z')")
	mustRun(t, s, "INSERT INTO rf_u VALUES (1, 'g1'), (1, 'g1b'), (2, 'g2'), (4, 'g4')")
	for _, c := range []struct{ sql, rows, tag string }{
		{"UPDATE rf_t t SET b = 'set' FROM rf_u u WHERE u.k = t.a RETURNING t.id, t.a, t.b, u.k", "[[1 1 set 1] [2 2 set 2]]", "UPDATE 2"},
		{"UPDATE rf_t t SET b = u.v || t.b FROM rf_u u WHERE u.k = t.a AND u.v <> 'g1b' RETURNING t.id, t.b, upper(u.v), u.k + 1",
			"[[1 g1set G1 2] [2 g2set G2 3]]", "UPDATE 2"},
		{"UPDATE rf_t t SET b = 'none' FROM rf_u u WHERE u.k = t.a AND u.k > 100 RETURNING *", "[]", "UPDATE 0"},
		// The sub-select of the SET list reads the target (R20).
		{"UPDATE rf_t t SET a = (SELECT max(a) FROM rf_t) + u.k FROM rf_u u WHERE u.k = t.a AND u.v <> 'g1b' RETURNING t.id, t.a, u.v",
			"[[1 4 g1] [2 5 g2]]", "UPDATE 2"},
		{"UPDATE rf_t t SET a = nextval('rf_sq')::integer FROM rf_u u WHERE u.k = t.id RETURNING t.id, t.a, u.k",
			"[[1 10 1] [2 12 2]]", "UPDATE 2"},
		{"SELECT nextval('rf_sq')", "[[13]]", "SELECT 1"},
		{"DELETE FROM rf_t t USING rf_u u WHERE u.k = t.id AND u.v <> 'g1b' RETURNING t.id, t.a, u.v, u.k * 2", "[[1 10 g1 2] [2 12 g2 4]]", "DELETE 2"},
		{"DELETE FROM rf_t t USING rf_u u WHERE u.k = t.id RETURNING *", "[]", "DELETE 0"},
		{"SELECT id, a, b FROM rf_t ORDER BY id", "[[3 3 z]]", "SELECT 1"},
		// The sub-select reads the target and not the returned row: the test expression may use it (R21).
		{"INSERT INTO rf_t (a) VALUES (1) RETURNING a IN (SELECT a FROM rf_t)", "[[f]]", "INSERT 0 1"},
		{"INSERT INTO rf_t (a) VALUES (3) RETURNING a IN (SELECT a FROM rf_t), a < ALL (SELECT a FROM rf_t WHERE a > 3)", "[[t t]]", "INSERT 0 1"},
		// A sub-select over the target in a statement with a worklist is evaluated before the worklist (R21): it
		// counts the rows as they were.
		{"UPDATE rf_t t SET b = 'x' FROM rf_u u WHERE u.k = t.a RETURNING (SELECT count(*) FROM rf_t)", "[[3]]", "UPDATE 1"},
	} {
		got, tag := returned(t, s, c.sql)
		if got != c.rows || tag != c.tag {
			t.Errorf("%s:\n got %s, %s\nwant %s, %s", c.sql, got, tag, c.rows, c.tag)
		}
	}
	// The temporary worklist is gone after the statements, and after one that fails.
	_, err := run(s, "UPDATE rf_t t SET a = 1 / (u.k - 4) FROM rf_u u WHERE u.k = t.id + 1 RETURNING t.a")
	wantErr(t, err, pgerr.DivisionByZero, "division by zero")
	if got := fmt.Sprint(mustRun(t, s, "SELECT count(*) FROM rf_t").sets[0].rows); got != "[[3]]" {
		t.Errorf("rows after the failed UPDATE: %s, want [[3]]", got)
	}
	if got, tag := returned(t, s, "UPDATE rf_t t SET b = 'again' FROM rf_u u WHERE u.k = t.a RETURNING t.id, u.k"); got != "[[4 1]]" || tag != "UPDATE 1" {
		t.Errorf("UPDATE after the failed one: %s, %s, want [[4 1]], UPDATE 1", got, tag)
	}
}

// TestUpdateFromVolatile: an UPDATE ... FROM without RETURNING whose SET draws from a sequence draws once for
// each row of the join, as PostgreSQL does, and the join row that finds a target row again is dropped.
func TestUpdateFromVolatile(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE SEQUENCE uv_s")
	mustRun(t, s, "CREATE TABLE uv_t (a integer)")
	mustRun(t, s, "CREATE TABLE uv_u (k integer)")
	mustRun(t, s, "INSERT INTO uv_t VALUES (1), (2)")
	mustRun(t, s, "INSERT INTO uv_u VALUES (1), (1), (2)")
	if c := mustRun(t, s, "UPDATE uv_t SET a = nextval('uv_s') FROM uv_u WHERE uv_u.k = uv_t.a"); len(c.sets) != 0 || fmt.Sprint(c.tags) != "[UPDATE 2]" {
		t.Errorf("UPDATE: %d result sets, tags %v, want none and [UPDATE 2]", len(c.sets), c.tags)
	}
	if got := fmt.Sprint(mustRun(t, s, "SELECT a FROM uv_t ORDER BY a").sets[0].rows); got != "[[1] [3]]" {
		t.Errorf("a after the UPDATE: %s, want [[1] [3]]", got)
	}
	if got := fmt.Sprint(mustRun(t, s, "SELECT nextval('uv_s')").sets[0].rows); got != "[[4]]" {
		t.Errorf("nextval after the UPDATE: %s, want [[4]]", got)
	}
}

// TestReturningInitPlan: a sub-select of RETURNING over the target is evaluated when the statement uses its value
// (R21): a statement that writes no row raises nothing, and one that writes a row finds the second row of a scalar
// sub-select (21000).
func TestReturningInitPlan(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE ip_t (a integer)")
	mustRun(t, s, "INSERT INTO ip_t VALUES (1), (2)")
	for _, c := range []struct{ sql, rows, tag string }{
		{"DELETE FROM ip_t WHERE false RETURNING (SELECT a FROM ip_t)", "[]", "DELETE 0"},
		{"INSERT INTO ip_t SELECT 1 WHERE false RETURNING (SELECT a FROM ip_t)", "[]", "INSERT 0 0"},
		{"UPDATE ip_t SET a = a WHERE false RETURNING (SELECT a FROM ip_t)", "[]", "UPDATE 0"},
		{"DELETE FROM ip_t WHERE a = 1 RETURNING EXISTS (SELECT a FROM ip_t WHERE a = 2), (SELECT a FROM ip_t WHERE a = 2)", "[[t 2]]", "DELETE 1"},
	} {
		got, tag := returned(t, s, c.sql)
		if got != c.rows || tag != c.tag {
			t.Errorf("%s:\n got %s, %s\nwant %s, %s", c.sql, got, tag, c.rows, c.tag)
		}
	}
	mustRun(t, s, "INSERT INTO ip_t VALUES (1)")
	c, err := run(s, "DELETE FROM ip_t WHERE a = 1 RETURNING (SELECT a FROM ip_t)")
	wantErr(t, err, pgerr.CardinalityViolation, "more than one row returned by a subquery used as an expression")
	if len(c.sets) != 0 {
		t.Errorf("a failed DELETE sent %d result sets, want none", len(c.sets))
	}
	if got := fmt.Sprint(mustRun(t, s, "SELECT count(*) FROM ip_t").sets[0].rows); got != "[[2]]" {
		t.Errorf("rows after the failed DELETE: %s, want [[2]]", got)
	}
}

// TestReturningFailure: PostgreSQL runs an INSERT, UPDATE or DELETE with RETURNING to the end before it sends a
// row or the RowDescription (FillPortalStore, pquery.c:764), so a statement that fails sends the error alone.
func TestReturningFailure(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE fp (id integer PRIMARY KEY)")
	mustRun(t, s, "CREATE TABLE fc (pid integer REFERENCES fp)")
	mustRun(t, s, "CREATE TABLE fk (id integer)")
	mustRun(t, s, "INSERT INTO fp VALUES (1)")
	mustRun(t, s, "INSERT INTO fc VALUES (1)")
	mustRun(t, s, "INSERT INTO fk VALUES (1)")
	for _, c := range []struct{ sql, code string }{
		{"DELETE FROM fp USING fk WHERE fk.id = fp.id RETURNING fp.id, fk.id", pgerr.ForeignKeyViolation},
		{"DELETE FROM fp WHERE id = 1 RETURNING id", pgerr.ForeignKeyViolation},
		{"INSERT INTO fp VALUES (1) RETURNING id", pgerr.UniqueViolation},
	} {
		got, err := run(s, c.sql)
		if err == nil {
			t.Errorf("%s: no error, want %s", c.sql, c.code)
			continue
		}
		var pe *pgerr.Error
		if !errors.As(err, &pe) || pe.Code != c.code {
			t.Errorf("%s: error %v, want %s", c.sql, err, c.code)
		}
		if len(got.sets) != 0 || len(got.tags) != 0 {
			t.Errorf("%s: sent %d result sets and tags %v before the error, want nothing", c.sql, len(got.sets), got.tags)
		}
	}
}
