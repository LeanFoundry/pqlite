package session

import (
	"errors"
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/dml"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

const setConstraintsSetup = `CREATE TABLE sc_p (id int PRIMARY KEY);
CREATE TABLE sc_c (pid int REFERENCES sc_p DEFERRABLE INITIALLY IMMEDIATE, CONSTRAINT sc_c_named FOREIGN KEY (pid) REFERENCES sc_p DEFERRABLE INITIALLY DEFERRED);
CREATE TABLE sc_n (pid int REFERENCES sc_p)`

const (
	violatesPid   = `insert or update on table "sc_c" violates foreign key constraint "sc_c_pid_fkey"`
	violatesNamed = `insert or update on table "sc_c" violates foreign key constraint "sc_c_named"`
)

func openSC(t *testing.T) *Session {
	t.Helper()
	s := open(t, nil)
	runAll(t, s, strings.Split(setConstraintsSetup, ";\n")...)
	return s
}

func TestSetConstraintsDeferAll(t *testing.T) {
	s := openSC(t)
	// Both keys of sc_c wait for COMMIT, and the parent row that arrives before it satisfies them.
	runAll(t, s, "BEGIN", "SET CONSTRAINTS ALL DEFERRED", "INSERT INTO sc_c VALUES (1)", "INSERT INTO sc_p VALUES (1)", "COMMIT")
	wantOne(t, s, "SELECT count(*) FROM sc_c", "1")
	// IMMEDIATE tests what is pending at once.
	runAll(t, s, "BEGIN", "SET CONSTRAINTS ALL DEFERRED", "INSERT INTO sc_c VALUES (2)")
	wantSQLErr(t, s, "SET CONSTRAINTS ALL IMMEDIATE", "23503", violatesPid)
	mustRun(t, s, "ROLLBACK")
	// The state ends with the transaction: the key is immediate again.
	wantSQLErr(t, s, "INSERT INTO sc_c VALUES (2)", "23503", violatesPid)
	// COMMIT reports the first key by OID.
	runAll(t, s, "BEGIN", "SET CONSTRAINTS ALL DEFERRED", "INSERT INTO sc_c VALUES (3)")
	wantSQLErr(t, s, "COMMIT", "23503", violatesPid)
	wantOne(t, s, "SELECT count(*) FROM sc_c", "1")
	// A key that is not DEFERRABLE stays immediate.
	runAll(t, s, "BEGIN", "SET CONSTRAINTS ALL DEFERRED")
	wantSQLErr(t, s, "INSERT INTO sc_n VALUES (5)", "23503", `insert or update on table "sc_n" violates foreign key constraint "sc_n_pid_fkey"`)
	mustRun(t, s, "ROLLBACK")
}

func TestSetConstraintsNames(t *testing.T) {
	s := openSC(t)
	// One key deferred: the other one, declared INITIALLY DEFERRED, waits too, and COMMIT reports the first.
	runAll(t, s, "BEGIN", "SET CONSTRAINTS sc_c_pid_fkey DEFERRED", "INSERT INTO sc_c VALUES (3)")
	wantSQLErr(t, s, "COMMIT", "23503", violatesPid)
	// Both immediate, one of them made so by a qualified name: the statement fails.
	runAll(t, s, "BEGIN", "SET CONSTRAINTS sc_c_pid_fkey, public.sc_c_named IMMEDIATE")
	wantSQLErr(t, s, "INSERT INTO sc_c VALUES (4)", "23503", violatesPid)
	mustRun(t, s, "ROLLBACK")
	// Only the key that was declared deferred is immediate: the probe after the statement finds it.
	runAll(t, s, "BEGIN", "SET CONSTRAINTS sc_c_named IMMEDIATE", "SET CONSTRAINTS sc_c_pid_fkey DEFERRED")
	wantSQLErr(t, s, "INSERT INTO sc_c VALUES (6)", "23503", violatesNamed)
	mustRun(t, s, "ROLLBACK")
	wantOne(t, s, "SELECT count(*) FROM sc_c", "0")
	// The errors of the names.
	runAll(t, s, "BEGIN")
	wantSQLErr(t, s, "SET CONSTRAINTS sc_n_pid_fkey DEFERRED", "42809", `constraint "sc_n_pid_fkey" is not deferrable`)
	mustRun(t, s, "ROLLBACK")
	runAll(t, s, "BEGIN", "SET CONSTRAINTS sc_n_pid_fkey IMMEDIATE") // already immediate: no error
	wantSQLErr(t, s, "SET CONSTRAINTS nosuch DEFERRED", "42704", `constraint "nosuch" does not exist`)
	mustRun(t, s, "ROLLBACK")
	runAll(t, s, "BEGIN")
	wantSQLErr(t, s, "SET CONSTRAINTS nosuch.sc_c_named DEFERRED", "3F000", `schema "nosuch" does not exist`)
	mustRun(t, s, "ROLLBACK")
	runAll(t, s, "BEGIN")
	wantSQLErr(t, s, "SET CONSTRAINTS other.public.sc_c_named DEFERRED", "0A000", `cross-database references are not implemented: "other.public.sc_c_named"`)
	mustRun(t, s, "ROLLBACK")
}

func TestSetConstraintsOutsideBlock(t *testing.T) {
	s := openSC(t)
	c := mustRun(t, s, "SET CONSTRAINTS ALL IMMEDIATE")
	if len(c.notices) != 1 || c.notices[0].Code != "25P01" || c.notices[0].Message != "SET CONSTRAINTS can only be used in transaction blocks" {
		t.Errorf("notices %v", c.notices)
	}
	if c.tags[0] != "SET CONSTRAINTS" {
		t.Errorf("tag %q", c.tags[0])
	}
	if s.deferral != nil {
		t.Error("the state outlived the statement")
	}
	// A query string of several statements is no block either, but it warns only for a single statement
	// (SET LOCAL does the same).
	c = mustRun(t, s, "SELECT 1; SET CONSTRAINTS ALL IMMEDIATE")
	if len(c.notices) != 0 {
		t.Errorf("notices %v", c.notices)
	}
}

func TestSetConstraintsSavepoint(t *testing.T) {
	s := openSC(t)
	runAll(t, s, "BEGIN", "SAVEPOINT a", "SET CONSTRAINTS ALL DEFERRED", "INSERT INTO sc_c VALUES (7)", "ROLLBACK TO a")
	// The mode went back with the savepoint.
	if s.deferral.Active() {
		t.Error("ROLLBACK TO kept the mode")
	}
	wantSQLErr(t, s, "INSERT INTO sc_c VALUES (7)", "23503", violatesPid)
	mustRun(t, s, "ROLLBACK")
	// RELEASE keeps it.
	runAll(t, s, "BEGIN", "SAVEPOINT a", "SET CONSTRAINTS ALL DEFERRED", "RELEASE a", "INSERT INTO sc_c VALUES (8)", "INSERT INTO sc_p VALUES (8)", "COMMIT")
	wantOne(t, s, "SELECT pid FROM sc_c", "8")
}

// A key that is not DEFERRABLE breaks in a cascade that the replay does not follow. SET CONSTRAINTS must not let the
// statement run again with SQLite deferring every key and leave the violation behind: the statement fails and the
// transaction commits nothing. When a DEFERRABLE key that is declared immediate is deferred now the statement does run
// again, and the probe that follows finds the broken key that is not DEFERRABLE.
func TestSetConstraintsCascadeChain(t *testing.T) {
	const setup = `CREATE TABLE ch_a (id int PRIMARY KEY);
CREATE TABLE ch_b (a_id int PRIMARY KEY REFERENCES ch_a ON UPDATE CASCADE ON DELETE CASCADE);
CREATE TABLE ch_g (b_id int CONSTRAINT ch_g_b_id_fkey REFERENCES ch_b);
INSERT INTO ch_a VALUES (1);
INSERT INTO ch_b VALUES (1);
INSERT INTO ch_g VALUES (1)`
	const (
		update = "UPDATE ch_a SET id = 2 WHERE id = 1"
		delete = "DELETE FROM ch_a WHERE id = 1"
		withD  = "CREATE TABLE ch_d (x int REFERENCES ch_a DEFERRABLE)"
	)
	for _, c := range []struct{ name, extra, state, stmt string }{
		{"update, immediate", "", "SET CONSTRAINTS ALL IMMEDIATE", update},
		{"delete, immediate", "", "SET CONSTRAINTS ALL IMMEDIATE", delete},
		{"update, deferred", "", "SET CONSTRAINTS ALL DEFERRED", update},
		{"delete, deferred", "", "SET CONSTRAINTS ALL DEFERRED", delete},
		{"update, deferrable key deferred", withD, "SET CONSTRAINTS ALL DEFERRED", update},
		{"delete, deferrable key deferred", withD, "SET CONSTRAINTS ALL DEFERRED", delete},
		{"update, one name", withD, "SET CONSTRAINTS ch_d_x_fkey DEFERRED", update},
		{"delete, one name", withD, "SET CONSTRAINTS ch_d_x_fkey DEFERRED", delete},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := open(t, nil)
			runAll(t, s, strings.Split(setup, ";\n")...)
			if c.extra != "" {
				mustRun(t, s, c.extra)
			}
			runAll(t, s, "BEGIN", c.state)
			_, err := run(s, c.stmt)
			if err == nil {
				t.Fatalf("%s: no error", c.stmt)
			}
			// SQLite's own error, which the replay could not improve, wraps the *pgerr.Error that the client gets.
			var pe *pgerr.Error
			if !errors.As(err, &pe) || pe.Code != "23503" {
				t.Fatalf("%s: error %s %q, want 23503", c.stmt, pe.Code, pe.Message)
			}
			if want := `insert or update on table "ch_g" violates foreign key constraint "ch_g_b_id_fkey"`; c.extra != "" && pe.Message != want {
				t.Errorf("%s: message %q, want the probe's %q", c.stmt, pe.Message, want)
			}
			mustRun(t, s, "COMMIT") // the transaction is aborted: this rolls it back
			wantOne(t, s, "SELECT (SELECT count(*) FROM ch_a WHERE id = 1) || '|' || (SELECT count(*) FROM ch_b WHERE a_id = 1) || '|' || (SELECT count(*) FROM ch_g WHERE b_id = 1)", "1|1|1")
		})
	}
}

