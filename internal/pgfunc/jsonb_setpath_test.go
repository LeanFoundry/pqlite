package pgfunc_test

import (
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

// The expected texts and errors are those of tests/golden/types/json/jsonb_modify.out (recorded from 18.7).
func TestJSONBSetPath(t *testing.T) {
	text := func(s string) pgtypes.Datum { return arrayDatum(t, pgoid.TEXTARRAYOID, s) }
	yes, no := int64(1), int64(0)
	runCases(t, []fcase{
		{pgoid.F_JSONB_SET, args(`{"a": 1}`, text("{a}"), `2`, yes), `{"a": 2}`, ""},
		{pgoid.F_JSONB_SET, args(`{"a": 1}`, text("{b}"), `2`, yes), `{"a": 1, "b": 2}`, ""},
		{pgoid.F_JSONB_SET, args(`{"a": 1}`, text("{b}"), `2`, no), `{"a": 1}`, ""},
		{pgoid.F_JSONB_SET, args(`{"a": 1}`, text("{}"), `2`, yes), `{"a": 1}`, ""},
		{pgoid.F_JSONB_SET, args(`{}`, text("{a}"), `null`, yes), `{"a": null}`, ""},
		{pgoid.F_JSONB_SET, args(`[1, 2, 3]`, text("{-5}"), `"x"`, yes), `["x", 1, 2, 3]`, ""},
		{pgoid.F_JSONB_SET, args(`[1, 2, 3]`, text("{5}"), `"x"`, no), `[1, 2, 3]`, ""},
		{pgoid.F_JSONB_SET, args(`"a"`, text("{a}"), `1`, yes), nil, "22023 cannot set path in scalar"},
		{pgoid.F_JSONB_SET, args(`[1]`, text("{x}"), `1`, yes), nil, `22P02 path element at position 1 is not an integer: "x"`},
		{pgoid.F_JSONB_SET, args(`{"a": 1}`, text("{a,NULL}"), `1`, yes), nil, "22004 path element at position 2 is null"},
		{pgoid.F_JSONB_SET, args(`{"a": 1}`, text("{{a},{b}}"), `1`, yes), nil, "2202E wrong number of array subscripts"},
		{pgoid.F_JSONB_INSERT, args(`{"a": [0, 1, 2]}`, text("{a,1}"), `"new"`, no), `{"a": [0, "new", 1, 2]}`, ""},
		{pgoid.F_JSONB_INSERT, args(`{"a": [0, 1, 2]}`, text("{a,1}"), `"new"`, yes), `{"a": [0, 1, "new", 2]}`, ""},
		{pgoid.F_JSONB_INSERT, args(`{"a": 1}`, text("{}"), `2`, no), `{"a": 1}`, ""},
		{pgoid.F_JSONB_INSERT, args(`[]`, text("{0}"), `1`, no), `[1]`, ""},
		{pgoid.F_JSONB_INSERT, args(`{"a": 1}`, text("{a}"), `2`, no), nil, "22023 cannot replace existing key"},
		{pgoid.F_JSONB_INSERT, args(`1`, text("{a}"), `2`, no), nil, "22023 cannot set path in scalar"},
		{pgoid.F_JSONB_DELETE_PATH, args(`{"a": [1, 2, 3]}`, text("{a,-1}")), `{"a": [1, 2]}`, ""},
		{pgoid.F_JSONB_DELETE_PATH, args(`{"a": 1}`, text("{}")), `{"a": 1}`, ""},
		{pgoid.F_JSONB_DELETE_PATH, args(`"a"`, text("{a}")), nil, "22023 cannot delete path in scalar"},
		{pgoid.F_JSONB_DELETE_PATH, args(`{"a": 1}`, text("{NULL}")), nil, "22004 path element at position 1 is null"},
		{pgoid.F_JSONB_DELETE_PATH, args(`[1, 2]`, text("{x}")), nil, `22P02 path element at position 1 is not an integer: "x"`},
	})
}
