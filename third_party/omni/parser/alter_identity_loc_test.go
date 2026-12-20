package parser

import (
	"reflect"
	"testing"

	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// TestAlterIdentityOptionLoc pins that each option of ALTER COLUMN ... SET <sequence option>, RESTART and
// SET GENERATED has the location of its first token (gram.y's @1), which the analysis of a repeated option reports.
func TestAlterIdentityOptionLoc(t *testing.T) {
	const sql = `ALTER TABLE t ALTER COLUMN w SET START 1 SET SEQUENCE NAME foo RESTART WITH 5 SET GENERATED ALWAYS`
	list, err := Parse(sql)
	if err != nil {
		t.Fatalf("Parse(%q): %v", sql, err)
	}
	var got []string
	nodes.Inspect(list, func(n nodes.Node) bool {
		if d, ok := n.(*nodes.DefElem); ok {
			if d.Loc.Start < 0 || d.Loc.End < d.Loc.Start || d.Loc.End > len(sql) {
				got = append(got, "<NoLoc>")
			} else {
				got = append(got, sql[d.Loc.Start:d.Loc.End])
			}
		}
		return true
	})
	want := []string{"START 1", "SEQUENCE NAME foo", "RESTART WITH 5", "SET GENERATED ALWAYS"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("option texts %q, want %q", got, want)
	}
}
