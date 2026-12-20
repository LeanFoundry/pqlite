package dml

import (
	"context"
	"strconv"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/analyze"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/rewrite"
)

// fkEnv defers the foreign keys, so that the tests can write the rows that a replay has applied, and makes the
// temporary table (temp.pqlite_r, or temp.pqlite_t for an INSERT) with the columns cols.
func (e *env) fkEnv(table, cols string) {
	e.t.Helper()
	for _, sql := range []string{"PRAGMA defer_foreign_keys=ON", "CREATE TEMP TABLE " + table + " (" + cols + ")"} {
		if _, err := e.x.Conn.Exec(context.Background(), sql); err != nil {
			e.t.Fatalf("%s: %v", sql, err)
		}
	}
}

// exec runs sql, which must succeed.
func (e *env) exec(sql string) {
	e.t.Helper()
	if _, err := e.x.Conn.Exec(context.Background(), sql); err != nil {
		e.t.Fatalf("%s: %v", sql, err)
	}
}

// fkCheck is the check after the replay of a statement on the table name that has applied the worklist rows up to
// done.
func (e *env) fkCheck(cmd analyze.CmdType, name string, done int64) *pgerr.Error {
	e.t.Helper()
	p := &replay{rc: e.ctx(), r: &rewrite.Replay{Rel: e.rel(name), Cmd: cmd}, done: done}
	err := p.fkCheck(context.Background())
	if err == nil {
		return nil
	}
	return errAs(e.t, err)
}

// Of the worklist rows that violate foreign keys, the first row is reported, and of the keys that it violates
// the one with the lowest constraint OID: the events of the rows are queued in the order of the rows, and a row's
// own in the order of the triggers (P10, U14).
func TestFKCheckOrder(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE TABLE dml_fo_p (a integer PRIMARY KEY)`)
	e.run(`CREATE TABLE dml_fo_c (x integer REFERENCES dml_fo_p, y integer REFERENCES dml_fo_p)`)
	e.fkEnv("pqlite_t", "tid")
	e.insert("dml_fo_p", "c1", "(1)")
	e.insert("dml_fo_c", "c1, c2", "(8, 9)", "(1, 9)")
	// The first worklist row is the second table row, which violates y alone; the second violates both.
	e.exec("INSERT INTO temp.pqlite_t (tid) VALUES (2), (1)")
	const x = `insert or update on table "dml_fo_c" violates foreign key constraint "dml_fo_c_x_fkey"`
	const y = `insert or update on table "dml_fo_c" violates foreign key constraint "dml_fo_c_y_fkey"`
	pe := e.fkCheck(analyze.CmdInsert, "dml_fo_c", 2)
	want(t, pe, pgerr.ForeignKeyViolation, y, `Key (y)=(9) is not present in table "dml_fo_p".`)
	if pe.Table != "dml_fo_c" || pe.Constraint != "dml_fo_c_y_fkey" || pe.Schema != "public" {
		t.Errorf("error fields schema %q table %q constraint %q, want public, dml_fo_c, dml_fo_c_y_fkey", pe.Schema, pe.Table, pe.Constraint)
	}
	e.exec("DELETE FROM temp.pqlite_t WHERE rowid = 1")
	want(t, e.fkCheck(analyze.CmdInsert, "dml_fo_c", 2), pgerr.ForeignKeyViolation, x, `Key (x)=(8) is not present in table "dml_fo_p".`)
	// Rows past done are not applied, and a table without a violation is none.
	if pe := e.fkCheck(analyze.CmdInsert, "dml_fo_c", 0); pe != nil {
		t.Errorf("no row applied: error %v, want none", pe)
	}
	e.exec("DELETE FROM t" + strconv.FormatUint(uint64(e.rel("dml_fo_c")), 10))
	if pe := e.fkCheck(analyze.CmdInsert, "dml_fo_c", 2); pe != nil {
		t.Errorf("no violating row: error %v, want none", pe)
	}
}

// Within one row of an UPDATE the foreign keys that reference the table are tested before those that the table
// has, and a key that another row of the table takes over is no orphan.
func TestFKCheckParentFirst(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE TABLE dml_fs (id integer PRIMARY KEY, parent integer REFERENCES dml_fs)`)
	e.fkEnv("pqlite_r", "tid, o1, o2")
	// The statement made row 1 (5, 99) of (1, NULL), which row 2 (2, 1) still refers to.
	e.insert("dml_fs", "c1, c2", "(5, 99)", "(2, 1)")
	e.exec("INSERT INTO temp.pqlite_r (tid, o1) VALUES (1, 1)")
	want(t, e.fkCheck(analyze.CmdUpdate, "dml_fs", 1), pgerr.ForeignKeyViolation,
		`update or delete on table "dml_fs" violates foreign key constraint "dml_fs_parent_fkey" on table "dml_fs"`, `Key (id)=(1) is still referenced from table "dml_fs".`)
	// Another row takes over the old key 1: nothing references a missing parent, and row 1's own parent 99 is the
	// violation that is left.
	e.exec("UPDATE t" + strconv.FormatUint(uint64(e.rel("dml_fs")), 10) + " SET c1 = 1 WHERE c1 = 2")
	want(t, e.fkCheck(analyze.CmdUpdate, "dml_fs", 1), pgerr.ForeignKeyViolation,
		`insert or update on table "dml_fs" violates foreign key constraint "dml_fs_parent_fkey"`, `Key (parent)=(99) is not present in table "dml_fs".`)
	// A row that kept its parent 99 is not checked on the child side (RI_FKey_fk_upd_check_required).
	e.exec("UPDATE temp.pqlite_r SET o2 = 99")
	if pe := e.fkCheck(analyze.CmdUpdate, "dml_fs", 1); pe != nil {
		t.Errorf("key unchanged: error %v, want none", pe)
	}
	e.exec("UPDATE t" + strconv.FormatUint(uint64(e.rel("dml_fs")), 10) + " SET c2 = NULL WHERE c1 = 5")
	if pe := e.fkCheck(analyze.CmdUpdate, "dml_fs", 1); pe != nil {
		t.Errorf("key taken over: error %v, want none", pe)
	}
}

