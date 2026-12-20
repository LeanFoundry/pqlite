package plpgsql

import (
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// TestUnknownCondition: a condition name that errcodes.txt lacks is 42704 at compile time, without a position and with
// the line of the condition as the CONTEXT that CompileError makes (the bodies of exception.sql and raise.sql).
func TestUnknownCondition(t *testing.T) {
	for _, tc := range []struct {
		name, src string
		line      int
	}{
		{"handler", "\nBEGIN\n    NULL;\nEXCEPTION WHEN no_such_condition_xyz THEN\n    NULL;\nEND;\n", 4},
		{"raise", "\nBEGIN\n    RAISE no_such_condition_xyz;\nEND;\n", 3},
	} {
		_, err := Parse(tc.src)
		if err == nil {
			t.Fatalf("%s: Parse succeeded", tc.name)
		}
		pe, ok := CompileError(err, "f").(*pgerr.Error)
		if !ok {
			t.Fatalf("%s: CompileError gave %T", tc.name, CompileError(err, "f"))
		}
		want := `compilation of PL/pgSQL function "f" near line ` + string(rune('0'+tc.line))
		if pe.Code != pgerr.UndefinedObject || pe.Message != `unrecognized exception condition "no_such_condition_xyz"` || pe.Position != 0 || pe.Where != want {
			t.Errorf("%s: %+v", tc.name, pe)
		}
	}
	for _, src := range []string{"BEGIN NULL; EXCEPTION WHEN OTHERS THEN NULL; END;", "BEGIN NULL; EXCEPTION WHEN data_exception OR SQLSTATE '23505' THEN NULL; END;"} {
		if _, err := Parse(src); err != nil {
			t.Errorf("Parse(%q): %v", src, err)
		}
	}
}
