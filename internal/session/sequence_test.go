package session

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/LeanFoundry/pqlite/internal/sqlitex"
)

// seqStep is one statement of a sequence test: the rows it returns, or the error it fails with.
type seqStep struct {
	sql    string
	rows   []string
	code   string // an error: its SQLSTATE, message, DETAIL and position (0 for none)
	msg    string
	detail string
	pos    int
}

// runSteps runs the steps in order on s and checks each.
func runSteps(t *testing.T, s *Session, steps []seqStep) {
	t.Helper()
	for _, st := range steps {
		c, err := run(s, st.sql)
		if st.code != "" {
			pe := wantErr(t, err, st.code, st.msg)
			if pe.Detail != st.detail || pe.Position != st.pos {
				t.Errorf("%s: detail %q position %d, want %q %d", st.sql, pe.Detail, pe.Position, st.detail, st.pos)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %v", st.sql, err)
			continue
		}
		var got []string
		if len(c.sets) > 0 {
			for i, r := range c.sets[len(c.sets)-1].rows {
				for j, null := range c.sets[len(c.sets)-1].nils[i] {
					if null {
						r[j] = "<null>"
					}
				}
				got = append(got, strings.Join(r, "|"))
			}
		}
		if strings.Join(got, ";") != strings.Join(st.rows, ";") {
			t.Errorf("%s = %v, want %v", st.sql, got, st.rows)
		}
	}
}

// The statements of tests/golden/ddl/sequence.sql that a sequence function or a sequence in
// the transaction decide, with the results the golden records from PostgreSQL 18.7.
func TestNextvalCurrvalSetval(t *testing.T) {
	s := open(t, nil)
	runSteps(t, s, []seqStep{
		{sql: "CREATE SEQUENCE ddl_seq_a"},
		{sql: "SELECT nextval('ddl_seq_a'), nextval('ddl_seq_a'), currval('ddl_seq_a'), lastval()", rows: []string{"1|2|2|2"}},
		{sql: "SELECT last_value, is_called FROM ddl_seq_a", rows: []string{"2|t"}},
		{sql: "CREATE SEQUENCE ddl_seq_b AS smallint INCREMENT BY -2 MINVALUE -10 MAXVALUE 10 START WITH 5 CACHE 1 CYCLE"},
		{sql: "SELECT nextval('ddl_seq_b') FROM (VALUES (1), (2), (3), (4), (5), (6), (7), (8), (9), (10), (11), (12)) v(x)",
			rows: []string{"5", "3", "1", "-1", "-3", "-5", "-7", "-9", "10", "8", "6", "4"}},
		{sql: "CREATE SEQUENCE ddl_seq_c MAXVALUE 2"},
		{sql: "SELECT nextval('ddl_seq_c')", rows: []string{"1"}},
		{sql: "SELECT nextval('ddl_seq_c')", rows: []string{"2"}},
		{sql: "SELECT nextval('ddl_seq_c')", code: "2200H", msg: `nextval: reached maximum value of sequence "ddl_seq_c" (2)`},
		{sql: "CREATE SEQUENCE ddl_seq_d AS integer INCREMENT -1"},
		{sql: "SELECT currval('ddl_seq_d')", code: "55000", msg: `currval of sequence "ddl_seq_d" is not yet defined in this session`},
		{sql: "SELECT nextval('ddl_seq_d'), currval('ddl_seq_d'), lastval()", rows: []string{"-1|-1|-1"}},
		// setval
		{sql: "SELECT setval('ddl_seq_a', 100)", rows: []string{"100"}},
		{sql: "SELECT nextval('ddl_seq_a')", rows: []string{"101"}},
		{sql: "SELECT setval('ddl_seq_a', 100, false)", rows: []string{"100"}},
		{sql: "SELECT nextval('ddl_seq_a')", rows: []string{"100"}},
		{sql: "SELECT last_value, is_called FROM ddl_seq_a", rows: []string{"100|t"}},
		{sql: "SELECT setval('ddl_seq_c', 0)", code: "22003", msg: `setval: value 0 is out of bounds for sequence "ddl_seq_c" (1..2)`},
		{sql: "SELECT setval('ddl_seq_c', 3)", code: "22003", msg: `setval: value 3 is out of bounds for sequence "ddl_seq_c" (1..2)`},
		// ALTER SEQUENCE
		{sql: "ALTER SEQUENCE ddl_seq_a INCREMENT BY 10 RESTART WITH 1000"},
		{sql: "SELECT nextval('ddl_seq_a'), nextval('ddl_seq_a')", rows: []string{"1000|1010"}},
		{sql: "ALTER SEQUENCE ddl_seq_a RESTART"},
		{sql: "SELECT nextval('ddl_seq_a')", rows: []string{"1"}},
		{sql: "ALTER SEQUENCE ddl_seq_a MAXVALUE 50 NO CYCLE START 7"},
		// errors
		{sql: "SELECT nextval('ddl_seq_nosuch')", code: "42P01", msg: `relation "ddl_seq_nosuch" does not exist`, pos: 16},
		{sql: "SELECT nextval('pg_class')", code: "42809", msg: `cannot open relation "pg_class"`, detail: "This operation is not supported for tables."},
		{sql: "SELECT currval('ddl_seq_nosuch')", code: "42P01", msg: `relation "ddl_seq_nosuch" does not exist`, pos: 16},
		{sql: "SELECT setval('ddl_seq_nosuch', 1)", code: "42P01", msg: `relation "ddl_seq_nosuch" does not exist`, pos: 15},
	})
}

// A fresh session has no lastval, and one that has seen a sequence dropped has none either.
func TestLastvalNotDefined(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE SEQUENCE ddl_lv")
	runSteps(t, s, []seqStep{
		{sql: "SELECT lastval()", code: "55000", msg: "lastval is not yet defined in this session"},
		{sql: "SELECT nextval('ddl_lv')", rows: []string{"1"}},
		{sql: "SELECT lastval()", rows: []string{"1"}},
		{sql: "DROP SEQUENCE ddl_lv"},
		{sql: "SELECT lastval()", code: "55000", msg: "lastval is not yet defined in this session"},
	})
}

// A read-only transaction may not run nextval or setval (PreventCommandIfReadOnly, utility.c:404).
func TestNextvalReadOnly(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE SEQUENCE ddl_ro")
	mustRun(t, s, "SET default_transaction_read_only = on")
	mustRun(t, s, "BEGIN")
	_, err := run(s, "SELECT nextval('ddl_ro')")
	wantErr(t, err, "25006", "cannot execute nextval() in a read-only transaction")
	mustRun(t, s, "ROLLBACK")
	_, err = run(s, "SELECT setval('ddl_ro', 5)")
	wantErr(t, err, "25006", "cannot execute setval() in a read-only transaction")
}

// A value that nextval or setval took stays taken when the transaction rolls back (R37), and so does a
// value taken by a statement that fails in the implicit transaction of its query string. ALTER SEQUENCE
// that rewrites the sequence is the exception, as in PostgreSQL, where the transaction's new file is
// dropped and the old one comes back: the values taken after the ALTER are lost, those before it stay.
func TestNextvalSurvivesRollback(t *testing.T) {
	s := open(t, nil)
	runSteps(t, s, []seqStep{
		{sql: "CREATE SEQUENCE ddl_rb"},
		{sql: "BEGIN"},
		{sql: "SELECT nextval('ddl_rb'), nextval('ddl_rb')", rows: []string{"1|2"}},
		{sql: "ROLLBACK"},
		{sql: "SELECT nextval('ddl_rb'), currval('ddl_rb')", rows: []string{"3|3"}},
		{sql: "BEGIN"},
		{sql: "SELECT setval('ddl_rb', 50)", rows: []string{"50"}},
		{sql: "ROLLBACK"},
		{sql: "SELECT nextval('ddl_rb')", rows: []string{"51"}},
		{sql: "BEGIN"},
		{sql: "SELECT nextval('ddl_rb')", rows: []string{"52"}},
		{sql: "SELECT 1/0", code: "22012", msg: "division by zero"},
		{sql: "ROLLBACK"},
		{sql: "SELECT nextval('ddl_rb')", rows: []string{"53"}},
		{sql: "SELECT nextval('ddl_rb'), 1/(x-x) FROM (VALUES (1)) v(x)", code: "22012", msg: "division by zero"},
		{sql: "SELECT nextval('ddl_rb')", rows: []string{"55"}},
		{sql: "COMMIT"}, // a warning, no transaction
		{sql: "BEGIN"},
		{sql: "SELECT nextval('ddl_rb')", rows: []string{"56"}},
		{sql: "COMMIT"},
		{sql: "SELECT nextval('ddl_rb')", rows: []string{"57"}},
	})
	// The rewrite: 1 is taken before the ALTER, 100 after it.
	runSteps(t, s, []seqStep{
		{sql: "CREATE SEQUENCE ddl_rw"},
		{sql: "BEGIN"},
		{sql: "SELECT nextval('ddl_rw')", rows: []string{"1"}},
		{sql: "ALTER SEQUENCE ddl_rw RESTART WITH 100"},
		{sql: "SELECT nextval('ddl_rw'), nextval('ddl_rw')", rows: []string{"100|101"}},
		{sql: "ROLLBACK"},
		{sql: "SELECT nextval('ddl_rw')", rows: []string{"2"}},
		// Nothing taken before the ALTER: the sequence is as it was.
		{sql: "CREATE SEQUENCE ddl_rw2"},
		{sql: "BEGIN"},
		{sql: "ALTER SEQUENCE ddl_rw2 RESTART WITH 100"},
		{sql: "SELECT nextval('ddl_rw2')", rows: []string{"100"}},
		{sql: "ROLLBACK"},
		{sql: "SELECT nextval('ddl_rw2')", rows: []string{"1"}},
	})
}

// A sequence that a rolled-back transaction created is gone with its values, whether or not it was
// altered with a rewrite, and the session has no lastval from it. OIDs are never reused (Tx.NewOID), so a
// later sequence has a state of its own.
func TestSequenceCreatedThenRolledBack(t *testing.T) {
	s := open(t, nil)
	runSteps(t, s, []seqStep{
		{sql: "BEGIN"},
		{sql: "CREATE SEQUENCE ddl_seq_tx"},
		{sql: "SELECT nextval('ddl_seq_tx')", rows: []string{"1"}},
		{sql: "ROLLBACK"},
		{sql: "SELECT count(*) FROM pg_class WHERE relname = 'ddl_seq_tx'", rows: []string{"0"}},
		{sql: "SELECT nextval('ddl_seq_tx')", code: "42P01", msg: `relation "ddl_seq_tx" does not exist`, pos: 16},
		{sql: "SELECT lastval()", code: "55000", msg: "lastval is not yet defined in this session"},
		// Created, rewritten by ALTER, used: no row is saved for it.
		{sql: "BEGIN"},
		{sql: "CREATE SEQUENCE ddl_seq_tx3"},
		{sql: "ALTER SEQUENCE ddl_seq_tx3 RESTART WITH 5"},
		{sql: "SELECT nextval('ddl_seq_tx3')", rows: []string{"5"}},
		{sql: "ROLLBACK"},
		{sql: "SELECT nextval('ddl_seq_tx3')", code: "42P01", msg: `relation "ddl_seq_tx3" does not exist`, pos: 16},
		{sql: "SELECT lastval()", code: "55000", msg: "lastval is not yet defined in this session"},
		{sql: "CREATE SEQUENCE ddl_seq_tx2"},
		{sql: "SELECT currval('ddl_seq_tx2')", code: "55000", msg: `currval of sequence "ddl_seq_tx2" is not yet defined in this session`},
		{sql: "SELECT nextval('ddl_seq_tx2')", rows: []string{"1"}},
	})
}

// ALTER SEQUENCE makes the session forget the numbers it cached, rewrite or not (AlterSequence,
// sequence.c:529), and a rollback of a rewrite does not bring them back. The expected values are those of
// PostgreSQL: CACHE 10 takes 1..10 at the first nextval, and the table then says 10.
func TestAlterSequenceForgetsCache(t *testing.T) {
	s := open(t, nil)
	runSteps(t, s, []seqStep{
		{sql: "CREATE SEQUENCE ddl_ac CACHE 10"},
		{sql: "SELECT nextval('ddl_ac')", rows: []string{"1"}},
		{sql: "ALTER SEQUENCE ddl_ac OWNED BY NONE"},
		{sql: "SELECT nextval('ddl_ac')", rows: []string{"11"}},
		{sql: "CREATE SEQUENCE ddl_ac2 CACHE 10"},
		{sql: "SELECT nextval('ddl_ac2')", rows: []string{"1"}},
		{sql: "BEGIN"},
		{sql: "ALTER SEQUENCE ddl_ac2 RESTART WITH 100"},
		{sql: "ROLLBACK"},
		{sql: "SELECT nextval('ddl_ac2')", rows: []string{"11"}},
	})
}

// The sequence functions need the catalog of a running query; called without one they fail instead of
// dereferencing nothing (DDL that evaluates an expression does not set one up yet).
func TestSequenceFunctionsOutsideQuery(t *testing.T) {
	s := open(t, nil)
	const msg = "a sequence function ran outside a query"
	if _, err := s.NextVal(1259); err == nil || errOf(t, err).Code != "XX000" || errOf(t, err).Message != msg {
		t.Errorf("NextVal: %v", err)
	}
	if _, err := s.CurrVal(1259); err == nil || errOf(t, err).Code != "XX000" {
		t.Errorf("CurrVal: %v", err)
	}
	if _, err := s.SetVal(1259, 1, true); err == nil || errOf(t, err).Code != "XX000" {
		t.Errorf("SetVal: %v", err)
	}
	s.lastSeq = &seqElm{oid: 1}
	if _, err := s.LastVal(); err == nil || errOf(t, err).Code != "XX000" {
		t.Errorf("LastVal: %v", err)
	}
}

// A read-only transaction runs a plan that writes on the reader: nextval fails with 25006 at once, even
// while another session holds the writer.
func TestNextvalReadOnlyDoesNotWait(t *testing.T) {
	reader, other := openTwo(t)
	mustRun(t, reader, "CREATE SEQUENCE ddl_rn")
	mustRun(t, reader, "SET default_transaction_read_only = on")
	other.BeginTx()
	if _, err := other.writer(context.Background()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err := reader.Simple(ctx, "SELECT nextval('ddl_rn')", &capture{})
	wantErr(t, err, "25006", "cannot execute nextval() in a read-only transaction")
	other.AbortTx()
}

// A query that calls nextval or setval takes the writer (R33), whether its plan is new or cached; one
// that calls currval or lastval, or none of them, does not.
func TestNextvalTakesWriter(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE SEQUENCE ddl_tw")
	rowsOf(t, s, "SELECT nextval('ddl_tw')") // in the implicit transaction: it has taken and released the writer
	if s.write != nil {
		t.Error("the implicit transaction did not release the writer")
	}
	mustRun(t, s, "BEGIN")
	for _, q := range []string{"SELECT 1", "SELECT currval('ddl_tw')", "SELECT lastval()"} {
		rowsOf(t, s, q)
		if s.write != nil {
			t.Errorf("%s took the writer", q)
		}
	}
	rowsOf(t, s, "SELECT nextval('ddl_tw')")
	if s.write == nil {
		t.Error("nextval did not take the writer")
	}
	mustRun(t, s, "ROLLBACK")
	hits := s.plans.Hits()
	for i := 1; i <= 2; i++ { // the second plan comes from the cache
		if got := rowsOf(t, s, "SELECT nextval('ddl_tw') + 0"); len(got) != 1 {
			t.Fatalf("rows %v", got)
		}
		if s.write != nil {
			t.Errorf("run %d: the implicit transaction did not release the writer", i)
		}
	}
	if s.plans.Hits() == hits {
		t.Error("the second run did not use the cached plan")
	}
	mustRun(t, s, "BEGIN")
	rowsOf(t, s, "SELECT nextval('ddl_tw') + 0") // from the cache
	if s.write == nil {
		t.Error("a cached plan that calls nextval did not take the writer")
	}
	mustRun(t, s, "ROLLBACK")
	mustRun(t, s, "BEGIN")
	rowsOf(t, s, "SELECT setval('ddl_tw', 10)")
	if s.write == nil {
		t.Error("setval did not take the writer")
	}
	mustRun(t, s, "ROLLBACK")
	if got := rowsOf(t, s, "SELECT nextval('ddl_tw')"); got[0] != "11" {
		t.Errorf("after setval(10) and ROLLBACK: nextval %v, want 11", got)
	}
}

// The upgrade to the writer plans again (R33): a DDL commit between the plan on the read snapshot and
// the writer is seen. Here the sequence the first plan names is dropped there, so the statement fails
// as it would have if it had started after the commit.
func TestNextvalUpgradeReplans(t *testing.T) {
	reader, other := openTwo(t)
	mustRun(t, reader, "CREATE SEQUENCE ddl_up")
	afterBegin = func(*sqlitex.Conn) {
		afterBegin = nil
		if _, err := run(other, "DROP SEQUENCE ddl_up"); err != nil {
			t.Error(err)
		}
	}
	t.Cleanup(func() { afterBegin = nil })
	_, err := run(reader, "SELECT nextval('ddl_up')")
	wantErr(t, err, "42P01", `relation "ddl_up" does not exist`)
	if reader.write != nil || reader.ctx != nil {
		t.Error("the failed statement left the writer held")
	}
}

// regclassin and regclassout (regproc.c:882, :943): a name finds the relation, and the output is
// the name, qualified by its schema when the search path would not find it alone, quoted when it
// needs it; 0 is "-", and a number that is no relation prints as it is.
func TestRegclassInOut(t *testing.T) {
	s := open(t, nil)
	runSteps(t, s, []seqStep{
		{sql: "CREATE SEQUENCE ddl_seq_a"},
		{sql: "SELECT 'ddl_seq_a'::regclass, 'pg_class'::regclass, 'pg_catalog.pg_class'::regclass, '\"ddl_seq_a\"'::regclass",
			rows: []string{"ddl_seq_a|pg_class|pg_class|ddl_seq_a"}},
		{sql: "SELECT 'ddl_seq_nosuch'::regclass", code: "42P01", msg: `relation "ddl_seq_nosuch" does not exist`, pos: 8},
		{sql: "SELECT 'ddl_seq_nosuch_s.x'::regclass", code: "42P01", msg: `relation "ddl_seq_nosuch_s.x" does not exist`, pos: 8},
		{sql: "CREATE SCHEMA ddl_seq_s"},
		{sql: "CREATE SEQUENCE ddl_seq_s.q"},
		{sql: "SELECT 'ddl_seq_s.q'::regclass, nextval('ddl_seq_s.q')", rows: []string{"ddl_seq_s.q|1"}},
		{sql: "SELECT c.relname FROM pg_class c WHERE c.oid = 'ddl_seq_s.q'::regclass ORDER BY 1", rows: []string{"q"}},
		{sql: "SET search_path = ddl_seq_s, public"},
		{sql: "SELECT 'q'::regclass, 'ddl_seq_a'::regclass, 'ddl_seq_s.q'::regclass", rows: []string{"q|ddl_seq_a|q"}},
		{sql: "SET search_path = public"},
		{sql: "CREATE SEQUENCE ddl_seq_s.\"Odd Name\""},
		{sql: "SELECT 'ddl_seq_s.\"Odd Name\"'::regclass", rows: []string{`ddl_seq_s."Odd Name"`}},
		{sql: "SELECT 0::regclass, 1259::regclass, 4000000000::oid::regclass", rows: []string{"-|pg_class|4000000000"}},
	})
}

// The run-time cast of text to regclass (text_regclass, pg_proc 1079): the legacy form
// nextval('s'::text) works, the name is found when the statement runs, and a missing relation or
// schema is an error without a position.
func TestTextToRegclassCast(t *testing.T) {
	s := open(t, nil)
	runSteps(t, s, []seqStep{
		{sql: "CREATE SEQUENCE ddl_tr_a"},
		{sql: "SELECT nextval('ddl_tr_a'::text), nextval(('ddl_' || 'tr_a')::text), 'ddl_tr_a'::text::regclass", rows: []string{"1|2|ddl_tr_a"}},
		{sql: "SELECT currval('ddl_tr_a'::text), 'ddl_tr_a'::text::regclass::oid = 'ddl_tr_a'::regclass::oid", rows: []string{"2|t"}},
		{sql: "SELECT nextval('ddl_tr_nosuch'::text)", code: "42P01", msg: `relation "ddl_tr_nosuch" does not exist`},
		{sql: "SELECT nextval('ddl_tr_nosuch_s.q'::text)", code: "3F000", msg: `schema "ddl_tr_nosuch_s" does not exist`},
		{sql: "SELECT nextval('pg_catalog.ddl_tr_nosuch'::text)", code: "42P01", msg: `relation "pg_catalog.ddl_tr_nosuch" does not exist`},
		{sql: "SELECT 'a b'::text::regclass", code: "42602", msg: "invalid name syntax"},
		// A name that is not a constant is looked up when the statement runs: a sequence made since is found, and one dropped is not.
		{sql: "SELECT nextval(x::text) FROM (VALUES ('ddl_tr_b')) v(x)", code: "42P01", msg: `relation "ddl_tr_b" does not exist`},
		{sql: "CREATE SEQUENCE ddl_tr_b"},
		{sql: "SELECT nextval(x::text) FROM (VALUES ('ddl_tr_b')) v(x)", rows: []string{"1"}},
		{sql: "DROP SEQUENCE ddl_tr_b"},
		{sql: "SELECT nextval(x::text) FROM (VALUES ('ddl_tr_b')) v(x)", code: "42P01", msg: `relation "ddl_tr_b" does not exist`},
	})
}

// The statements of tests/golden/ddl/data_serial.sql that do not need INSERT (WP2.6): the table, the
// sequences it made, and what the default calls. The INSERT, UPDATE and RETURNING statements, and the
// currval/lastval after them, wait for WP2.6.
func TestSerialColumnData(t *testing.T) {
	s := open(t, nil)
	runSteps(t, s, []seqStep{
		{sql: "CREATE TABLE ddl_ds_t (a serial, b bigserial, c text)"},
		{sql: "SELECT currval('ddl_ds_t_a_seq')", code: "55000", msg: `currval of sequence "ddl_ds_t_a_seq" is not yet defined in this session`},
		// The default is a call of nextval on the sequence, and a column that has one is NOT NULL.
		{sql: "SELECT attname, attnotnull, atthasdef FROM pg_attribute WHERE attrelid = 'ddl_ds_t'::regclass AND attnum > 0 ORDER BY attnum", rows: []string{"a|t|t", "b|t|t", "c|f|f"}},
		{sql: "SELECT nextval('ddl_ds_t_a_seq'), nextval('ddl_ds_t_b_seq'), nextval('ddl_ds_t_a_seq'), lastval()", rows: []string{"1|1|2|2"}},
		{sql: "SELECT a, b, c FROM ddl_ds_t", rows: nil},
		// A table that is rolled back takes its sequences along, and the values already drawn stay drawn.
		{sql: "BEGIN"},
		{sql: "CREATE TABLE ddl_ds_r (id serial)"},
		{sql: "SELECT nextval('ddl_ds_r_id_seq')", rows: []string{"1"}},
		{sql: "ROLLBACK"},
		{sql: "SELECT nextval('ddl_ds_r_id_seq')", code: "42P01", msg: `relation "ddl_ds_r_id_seq" does not exist`, pos: 16},
		{sql: "DROP TABLE ddl_ds_t"},
		{sql: "SELECT count(*) FROM pg_class WHERE relname LIKE 'ddl_ds%'", rows: []string{"0"}},
		{sql: "SELECT nextval('ddl_ds_t_a_seq')", code: "42P01", msg: `relation "ddl_ds_t_a_seq" does not exist`, pos: 16},
	})
}