// TestNumericFKCheck: the probes of the replay compare numeric keys by value (the PGNUM collation of the columns, KR4). A
// child whose key moves to another scale of the same value is not checked again; a parent whose old key is still held
// by a row at another scale is no break; the keys of the messages are the stored texts.
func TestNumericFKCheck(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE TABLE dml_nfp (id numeric PRIMARY KEY)`)
	e.run(`CREATE TABLE dml_nfc (p numeric REFERENCES dml_nfp (id), q numeric REFERENCES dml_nfp (id) ON DELETE RESTRICT ON UPDATE RESTRICT)`)
	e.fkEnv("pqlite_r", "tid, o1, o2")
	e.insert("dml_nfp", "c1", "('1.00')", "('2.0')")
	e.insert("dml_nfc", "c1, c2", "('1.000', '2.00')")
	// The child row 1 had p = 1.0 and now has 1.000, and the key was missing from the parent: no recheck, as the key
	// is equal by value; with the old value 7 it is checked and found.
	e.exec("INSERT INTO temp.pqlite_r (tid, o1, o2) VALUES (1, '1.0', '2.0')")
	if pe := e.fkCheck(analyze.CmdUpdate, "dml_nfc", 1); pe != nil {
		t.Errorf("a key that changed in scale only: error %v, want none", pe)
	}
	e.exec("UPDATE temp.pqlite_r SET o1 = '7'")
	if pe := e.fkCheck(analyze.CmdUpdate, "dml_nfc", 1); pe != nil {
		t.Errorf("a key that moved to a key that is there: error %v, want none", pe)
	}
	e.exec("UPDATE t" + strconv.FormatUint(uint64(e.rel("dml_nfc")), 10) + " SET c1 = '3.0'")
	want(t, e.fkCheck(analyze.CmdUpdate, "dml_nfc", 1), pgerr.ForeignKeyViolation,
		`insert or update on table "dml_nfc" violates foreign key constraint "dml_nfc_p_fkey"`, `Key (p)=(3.0) is not present in table "dml_nfp".`)
	// The parent side: row 1 of the parent had id 1.0 and the child refers to it as 1.000; the row now holds 1.00, the
	// same value, so NO ACTION finds the key and is silent. With the key gone, the child is "still referenced", in the
	// parent's old text.
	e.exec("UPDATE t" + strconv.FormatUint(uint64(e.rel("dml_nfc")), 10) + " SET c1 = '1.000'")
	e.exec("DELETE FROM temp.pqlite_r")
	e.exec("INSERT INTO temp.pqlite_r (tid, o1) VALUES (1, '1.0')")
	if pe := e.fkCheck(analyze.CmdUpdate, "dml_nfp", 1); pe != nil {
		t.Errorf("a parent key that changed in scale only: error %v, want none", pe)
	}
	e.exec("UPDATE t" + strconv.FormatUint(uint64(e.rel("dml_nfp")), 10) + " SET c1 = '5' WHERE c1 = '1.00'")
	want(t, e.fkCheck(analyze.CmdUpdate, "dml_nfp", 1), pgerr.ForeignKeyViolation,
		`update or delete on table "dml_nfp" violates foreign key constraint "dml_nfc_p_fkey" on table "dml_nfc"`, `Key (id)=(1.0) is still referenced from table "dml_nfc".`)
	// RESTRICT: the second row holds 2.0 and the child's q is 2.00.
	e.exec("DELETE FROM temp.pqlite_r")
	e.exec("INSERT INTO temp.pqlite_r (tid, o1) VALUES (2, '2.0')")
	e.exec("UPDATE t" + strconv.FormatUint(uint64(e.rel("dml_nfp")), 10) + " SET c1 = '6' WHERE c1 = '2.0'")
	want(t, e.fkCheck(analyze.CmdDelete, "dml_nfp", 1), pgerr.RestrictViolation,
		`update or delete on table "dml_nfp" violates RESTRICT setting of foreign key constraint "dml_nfc_q_fkey" on table "dml_nfc"`, `Key (id)=(2.0) is referenced from table "dml_nfc".`)
}