// A transaction without a deferred violation runs no probe, after SET CONSTRAINTS either. COMMIT probes only after a
// statement has lost SQLite's counters, which a statement that ran again with the keys deferred does, and ROLLBACK TO
// takes that back with the savepoint.
func TestSetConstraintsProbes(t *testing.T) {
	s := openSC(t)
	mustRun(t, s, "CREATE TABLE sc_dd (pid int REFERENCES sc_p DEFERRABLE INITIALLY DEFERRED)")
	probes := func(sql ...string) int64 {
		t.Helper()
		before := dml.Probes.Load()
		runAll(t, s, sql...)
		return dml.Probes.Load() - before
	}
	runAll(t, s, "BEGIN", "SET CONSTRAINTS ALL IMMEDIATE")
	if n := probes("INSERT INTO sc_p VALUES (20), (21)", "INSERT INTO sc_c VALUES (21)", "SET CONSTRAINTS ALL IMMEDIATE", "UPDATE sc_p SET id = 22 WHERE id = 20", "COMMIT"); n != 0 {
		t.Errorf("%d probes in a transaction without a deferred violation", n)
	}
	// A violation of a key that is deferred in SQLite and immediate now is found by the probe after the statement.
	runAll(t, s, "BEGIN", "SET CONSTRAINTS sc_dd_pid_fkey IMMEDIATE")
	wantSQLErr(t, s, "INSERT INTO sc_dd VALUES (99)", "23503", `insert or update on table "sc_dd" violates foreign key constraint "sc_dd_pid_fkey"`)
	mustRun(t, s, "ROLLBACK")
	runAll(t, s, "BEGIN", "SET CONSTRAINTS ALL DEFERRED", "INSERT INTO sc_dd VALUES (98)") // pending
	if n := probes("INSERT INTO sc_p VALUES (97)"); n == 0 {
		t.Error("no probe with a violation pending")
	}
	mustRun(t, s, "ROLLBACK")
	// A statement that ran again loses the counters, which makes COMMIT probe, and ROLLBACK TO restores them.
	runAll(t, s, "BEGIN", "SET CONSTRAINTS ALL DEFERRED", "SAVEPOINT a", "INSERT INTO sc_c VALUES (40)")
	if !s.countersLost() {
		t.Error("the statement did not run again")
	}
	mustRun(t, s, "ROLLBACK TO a")
	if s.countersLost() || !s.deferral.Active() {
		t.Errorf("ROLLBACK TO kept the flag or lost the state: %+v", s.deferral)
	}
	runAll(t, s, "INSERT INTO sc_c VALUES (41)", "INSERT INTO sc_p VALUES (41)")
	if n := probes("COMMIT"); n == 0 {
		t.Error("COMMIT did not probe after a statement that ran again")
	}
	wantOne(t, s, "SELECT count(*) FROM sc_c WHERE pid = 41", "1")
}

