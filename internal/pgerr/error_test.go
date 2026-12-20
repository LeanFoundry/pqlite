package pgerr

import (
	"reflect"
	"testing"
)

func TestNew(t *testing.T) {
	e := New(UniqueViolation, "duplicate key %q (%d)", "k", 3)
	if e.Severity != "ERROR" || e.Code != "23505" || e.Message != `duplicate key "k" (3)` {
		t.Fatalf("got %+v", e)
	}
	if e.Error() != e.Message {
		t.Fatalf("Error() = %q", e.Error())
	}
}

func TestFieldsOrder(t *testing.T) {
	e := &Error{
		Severity: "ERROR", Code: "23505", Message: "m", Detail: "d", Hint: "h",
		Position: 7, InternalPosition: 15, InternalQuery: "select 1",
		Where: "w", Schema: "s", Table: "t", Column: "c",
		DataType: "dt", Constraint: "n",
	}
	want := []Field{
		{'S', "ERROR"}, {'V', "ERROR"}, {'C', "23505"}, {'M', "m"}, {'D', "d"},
		{'H', "h"}, {'W', "w"}, {'s', "s"}, {'t', "t"}, {'c', "c"},
		{'d', "dt"}, {'n', "n"}, {'P', "7"}, {'p', "15"}, {'q', "select 1"},
	}
	if got := e.Fields(); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v\nwant %v", got, want)
	}
}

func TestFieldsOmitEmpty(t *testing.T) {
	e := New(SyntaxError, "bad")
	want := []Field{{'S', "ERROR"}, {'V', "ERROR"}, {'C', "42601"}, {'M', "bad"}}
	if got := e.Fields(); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v\nwant %v", got, want)
	}
}

func TestFieldsMissingMessage(t *testing.T) {
	e := &Error{Severity: "ERROR", Code: InternalError}
	want := []Field{{'S', "ERROR"}, {'V', "ERROR"}, {'C', "XX000"}, {'M', "missing error text"}}
	if got := e.Fields(); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v\nwant %v", got, want)
	}
}

func TestAppendBody(t *testing.T) {
	e := &Error{Severity: "FATAL", Code: "28P01", Message: "bad pw", Position: 12, Hint: "é", Where: "w"}
	got := e.AppendBody([]byte("x"))
	want := "x" + "SFATAL\x00VFATAL\x00C28P01\x00Mbad pw\x00Hé\x00Ww\x00P12\x00" + "\x00"
	if string(got) != want {
		t.Fatalf("got %q\nwant %q", got, want)
	}
}

func TestSoft(t *testing.T) {
	for _, c := range []struct {
		err  *Error
		want bool
	}{
		{New(InvalidTextRepresentation, "x"), true},
		{New(NumericValueOutOfRange, "x"), true},
		{New(ProgramLimitExceeded, "x"), true},
		{New(SyntaxError, "x"), false},
		{&Error{Code: SyntaxError, Input: SoftInput}, true},
		{&Error{Code: NumericValueOutOfRange, Input: HardInput}, false},
	} {
		if got := c.err.Soft(); got != c.want {
			t.Errorf("%s with Input %d: Soft = %v, want %v", c.err.Code, c.err.Input, got, c.want)
		}
	}
}
