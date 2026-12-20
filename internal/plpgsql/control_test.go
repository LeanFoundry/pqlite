package plpgsql

import (
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

func TestControlStatements(t *testing.T) {
	blk := mustParse(t, `BEGIN
<<outer>> FOR i IN REVERSE 10..1 BY 2 LOOP
  FOR r IN SELECT a, b FROM t WHERE c LOOP
    EXIT outer WHEN r.a > 1;
  END LOOP;
  FOR a, b IN SELECT 1, 2 LOOP CONTINUE; END LOOP;
END LOOP outer;
WHILE x < 3 LOOP x := x + 1; END LOOP;
LOOP EXIT; END LOOP;
CASE x WHEN 1, 2 THEN y := 1; WHEN 3 THEN y := 2; ELSE y := 3; END CASE;
CASE WHEN x < 0 THEN y := 1; END CASE;
END;`)
	if len(blk.Body) != 5 {
		t.Fatalf("len(Body) = %d", len(blk.Body))
	}
	fi, ok := blk.Body[0].(*ForIntStmt)
	if !ok || fi.Label != "outer" || fi.Var != "i" || !fi.Reverse || fi.Lower.Raw != "10" || fi.Upper.Raw != "1" || fi.Step == nil || fi.Step.Raw != "2" || fi.Line != 2 {
		t.Fatalf("Body[0] = %+v", blk.Body[0])
	}
	fq, ok := fi.Body[0].(*ForQueryStmt)
	if !ok || len(fq.Targets) != 1 || fq.Targets[0].Names[0] != "r" || fq.Query.SQL != "SELECT a, b FROM t WHERE c" || fq.Line != 3 {
		t.Fatalf("Body[0].Body[0] = %+v", fi.Body[0])
	}
	if ex, ok := fq.Body[0].(*ExitStmt); !ok || ex.Continue || ex.Label != "outer" || ex.Cond == nil || ex.Cond.Raw != "r.a > 1" || ex.Line != 4 {
		t.Fatalf("EXIT = %+v", fq.Body[0])
	}
	if f2, ok := fi.Body[1].(*ForQueryStmt); !ok || len(f2.Targets) != 2 {
		t.Fatalf("FOR a, b = %+v", fi.Body[1])
	}
	if w, ok := blk.Body[1].(*WhileStmt); !ok || w.Cond.Raw != "x < 3" {
		t.Fatalf("WHILE = %+v", blk.Body[1])
	}
	if l, ok := blk.Body[2].(*LoopStmt); !ok || len(l.Body) != 1 {
		t.Fatalf("LOOP = %+v", blk.Body[2])
	}
	c, ok := blk.Body[3].(*CaseStmt)
	if !ok || c.Expr == nil || c.Expr.Raw != "x" || len(c.Whens) != 2 || c.Whens[0].Expr.Raw != "1, 2" || !c.HasElse || len(c.Else) != 1 {
		t.Fatalf("CASE = %+v", blk.Body[3])
	}
	if c, ok := blk.Body[4].(*CaseStmt); !ok || c.Expr != nil || c.HasElse {
		t.Fatalf("searched CASE = %+v", blk.Body[4])
	}
}

// TestExitLabels: the checks that stmt_exit makes while parsing, with the position of the token that PostgreSQL names.
func TestExitLabels(t *testing.T) {
	for _, tc := range []struct {
		name, src, msg, at string
	}{
		{"exit outside a loop", "BEGIN EXIT; END;", "EXIT cannot be used outside a loop, unless it has a label", "EXIT;"},
		{"continue outside a loop", "BEGIN CONTINUE; END;", "CONTINUE cannot be used outside a loop", "CONTINUE;"},
		{"unknown label", "BEGIN LOOP EXIT nolabel; END LOOP; END;", `there is no label "nolabel" attached to any block or loop enclosing this statement`, "nolabel;"},
		{"label of a loop that has ended", "BEGIN <<a>> LOOP EXIT; END LOOP; LOOP EXIT a; END LOOP; END;", `there is no label "a" attached to any block or loop enclosing this statement`, "a;"},
		{"continue of a block", "BEGIN <<b>> BEGIN LOOP CONTINUE b; END LOOP; END; END;", `block label "b" cannot be used in CONTINUE`, "b;"},
	} {
		src := tc.src
		_, err := Parse(src)
		pe, ok := err.(*pgerr.Error)
		if !ok || pe.Code != pgerr.SyntaxError || pe.Message != tc.msg {
			t.Errorf("%s: %v", tc.name, err)
			continue
		}
		if want := strings.Index(src, tc.at) + 1; pe.Position != want {
			t.Errorf("%s: position %d, want %d", tc.name, pe.Position, want)
		}
	}
	for _, src := range []string{
		"BEGIN <<b>> BEGIN EXIT b; END; END;",
		"BEGIN LOOP BEGIN EXIT; END; END LOOP; END;",
		"BEGIN <<a>> LOOP <<b>> LOOP CONTINUE a; END LOOP b; END LOOP a; END;",
	} {
		if _, err := Parse(src); err != nil {
			t.Errorf("Parse(%q): %v", src, err)
		}
	}
}