// COPY tests the keys that SET CONSTRAINTS made immediate after each batch, and no row of a failed batch stays.
func TestSetConstraintsCopy(t *testing.T) {
	s := openSC(t)
	mustRun(t, s, "CREATE TABLE sc_cp (pid int REFERENCES sc_p DEFERRABLE INITIALLY DEFERRED)")
	runAll(t, s, "BEGIN", "SET CONSTRAINTS sc_cp_pid_fkey IMMEDIATE")
	_, err := runFrom(s, "COPY sc_cp FROM STDIN", "1\n2\n")
	if err == nil {
		t.Fatal("COPY of orphans: no error")
	}
	if pe := errOf(t, err); pe.Code != "23503" || pe.Message != `insert or update on table "sc_cp" violates foreign key constraint "sc_cp_pid_fkey"` {
		t.Errorf("COPY of orphans: %v", err)
	}
	mustRun(t, s, "ROLLBACK")
	wantOne(t, s, "SELECT count(*) FROM sc_cp", "0")
	// The key stays deferred, and the parents that follow the COPY satisfy it at COMMIT.
	runAll(t, s, "BEGIN", "SET CONSTRAINTS sc_cp_pid_fkey DEFERRED")
	mustFrom(t, s, "COPY sc_cp FROM STDIN", "COPY 2", "1\n2\n")
	runAll(t, s, "INSERT INTO sc_p VALUES (1), (2)", "COMMIT")
	wantOne(t, s, "SELECT count(*) FROM sc_cp", "2")
}

