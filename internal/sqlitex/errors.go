package sqlitex

import (
	"context"
	"errors"
	"strconv"
	"strings"

	"github.com/LeanFoundry/pqlite/third_party/liustack-sqlite"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// SQLite result codes, primary and extended (sqlite.org/rescode.html).
const (
	codeBusy             = 5
	codeLocked           = 6
	codeNoMem            = 7
	codeInterrupt        = 9
	codeIOErr            = 10
	codeCorrupt          = 11
	codeFull             = 13
	codeTooBig           = 18
	codeNotADB           = 26
	codeBusySnapshot     = 517  // SQLITE_BUSY_SNAPSHOT
	codeConstraintCheck  = 275  // SQLITE_CONSTRAINT_CHECK
	codeConstraintFK     = 787  // SQLITE_CONSTRAINT_FOREIGNKEY
	codeConstraintNotNul = 1299 // SQLITE_CONSTRAINT_NOTNULL
	codeConstraintPK     = 1555 // SQLITE_CONSTRAINT_PRIMARYKEY
	codeConstraintTrig   = 1811 // SQLITE_CONSTRAINT_TRIGGER, which a RESTRICT action raises
	codeConstraintUnique = 2067 // SQLITE_CONSTRAINT_UNIQUE
)

// CodeForeignKey is the code of a foreign key that SQLite finds broken at the end of a statement or of the transaction.
const CodeForeignKey = codeConstraintFK

// ConstraintError is the error of a statement that SQLite rejected for a constraint. Code is the
// extended result code and Text SQLite's message, which MapError discards; Err is what MapError
// returns. Unwrap gives Err, so errors.As finds the *pgerr.Error as before.
type ConstraintError struct {
	Code int
	Text string
	Err  *pgerr.Error
}

func (e *ConstraintError) Error() string { return e.Err.Error() }
func (e *ConstraintError) Unwrap() error { return e.Err }

// MapError converts an error from SQLite, from a context or from Go into a
// *pgerr.Error following the table in section 7 of the plan. A *pgerr.Error
// passes through unchanged. The constraint messages carry no relation or column
// names: SQLite does not give them in a usable form, and the replay of section 7
// fills them in.
func MapError(err error) *pgerr.Error {
	var pe *pgerr.Error
	if errors.As(err, &pe) {
		return pe
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return pgerr.New(pgerr.QueryCanceled, "canceling statement due to statement timeout")
	}
	if errors.Is(err, context.Canceled) {
		return pgerr.New(pgerr.QueryCanceled, "canceling statement due to user request")
	}
	var se *sqlite.Error
	if errors.As(err, &se) {
		return mapCode(se.ExtendedCode(), se.Error())
	}
	return pgerr.PqliteInternal("%s", err.Error())
}

// sqliteText is the message that SQLite gives for se, for example "UNIQUE constraint failed: t.a". The
// driver builds its text as "sqlite: <message> (<extended code>)" and has no accessor for the message alone.
func sqliteText(se *sqlite.Error) string { return trimText(se.ExtendedCode(), se.Error()) }

// trimText is sqliteText of the error text that the driver built for code.
func trimText(code int, text string) string {
	msg := strings.TrimSuffix(text, " ("+strconv.Itoa(code)+")")
	if _, text, ok := strings.Cut(msg, ": "); ok {
		return text
	}
	return msg
}

// cancelErr maps a finished context to its error: the context's cause if it is
// a *pgerr.Error, else 57014.
func cancelErr(ctx context.Context) *pgerr.Error {
	if pe, ok := context.Cause(ctx).(*pgerr.Error); ok {
		return pe
	}
	return MapError(ctx.Err())
}

// mapCode maps a SQLite result code (extended codes are on) and its text.
func mapCode(code int, text string) *pgerr.Error {
	switch code {
	case codeConstraintUnique, codeConstraintPK:
		return pgerr.New(pgerr.UniqueViolation, "duplicate key value violates unique constraint")
	case codeConstraintNotNul:
		return pgerr.New(pgerr.NotNullViolation, "null value violates not-null constraint")
	case codeConstraintCheck:
		return pgerr.New(pgerr.CheckViolation, "new row violates check constraint")
	case codeConstraintFK:
		return pgerr.New(pgerr.ForeignKeyViolation, "insert or update violates foreign key constraint")
	case codeConstraintTrig:
		return pgerr.New(pgerr.RestrictViolation, "update or delete violates foreign key constraint")
	case codeBusySnapshot:
		return pgerr.New(pgerr.TRSerializationFailure, "could not serialize access due to concurrent update")
	}
	switch code & 0xff {
	case codeBusy:
		if strings.Contains(text, "SQL statements in progress") {
			return pgerr.PqliteInternal("%s", trimText(code, text))
		}
		return pgerr.New(pgerr.LockNotAvailable, "could not obtain lock")
	case codeLocked:
		return pgerr.New(pgerr.ObjectInUse, "object is being used by active queries in this session")
	case codeInterrupt:
		return pgerr.New(pgerr.QueryCanceled, "canceling statement due to user request")
	case codeNoMem:
		return pgerr.New(pgerr.OutOfMemory, "out of memory")
	case codeFull:
		return pgerr.New(pgerr.DiskFull, "could not extend file")
	case codeTooBig:
		return pgerr.New(pgerr.ProgramLimitExceeded, "row is too big: maximum size %d", MaxRowSize) // hio.c:538 of PostgreSQL 18.7, minus the row's size
	case codeIOErr:
		return pgerr.New(pgerr.IoError, "%s", text)
	case codeCorrupt, codeNotADB:
		return pgerr.New(pgerr.DataCorrupted, "%s", text)
	}
	return mapMessage(trimText(code, text))
}

// mapMessage maps the message of a SQLite error that has no code of its own, which is every error that SQLite
// finds in the SQL that pqlite wrote: a statement that SQLite cannot run is a limit or a gap of pqlite, and the
// client sees it as one.
func mapMessage(msg string) *pgerr.Error {
	if where, ok := strings.CutPrefix(msg, "non-deterministic functions prohibited in "); ok {
		return pgerr.Unsupported("%s%s", nonDeterministicPrefix, where)
	}
	for _, limit := range limitTexts {
		if strings.HasPrefix(msg, limit) {
			e := pgerr.New(pgerr.ProgramLimitExceeded, "%s%s", limitPrefix, msg)
			e.Hint = "SQLite's limit on the size of a statement."
			return e
		}
	}
	return pgerr.PqliteInternal("%s", msg)
}

// EmittedSQLFault reports whether pe, the mapped error of a statement that pqlite emitted, says that the emitted SQL is
// wrong or beyond SQLite's limits, so that the log gets the statement: the client sees these as pqlite's own.
func EmittedSQLFault(pe *pgerr.Error) bool {
	return pe.Code == pgerr.InternalError || pe.Code == pgerr.ProgramLimitExceeded && strings.HasPrefix(pe.Message, limitPrefix) ||
		pe.Code == pgerr.FeatureNotSupported && strings.HasPrefix(pe.Message, nonDeterministicPrefix)
}

const (
	limitPrefix            = "pqlite limit exceeded: "
	nonDeterministicPrefix = "a function that SQLite cannot treat as deterministic in "
)

// limitTexts begin the messages of the limits on the size of a statement (sqlite.org/limits.html).
var limitTexts = []string{
	"too many terms in compound SELECT", "too many columns", "too many arguments on function", "too many SQL variables",
	"expression tree is too large", "parser stack overflow", "too many terms in ORDER BY clause", "too many terms in GROUP BY clause",
	"too many levels of trigger recursion", "too many attached databases", "LIKE or GLOB pattern too complex",
}
