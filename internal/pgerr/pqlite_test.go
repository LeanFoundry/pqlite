package pgerr

import "testing"

func TestUnsupported(t *testing.T) {
	e := Unsupported("function %s", "sha256")
	if e.Code != FeatureNotSupported || e.Message != "function sha256 is not supported in pqlite yet" {
		t.Errorf("Unsupported = %+v", e)
	}
	e = UnsupportedPlural("system columns")
	if e.Code != FeatureNotSupported || e.Message != "system columns are not supported in pqlite yet" {
		t.Errorf("UnsupportedPlural = %+v", e)
	}
	// A percent sign in the subject is not a verb.
	if e := Unsupported("%s", "50%d"); e.Message != "50%d is not supported in pqlite yet" {
		t.Errorf("Unsupported with a percent sign = %q", e.Message)
	}
}

func TestNameStatement(t *testing.T) {
	err := error(UnsupportedForm())
	if got := NameStatement(err, "ALTER TABLE").Error(); got != "this form of ALTER TABLE is not supported in pqlite yet" {
		t.Errorf("named = %q", got)
	}
	if got := NameStatement(UnsupportedForm(), "").Error(); got != "this form of the statement is not supported in pqlite yet" {
		t.Errorf("without a tag = %q", got)
	}
	// Other errors are untouched, as is nil.
	other := Unsupported("COPY %s", "format")
	if got := NameStatement(other, "COPY"); got != error(other) {
		t.Errorf("another 0A000 changed to %v", got)
	}
	if got := NameStatement(nil, "COPY"); got != nil {
		t.Errorf("nil became %v", got)
	}
}

func TestPqliteInternal(t *testing.T) {
	e := PqliteInternal("no such table: %s", "x")
	if e.Code != InternalError || e.Message != "pqlite internal error: no such table: x" || e.Hint == "" {
		t.Errorf("PqliteInternal = %+v", e)
	}
}
