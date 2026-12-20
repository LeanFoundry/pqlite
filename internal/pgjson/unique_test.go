package pgjson

import (
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

func TestValidateUnique(t *testing.T) {
	for _, tc := range []struct {
		in   string
		code string // "" for valid
	}{
		{`{"a": 1, "b": 2}`, ""},
		{`{"a": {"a": 1}, "b": [{"a": 1}, {"a": 2}]}`, ""},
		{`[1, "a", null]`, ""},
		{`1`, ""},
		{`{"a": 1, "a": 2}`, pgerr.DuplicateJsonObjectKeyValue},
		{`{"a": 1, "\u0061": 2}`, pgerr.DuplicateJsonObjectKeyValue},
		{`[{"a": {"b": 1, "b": 2}}]`, pgerr.DuplicateJsonObjectKeyValue},
		{`{"a": 1, "a": }`, pgerr.InvalidTextRepresentation},
		{`{`, pgerr.InvalidTextRepresentation},
	} {
		err := ValidateUnique(tc.in)
		switch {
		case tc.code == "" && err != nil:
			t.Errorf("%s: %v", tc.in, err)
		case tc.code != "":
			if pe, ok := err.(*pgerr.Error); !ok || pe.Code != tc.code {
				t.Errorf("%s: got %v, want %s", tc.in, err, tc.code)
			}
		}
	}
}
