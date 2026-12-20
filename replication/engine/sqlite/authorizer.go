package sqlite

import (
	"slices"
	"strings"

	"github.com/LeanFoundry/pqlite/third_party/liustack-sqlite/raw"
)

// Authorizer action codes from sqlite3.h. They are part of SQLite's stable
// interface.
const (
	actCreateIndex       = 1
	actCreateTable       = 2
	actCreateTempIndex   = 3
	actCreateTempTable   = 4
	actCreateTempTrigger = 5
	actCreateTempView    = 6
	actCreateTrigger     = 7
	actCreateView        = 8
	actDelete            = 9
	actDropIndex         = 10
	actDropTable         = 11
	actDropTempIndex     = 12
	actDropTempTable     = 13
	actDropTempTrigger   = 14
	actDropTempView      = 15
	actDropTrigger       = 16
	actDropView          = 17
	actInsert            = 18
	actPragma            = 19
	actTransaction       = 22
	actUpdate            = 23
	actAttach            = 24
	actDetach            = 25
	actAlterTable        = 26
	actReindex           = 27
	actAnalyze           = 28
	actCreateVTable      = 29
	actDropVTable        = 30
	actFunction          = 31
)

// Flags the authorizer sets in authState.flags while a statement is
// prepared.
const (
	flagWrite uint32 = 1 << iota // the statement changes rows or the schema
	flagDDL                      // the statement changes the schema or a header value no changeset carries
)

// Authorizer modes.
const (
	modeRecord uint32 = iota // record what the statement does, deny only what no draft may do
	modeDeny                 // deny everything that can differ between nodes
)

// authState is what the authorizer saw while SQLite prepared the
// statements since the draft or apply cleared it.
type authState struct {
	flags uint32
	fn    uint32 // 1 + index in nondeterministic of the first such function seen, 0 for none
	mode  uint32
	// inserted and changed are the tables that statements inserted into or
	// updated/deleted from (directly or through triggers). A statement list
	// replays column defaults on every node, so Commit checks these tables
	// for defaults that call nondeterministic functions.
	inserted, changed []string
}

// nondeterministic lists the SQL functions whose result can differ between
// nodes or between runs. A statement list replays on every node, so a
// statement that calls one of them is rejected. SQLite reports the CURRENT_*
// keywords as functions with these names.
var nondeterministic = [...]string{
	"random", "randomblob",
	"date", "time", "datetime", "julianday", "unixepoch", "strftime", "timediff",
	"current_date", "current_time", "current_timestamp",
	"changes", "total_changes", "last_insert_rowid",
}

// nondeterministicIndex returns the 1-based index of name in
// nondeterministic, or 0.
func nondeterministicIndex(name string) uint32 {
	for i, n := range nondeterministic {
		if strings.EqualFold(n, name) {
			return uint32(i) + 1
		}
	}
	return 0
}

// deniedPragma reports pragmas that must not run in a replicated
// transaction: they change connection state or the file layout.
func deniedPragma(name string, hasArg bool) bool {
	switch strings.ToLower(name) {
	case "wal_checkpoint", "locking_mode", "writable_schema", "query_only":
		return true
	case "journal_mode", "synchronous", "trusted_schema", "wal_autocheckpoint", "journal_size_limit", "temp_store", "ignore_check_constraints", "recursive_triggers", "page_size", "auto_vacuum", "incremental_vacuum", "secure_delete", "cell_size_check":
		return hasArg
	}
	return false
}

// headerPragma reports pragmas that write a value into the database header,
// which a changeset does not carry.
func headerPragma(name string, hasArg bool) bool {
	if !hasArg {
		return false
	}
	switch strings.ToLower(name) {
	case "user_version", "application_id", "schema_version":
		return true
	}
	return false
}

// authorize is the SQLite authorizer. In record mode it notes writes,
// schema changes and calls to nondeterministic functions in st and denies
// only what no replicated transaction may do. In deny mode it also denies
// the nondeterministic functions.
func (st *authState) authorize(a raw.Action) int {
	switch a.Op {
	case actInsert:
		st.flags |= flagWrite
		if st.mode == modeRecord {
			st.inserted = noteTable(st.inserted, a.A)
		}
	case actUpdate, actDelete:
		st.flags |= flagWrite
		if st.mode == modeRecord {
			st.changed = noteTable(st.changed, a.A)
		}
	case actCreateIndex, actCreateTable, actCreateTempIndex, actCreateTempTable, actCreateTempTrigger,
		actCreateTempView, actCreateTrigger, actCreateView, actDropIndex, actDropTable, actDropTempIndex,
		actDropTempTable, actDropTempTrigger, actDropTempView, actDropTrigger, actDropView,
		actAlterTable, actReindex, actAnalyze, actCreateVTable, actDropVTable:
		st.flags |= flagWrite | flagDDL
	case actAttach, actDetach, actTransaction:
		return raw.AuthDeny
	case actPragma:
		if deniedPragma(a.A, a.HasB) {
			return raw.AuthDeny
		}
		if headerPragma(a.A, a.HasB) {
			st.flags |= flagWrite | flagDDL
		}
	case actFunction:
		// A function of a column default is checked at Commit
		// (checkDefaults, checkChanged), where the tables say which
		// defaults a statement can run.
		if a.Default {
			break
		}
		if i := nondeterministicIndex(a.B); i != 0 {
			if st.mode == modeDeny {
				return raw.AuthDeny
			}
			if st.fn == 0 {
				st.fn = i
			}
		}
	}
	return raw.AuthOK
}

func noteTable(tables []string, table string) []string {
	if strings.HasPrefix(strings.ToLower(table), "sqlite_") || slices.Contains(tables, table) {
		return tables
	}
	return append(tables, table)
}

// callsFunction reports whether the lower-case SQL text calls name, as a
// whole word, with or without an argument list for the CURRENT_ keywords.
func callsFunction(lower, name string) bool {
	word := func(c byte) bool { return c == '_' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' }
	for from := 0; ; {
		i := strings.Index(lower[from:], name)
		if i < 0 {
			return false
		}
		i += from
		end := i + len(name)
		from = end
		if i > 0 && word(lower[i-1]) {
			continue
		}
		if strings.HasPrefix(name, "current_") {
			if end == len(lower) || !word(lower[end]) {
				return true
			}
			continue
		}
		rest := strings.TrimLeft(lower[end:], " \t\r\n")
		if strings.HasPrefix(rest, "(") {
			return true
		}
	}
}

// nondeterministicDefault returns the first nondeterministic function that
// a column default expression calls, or "".
func nondeterministicDefault(expr string) string {
	lower := strings.ToLower(expr)
	for _, n := range nondeterministic {
		if callsFunction(lower, n) {
			return n
		}
	}
	return ""
}

// setAuthorizer installs the authorizer on h in the given mode and returns
// its state, which the caller reads and finally releases with
// clearAuthorizer.
func setAuthorizer(h handle, mode uint32) *authState {
	st := &authState{mode: mode}
	h.SetAuthorizer(st.authorize)
	return st
}

func clearAuthorizer(h handle) { h.SetAuthorizer(nil) }
