package dml

import (
	"context"
	"database/sql/driver"
	"errors"
	"strconv"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/analyze"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/rewrite"
)

// replayOf is a Replay by hand over a one-column target dml_rp (a < 5) and a source dml_rp_src of the numbers
// 1 to 8. Row of a streamed replay is the text that the rewriter emits; guard is added to its WHERE.
func replayOf(e *env, guard string, materialize bool) *rewrite.Replay {
	e.run(`CREATE TABLE dml_rp (a integer CHECK (a < 5))`)
	e.run(`CREATE TABLE dml_rp_src (n integer)`)
	e.insert("dml_rp_src", "c1", "(1)", "(2)", "(3)", "(4)", "(5)", "(6)", "(7)", "(8)")
	src := "t" + strconv.FormatUint(uint64(e.rel("dml_rp_src")), 10)
	rel := e.rel("dml_rp")
	return &rewrite.Replay{
		Rel:         rel,
		Cmd:         analyze.CmdInsert, // Apply is an INSERT, which takes no argument
		Source:      "SELECT c1 AS v1, NULL AS tid FROM " + src,
		Cols:        "v1, tid",
		Row:         "INSERT OR REPLACE INTO temp.pqlite_x (rowid, c1) SELECT 1, w.v1 FROM temp.pqlite_r AS w WHERE w.rowid = ?1" + guard,
		Apply:       "INSERT INTO t" + strconv.FormatUint(uint64(rel), 10) + " (c1) SELECT c1 FROM temp.pqlite_x",
		Materialize: materialize,
	}
}

// errAs returns the *pgerr.Error that err is.
func errAs(t *testing.T, err error) *pgerr.Error {
	t.Helper()
	var pe *pgerr.Error
	if !errors.As(err, &pe) {
		t.Fatalf("error %v (%T), want a *pgerr.Error", err, err)
	}
	return pe
}

// Replay finds the failing row of a source that it reads one row at a time or all at once, and leaves no
// temporary table behind.
func TestReplayFindsTheFailingRow(t *testing.T) {
	for _, materialize := range []bool{false, true} {
		e := newEnv(t)
		r := replayOf(e, "", materialize)
		err := Replay(context.Background(), e.ctx(), e.x.Fn, r, false, nil)
		pe := errAs(t, err)
		want(t, pe, "23514", `new row for relation "dml_rp" violates check constraint "dml_rp_a_check"`, "Failing row contains (5).")
		rows, err := e.x.Conn.Query(context.Background(), "SELECT count(*) FROM sqlite_temp_master WHERE name LIKE 'pqlite_%'")
		if err != nil {
			t.Fatal(err)
		}
		dest := make([]driver.Value, 1)
		rows.Next(dest)
		rows.Close()
		if dest[0] != int64(0) {
			t.Errorf("materialize=%v: %v temporary tables are left", materialize, dest[0])
		}
	}
}

// A replay that reads Source one row at a time keeps one row in temp.pqlite_r: Row finds nothing, and so the
// replay no failing row, if the table holds more than the row it is given.
func TestReplayStreamedKeepsOneRow(t *testing.T) {
	e := newEnv(t)
	r := replayOf(e, " AND (SELECT count(*) FROM temp.pqlite_r) = 1", false)
	pe := errAs(t, Replay(context.Background(), e.ctx(), e.x.Fn, r, false, nil))
	want(t, pe, "23514", `new row for relation "dml_rp" violates check constraint "dml_rp_a_check"`, "Failing row contains (5).")
}
