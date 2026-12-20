// Package pgerr is the error type every pqlite package returns to clients,
// plus the SQLSTATE constants.
package pgerr

import (
	"fmt"
	"strconv"
	"strings"
)

//go:generate go test -run 'TestGenerated(Codes|Names)AreCurrent' -update

// Error is a PostgreSQL error or notice as sent in ErrorResponse and
// NoticeResponse. Position and InternalPosition are 1-based character offsets; 0 means absent.
type Error struct {
	Severity, Code, Message, Detail, Hint, Where string
	Position                                     int
	InternalPosition                             int
	InternalQuery                                string
	Schema, Table, Column, DataType, Constraint  string
	// Input says how pg_input_is_valid takes this error when an input function returns it; see Soft.
	Input InputSoftness
}

// InputSoftness is whether an input function reports an error softly (errsave, ereturn), so that pg_input_is_valid
// answers false, or raises it, so that pg_input_is_valid raises it too.
type InputSoftness int8

const (
	// SoftByClass: soft if the SQLSTATE is a data exception (class 22) or program_limit_exceeded, which is the case
	// for the input function of nearly every type.
	SoftByClass InputSoftness = iota
	// SoftInput: soft whatever the SQLSTATE, as the syntax errors (42601) of the jsonpath scanner.
	SoftInput
	// HardInput: raised whatever the SQLSTATE, as the errors of numeric_in inside the jsonpath parser, which has no
	// error context to give it.
	HardInput
)

// Soft says that pg_input_is_valid answers false for this error of an input function and does not raise it.
func (e *Error) Soft() bool {
	switch e.Input {
	case SoftInput:
		return true
	case HardInput:
		return false
	}
	return strings.HasPrefix(e.Code, "22") || e.Code == ProgramLimitExceeded
}

// Field is one ErrorResponse/NoticeResponse field.
type Field struct {
	Code  byte
	Value string
}

// New returns an ERROR with the given SQLSTATE and formatted message.
func New(code, format string, args ...any) *Error {
	return &Error{Severity: "ERROR", Code: code, Message: fmt.Sprintf(format, args...)}
}

func (e *Error) Error() string { return e.Message }

// Fields returns the fields in PostgreSQL's wire order (elog.c
// send_message_to_frontend). S, V, C and M are always sent, the others only
// when set. Severity is sent as both S and V: pqlite messages are always in
// the C locale.
func (e *Error) Fields() []Field {
	msg := e.Message
	if msg == "" {
		msg = "missing error text"
	}
	out := []Field{{'S', e.Severity}, {'V', e.Severity}, {'C', e.Code}, {'M', msg}}
	var pos, ipos string
	if e.Position > 0 {
		pos = strconv.Itoa(e.Position)
	}
	if e.InternalPosition > 0 {
		ipos = strconv.Itoa(e.InternalPosition)
	}
	for _, f := range [...]Field{
		{'D', e.Detail}, {'H', e.Hint}, {'W', e.Where},
		{'s', e.Schema}, {'t', e.Table}, {'c', e.Column}, {'d', e.DataType},
		{'n', e.Constraint}, {'P', pos}, {'p', ipos}, {'q', e.InternalQuery},
	} {
		if f.Value != "" {
			out = append(out, f)
		}
	}
	return out
}

// AppendBody appends the ErrorResponse body to b: each field as its code byte
// and NUL-terminated value, then a final NUL.
func (e *Error) AppendBody(b []byte) []byte {
	for _, f := range e.Fields() {
		b = append(b, f.Code)
		b = append(b, f.Value...)
		b = append(b, 0)
	}
	return append(b, 0)
}

// UnsupportedSuffix ends the message of every feature that pqlite lacks, so that a client sees that the limit is
// pqlite's and not PostgreSQL's. The 0A000 that PostgreSQL itself raises keeps PostgreSQL's text.
const UnsupportedSuffix = " is not supported in pqlite yet"

// Unsupported returns the 0A000 for a feature that pqlite does not have: "<what> is not supported in pqlite yet".
// what is a format and its arguments, in the singular; UnsupportedPlural has "are".
func Unsupported(what string, args ...any) *Error {
	return New(FeatureNotSupported, "%s", fmt.Sprintf(what, args...)+UnsupportedSuffix)
}

// UnsupportedPlural is Unsupported for a subject in the plural.
func UnsupportedPlural(what string, args ...any) *Error {
	return New(FeatureNotSupported, "%s", fmt.Sprintf(what, args...)+" are not supported in pqlite yet")
}

// formWhat is the subject of the 0A000 of a statement whose form pqlite does not run and whose code cannot say which
// feature it is; the session names the statement with NameStatement.
const formWhat = "this form of the statement"

// UnsupportedForm is the 0A000 for a form of a statement that pqlite does not run: see NameStatement.
func UnsupportedForm() *Error { return Unsupported(formWhat) }

// NameStatement gives an UnsupportedForm that err is the command tag of the statement that raised it ("this form
// of ALTER TABLE is not supported in pqlite yet"); it returns any other error unchanged.
func NameStatement(err error, tag string) error {
	pe, ok := err.(*Error)
	if !ok || pe.Code != FeatureNotSupported || pe.Message != formWhat+UnsupportedSuffix || tag == "" || tag == "???" {
		return err
	}
	named := *pe
	named.Message = "this form of " + tag + UnsupportedSuffix
	return &named
}

// NeedWriter is the code of the error that a function raises when the statement that calls it holds no writer and must run
// again on it. It is no SQLSTATE of PostgreSQL: no EXCEPTION handler of PL/pgSQL catches it, and it never reaches the
// client, as the session runs the statement again.
const NeedWriter = "XXPQW"

// NoRecovery is the 55000 of a recovery control function, pg_promote, on a server that is not in recovery.
func NoRecovery() *Error {
	e := New(ObjectNotInPrerequisiteState, "recovery is not in progress")
	e.Hint = "Recovery control functions can only be executed during recovery."
	return e
}

// PqliteInternal returns the XX000 for a failure inside pqlite or SQLite that is not an error in the client's
// statement: the text says it is pqlite's, and the hint tells the client not to look for a mistake of its own.
func PqliteInternal(format string, args ...any) *Error {
	e := New(InternalError, "pqlite internal error: "+format, args...)
	e.Hint = "This is a limitation or a bug of pqlite, not a mistake in the statement."
	return e
}
