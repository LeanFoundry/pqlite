package pgfunc_test

import (
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgfunc"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

// jtRun runs helper -72 over the document and plan, and writes each row as its values joined by "|" with NULL as "-".
func jtRun(t *testing.T, doc pgtypes.Datum, ncols int, plan *pgfunc.JsonTablePlan, passing ...pgtypes.Datum) ([]string, error) {
	t.Helper()
	pj, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	args := append([]pgtypes.Datum{doc, int64(ncols), string(pj)}, passing...)
	mem := pgfunc.NewAccountant(1 << 20)
	defer func() {
		if mem.Reserve(1<<20) != nil {
			t.Errorf("the run keeps memory reserved")
		}
	}()
	ctx := &pgfunc.Ctx{Env: pgtypes.DefaultEnv(), Mem: mem, Session: &typeNames{}}
	got, err := pgfunc.Helper(ctx, pgfunc.HelperJsonTable, args)
	if err != nil {
		return nil, err
	}
	if got == nil {
		return nil, nil
	}
	r, err := pgtypes.NewRowSetReader(got.([]byte))
	if err != nil {
		t.Fatal(err)
	}
	var rows []string
	for {
		row, ok := r.Next()
		if !ok {
			break
		}
		rows = append(rows, jtRow(row))
	}
	if r.Err() != nil {
		t.Fatal(r.Err())
	}
	return rows, nil
}

func jtRow(row []driver.Value) string {
	s := make([]string, len(row))
	for i, v := range row {
		if v == nil {
			s[i] = "-"
		} else {
			s[i] = fmt.Sprint(v)
		}
	}
	return strings.Join(s, "|")
}

// TestJsonTableRows: the rows of the plan of a JSON_TABLE with nested and sibling paths, as the executor makes them
// (JsonTablePlanNextRow): the child rows of an item, an item with no child row once with NULL for the child, the sibling
// plans one after the other with NULL for the one that is not running, and the ordinal of each scan.
func TestJsonTableRows(t *testing.T) {
	// Row set columns: 0 item and 1 ordinal of the root; 2, 3 of the first nested path; 4 of the second one.
	nested := &pgfunc.JsonTablePlan{Path: "$[*]", Item: 0, Ord: 1, Child: &pgfunc.JsonTablePlan{Path: "$.b[*]", Item: 2, Ord: 3}}
	doc := `[{"b": [1, 2]}, {"b": []}, {"b": [3]}]`
	got, err := jtRun(t, doc, 4, nested)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{`{"b": [1, 2]}|1|1|1`, `{"b": [1, 2]}|1|2|2`, `{"b": []}|2|-|-`, `{"b": [3]}|3|3|1`}
	if !equalRows(got, want) {
		t.Errorf("nested: got %q, want %q", got, want)
	}

	sib := &pgfunc.JsonTablePlan{Path: "$", Item: 0, Ord: -1, Child: &pgfunc.JsonTablePlan{
		Left:  &pgfunc.JsonTablePlan{Path: "$.a[*]", Item: 1, Ord: -1},
		Right: &pgfunc.JsonTablePlan{Path: "$.b[*]", Item: 2, Ord: -1}}}
	got, err = jtRun(t, `{"a": [1, 2], "b": [3]}`, 3, sib)
	if err != nil {
		t.Fatal(err)
	}
	want = []string{`{"a": [1, 2], "b": [3]}|1|-`, `{"a": [1, 2], "b": [3]}|2|-`, `{"a": [1, 2], "b": [3]}|-|3`}
	if !equalRows(got, want) {
		t.Errorf("siblings: got %q, want %q", got, want)
	}
}

func equalRows(a, b []string) bool { return strings.Join(a, "\n") == strings.Join(b, "\n") }

// TestJsonTableEdges: a NULL document has no row; a path with no item has none; an error of the path that the table does
// not raise empties the scan, and with ERROR ON ERROR it is raised; a variable of PASSING is seen by the paths.
func TestJsonTableEdges(t *testing.T) {
	plan := func(path string, e bool) *pgfunc.JsonTablePlan {
		return &pgfunc.JsonTablePlan{Path: path, Err: e, Item: 0, Ord: 1}
	}
	if got, err := jtRun(t, nil, 2, plan("$[*]", false)); err != nil || got != nil {
		t.Errorf("NULL document: %q, %v", got, err)
	}
	if got, err := jtRun(t, `[]`, 2, plan("$[*]", false)); err != nil || got != nil {
		t.Errorf("empty array: %q, %v", got, err)
	}
	if got, err := jtRun(t, `1`, 2, plan("strict $.a", false)); err != nil || got != nil {
		t.Errorf("suppressed error: %q, %v", got, err)
	}
	if _, err := jtRun(t, `1`, 2, plan("strict $.a", true)); err == nil || !strings.Contains(err.Error(), "member accessor") {
		t.Errorf("ERROR ON ERROR: %v", err)
	}
	got, err := jtRun(t, `[1, 2, 3]`, 2, plan("$[*] ? (@ >= $m)", false), "m", int64(23), int64(2))
	if err != nil || !equalRows(got, []string{"2|1", "3|2"}) {
		t.Errorf("PASSING: %q, %v", got, err)
	}
}

// TestJsonTableLimits: the rows of one call are kept in a row set that SQLite can hold, and the memory they take is
// given back after the call even if it fails.
func TestJsonTableLimits(t *testing.T) {
	big := "[" + strings.Repeat(`"0123456789012345678901234567890123456789",`, 4) + `"x"]`
	arr := "[" + strings.TrimSuffix(strings.Repeat(big+",", 100000), ",") + "]"
	mem := pgfunc.NewAccountant(1 << 30)
	ctx := &pgfunc.Ctx{Env: pgtypes.DefaultEnv(), Mem: mem}
	plan, _ := json.Marshal(&pgfunc.JsonTablePlan{Path: "$[*]", Item: 0, Ord: 1})
	_, err := pgfunc.Helper(ctx, pgfunc.HelperJsonTable, []pgtypes.Datum{arr, int64(2), string(plan)})
	if err == nil || !strings.Contains(err.Error(), "too big") {
		t.Errorf("rows beyond the row size: %v", err)
	}
	if mem.Reserve(1<<30) != nil {
		t.Errorf("the failed call keeps memory reserved")
	}
	ctx.Mem = pgfunc.NewAccountant(1 << 10)
	if _, err := pgfunc.Helper(ctx, pgfunc.HelperJsonTable, []pgtypes.Datum{"[" + strings.Repeat("1,", 999) + "1]", int64(2), string(plan)}); err == nil {
		t.Errorf("1 KiB of memory is enough")
	}
}