// PRAGMA defer_foreign_keys=OFF resets SQLite's counters of the pending violations of the keys that are declared deferred
// too. A statement that turns it off must not make the transaction forget a violation of an earlier statement: COMMIT, and
// the probe after a statement, look for it.
func TestSetConstraintsLostCounters(t *testing.T) {
	const setup = `CREATE TABLE lc_p (id int PRIMARY KEY);
CREATE TABLE lc_c1 (p_id int CONSTRAINT lc_c1_p_id_fkey REFERENCES lc_p DEFERRABLE INITIALLY IMMEDIATE);
CREATE TABLE lc_c2 (p_id int CONSTRAINT lc_c2_p_id_fkey REFERENCES lc_p DEFERRABLE INITIALLY DEFERRED);
CREATE TABLE lc_t (id int PRIMARY KEY, a int CONSTRAINT lc_t_a_fkey REFERENCES lc_p DEFERRABLE INITIALLY DEFERRED, b int CONSTRAINT lc_t_b_fkey REFERENCES lc_p DEFERRABLE INITIALLY DEFERRED);
CREATE TABLE lc_u (x int);
INSERT INTO lc_p VALUES (1);
INSERT INTO lc_t VALUES (1, 1, 1), (2, 1, 1);
INSERT INTO lc_u VALUES (1)`
	const (
		violatesC2 = `insert or update on table "lc_c2" violates foreign key constraint "lc_c2_p_id_fkey"`
		violatesTA = `insert or update on table "lc_t" violates foreign key constraint "lc_t_a_fkey"`
	)
	openLC := func(t *testing.T) *Session {
		s := open(t, nil)
		runAll(t, s, strings.Split(setup, ";\n")...)
		return s
	}
	// An orphan of a key that is declared deferred is pending, and a statement runs again with the keys deferred.
	for _, c := range []struct {
		name   string
		script []string
		from   string // a COPY FROM STDIN that stands for the first statement of the script
	}{
		{"plain", []string{"BEGIN", "INSERT INTO lc_c2 VALUES (5)", "SET CONSTRAINTS lc_c1_p_id_fkey DEFERRED", "INSERT INTO lc_c1 VALUES (6)", "INSERT INTO lc_p VALUES (6)"}, ""},
		{"savepoint", []string{"BEGIN", "INSERT INTO lc_c2 VALUES (5)", "SAVEPOINT s", "SET CONSTRAINTS lc_c1_p_id_fkey DEFERRED", "INSERT INTO lc_c1 VALUES (6)", "RELEASE s", "INSERT INTO lc_p VALUES (6)"}, ""},
		{"copy", []string{"BEGIN", "INSERT INTO lc_c2 VALUES (5)", "SET CONSTRAINTS lc_c1_p_id_fkey DEFERRED"}, "COPY lc_c1 FROM STDIN"},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := openLC(t)
			runAll(t, s, c.script...)
			if c.from != "" {
				mustFrom(t, s, c.from, "COPY 2", "6\n7\n")
				runAll(t, s, "INSERT INTO lc_p VALUES (6), (7)")
			}
			if !s.countersLost() {
				t.Error("the statement that ran again did not lose the counters")
			}
			wantSQLErr(t, s, "COMMIT", "23503", violatesC2)
			wantOne(t, s, "SELECT (SELECT count(*) FROM lc_c1) + (SELECT count(*) FROM lc_c2) + (SELECT count(*) FROM lc_p WHERE id > 1)", "0")
			if s.countersLost() {
				t.Error("the counters are lost after the transaction")
			}
		})
	}
	t.Run("one key made immediate", func(t *testing.T) {
		// lc_t_b is pending from the start; a statement that ran again forgets it, and the counter that would show the new
		// violation of lc_t_a, which is immediate now, is the one that went to zero when the lost orphan was removed.
		s := openLC(t)
		runAll(t, s, "BEGIN", "UPDATE lc_t SET b = 5 WHERE id = 2", "SET CONSTRAINTS lc_c1_p_id_fkey DEFERRED", "INSERT INTO lc_c1 VALUES (6)",
			"INSERT INTO lc_p VALUES (6)", "SET CONSTRAINTS lc_t_a_fkey IMMEDIATE")
		wantSQLErr(t, s, "UPDATE lc_t SET a = CASE id WHEN 1 THEN 77 ELSE a END, b = CASE id WHEN 2 THEN 1 ELSE b END", "23503", violatesTA)
		mustRun(t, s, "ROLLBACK")
		wantOne(t, s, "SELECT count(*) FROM lc_t WHERE a = 77 OR b = 5", "0")
	})
	t.Run("truncate", func(t *testing.T) {
		s := openLC(t)
		runAll(t, s, "BEGIN", "TRUNCATE lc_u")
		if s.countersLost() {
			t.Error("TRUNCATE lost counters when nothing was pending")
		}
		runAll(t, s, "INSERT INTO lc_c2 VALUES (5)", "TRUNCATE lc_u")
		if !s.countersLost() {
			t.Error("TRUNCATE did not note that it dropped a pending violation")
		}
		wantSQLErr(t, s, "COMMIT", "23503", violatesC2)
		wantOne(t, s, "SELECT count(*) FROM lc_c2", "0")
	})
	t.Run("truncate, rollback to restores", func(t *testing.T) {
		s := openLC(t)
		runAll(t, s, "BEGIN", "INSERT INTO lc_c2 VALUES (5)", "SAVEPOINT a", "TRUNCATE lc_u")
		if !s.countersLost() {
			t.Fatal("TRUNCATE did not note that it dropped a pending violation")
		}
		mustRun(t, s, "ROLLBACK TO a")
		if s.countersLost() {
			t.Error("ROLLBACK TO kept the note, and SQLite's counters are back")
		}
		wantSQLErr(t, s, "COMMIT", "23503", violatesC2) // SQLite itself finds it
	})
}
