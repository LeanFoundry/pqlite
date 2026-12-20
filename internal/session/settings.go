// Package session holds a connection's configuration settings (PostgreSQL's
// GUCs) and serves SET, SET LOCAL, RESET, SHOW and SHOW ALL with PostgreSQL
// 18.7's parsing, units, transaction scoping and error texts. Handler and
// Session implement wire.Handler and wire.Session; every other statement is
// still answered with 0A000 until the pipeline (WP1.7) takes over.
package session

import "github.com/LeanFoundry/pqlite/internal/pgerr"

// kind is the type of a setting's value.
type kind uint8

const (
	kBool kind = iota
	kInt
	kString
	kEnum
)

// gucContext says when a setting may change (guc.h GucContext).
type gucContext uint8

const (
	ctxInternal   gucContext = iota // never: reports a fact about the server
	ctxPostmaster                   // server start only
	ctxSighup                       // server start or reload, not per session
	ctxSuset                        // SET by a superuser
	ctxUser                         // SET by anyone
)

// flags are the GUC_* flags pqlite needs.
type flags uint8

const (
	fReport     flags = 1 << iota // sent to the client in ParameterStatus
	fNoShowAll                    // not listed by SHOW ALL
	fNoReset                      // RESET is an error
	fNoResetAll                   // RESET ALL leaves it alone
	fListInput                    // SET takes a comma-separated list
	fListQuote                    // list elements are quoted as identifiers
	fIsName                       // truncated to a name's 63 bytes
)

// def describes one built-in setting.
type def struct {
	name string // canonical spelling, as SHOW and ParameterStatus print it
	kind kind
	unit string // base unit of an int: "ms", "s" or "kB"; "" if none
	boot string // default, in any form SET accepts
	ctx  gucContext
	fl   flags
	// min and max bound an int, in base units.
	min, max int64
	enum     []string    // the values of an enum, as listed in the error hint
	alias    [][2]string // hidden spellings of an enum value, each with the value it stands for
	// check validates and canonicalises a string setting. in is the value
	// being set; the return value is what gets stored.
	check func(s *Session, v *gucVar, in string) (string, *checkError)
	// hook is the check hook of a bool or enum setting that depends on the state of the transaction. It
	// sees the value being set, already parsed; v still has the old one. A non-nil result refuses the change.
	hook func(s *Session, v *gucVar, val string) *pgerr.Error
	desc string
}

const maxInt32 = 1<<31 - 1

// isolationLevels are the values of the isolation settings, in the order of isolation_level_options
// (guc_tables.c:217).
var isolationLevels = []string{"serializable", "repeatable read", "read committed", "read uncommitted"}

// builtins lists the settings of this server in the order of their names with
// case ignored: index searches it by binary search and SHOW ALL lists it in
// that order. They are the settings psql, pg_regress, pgx and lib/pq read or
// set, the ParameterStatus set of wire.DefaultParams, and the limits of plan
// section 5. Types, contexts, bounds and descriptions are PostgreSQL 18.7's
// (pg_settings of the reference server); the defaults are those of a
// PostgreSQL initdb in UTF-8, except where section 5 sets pqlite's.
var builtins = []def{
	{name: "allow_in_place_tablespaces", kind: kBool, boot: "off", ctx: ctxSuset,
		desc: "Allows tablespaces directly inside pg_tblspc, for testing."},
	{name: "application_name", kind: kString, ctx: ctxUser, fl: fReport | fIsName,
		check: checkApplicationName, desc: "Sets the application name to be reported in statistics and logs."},
	{name: "authentication_timeout", kind: kInt, unit: "s", boot: "30s", ctx: ctxSighup, min: 1, max: 600,
		desc: "Sets the maximum allowed time to complete client authentication."},
	{name: "block_size", kind: kInt, boot: "8192", ctx: ctxInternal, min: 8192, max: 8192,
		desc: "Shows the size of a disk block."},
	{name: "bytea_output", kind: kEnum, boot: "hex", ctx: ctxUser, enum: []string{"escape", "hex"},
		desc: "Sets the output format for bytea."},
	{name: "check_function_bodies", kind: kBool, boot: "on", ctx: ctxUser,
		desc: "Check routine bodies during CREATE FUNCTION and CREATE PROCEDURE."},
	{name: "client_encoding", kind: kString, boot: "UTF8", ctx: ctxUser, fl: fReport | fIsName,
		check: checkClientEncoding, desc: "Sets the client's character set encoding."},
	{name: "client_min_messages", kind: kEnum, boot: "notice", ctx: ctxUser,
		enum:  []string{"debug5", "debug4", "debug3", "debug2", "debug1", "log", "notice", "warning", "error"},
		alias: [][2]string{{"info", "info"}},
		desc:  "Sets the message levels that are sent to the client."},
	{name: "DateStyle", kind: kString, boot: "ISO, MDY", ctx: ctxUser, fl: fReport | fListInput,
		check: checkDateStyle, desc: "Sets the display format for date and time values."},
	{name: "default_table_access_method", kind: kString, boot: "heap", ctx: ctxUser,
		check: checkTableAccessMethod, desc: "Sets the default table access method for new tables."},
	{name: "default_tablespace", kind: kString, ctx: ctxUser, fl: fIsName, check: checkDefaultTablespace,
		desc: "Sets the default tablespace to create tables and indexes in."},
	{name: "default_transaction_deferrable", kind: kBool, boot: "off", ctx: ctxUser,
		desc: "Sets the default deferrable status of new transactions."},
	{name: "default_transaction_isolation", kind: kEnum, boot: "read committed", ctx: ctxUser, enum: isolationLevels,
		desc: "Sets the transaction isolation level of each new transaction."},
	{name: "default_transaction_read_only", kind: kBool, boot: "off", ctx: ctxUser, fl: fReport,
		desc: "Sets the default read-only status of new transactions."},
	{name: "default_with_oids", kind: kBool, boot: "off", ctx: ctxUser, fl: fNoShowAll, hook: checkDefaultWithOids,
		desc: "WITH OIDS is no longer supported; this can only be false."},
	{name: "extra_float_digits", kind: kInt, boot: "1", ctx: ctxUser, min: -15, max: 3,
		desc: "Sets the number of digits displayed for floating-point values."},
	{name: "idle_in_transaction_session_timeout", kind: kInt, unit: "ms", boot: "60s", ctx: ctxUser, max: maxInt32,
		desc: "Sets the maximum allowed idle time between queries, when in a transaction."},
	{name: "idle_session_timeout", kind: kInt, unit: "ms", boot: "0", ctx: ctxUser, max: maxInt32,
		desc: "Sets the maximum allowed idle time between queries, when not in a transaction."},
	{name: "in_hot_standby", kind: kBool, boot: "off", ctx: ctxInternal, fl: fReport,
		desc: "Shows whether hot standby is currently active."},
	{name: "integer_datetimes", kind: kBool, boot: "on", ctx: ctxInternal, fl: fReport,
		desc: "Shows whether datetimes are integer based."},
	{name: "IntervalStyle", kind: kEnum, boot: "postgres", ctx: ctxUser, fl: fReport,
		enum: []string{"postgres", "postgres_verbose", "sql_standard", "iso_8601"},
		desc: "Sets the display format for interval values."},
	{name: "is_superuser", kind: kBool, boot: "on", ctx: ctxInternal, fl: fReport | fNoShowAll | fNoResetAll,
		desc: "Shows whether the current user is a superuser."},
	{name: "lc_messages", kind: kString, boot: "C", ctx: ctxSuset, check: checkLocale,
		desc: "Sets the language in which messages are displayed."},
	{name: "lc_monetary", kind: kString, boot: "C", ctx: ctxUser, check: checkLocale,
		desc: "Sets the locale for formatting monetary amounts."},
	{name: "lc_numeric", kind: kString, boot: "C", ctx: ctxUser, check: checkLocale,
		desc: "Sets the locale for formatting numbers."},
	{name: "lc_time", kind: kString, boot: "C", ctx: ctxUser, check: checkLocale,
		desc: "Sets the locale for formatting date and time values."},
	{name: "lock_timeout", kind: kInt, unit: "ms", boot: "30s", ctx: ctxUser, max: maxInt32,
		desc: "Sets the maximum allowed duration of any wait for a lock."},
	{name: "max_connections", kind: kInt, boot: "128", ctx: ctxPostmaster, min: 1, max: 262143,
		desc: "Sets the maximum number of concurrent connections."},
	{name: "max_function_args", kind: kInt, boot: "100", ctx: ctxInternal, min: 100, max: 100,
		desc: "Shows the maximum number of function arguments."},
	{name: "max_identifier_length", kind: kInt, boot: "63", ctx: ctxInternal, min: 63, max: 63,
		desc: "Shows the maximum identifier length."},
	{name: "max_index_keys", kind: kInt, boot: "32", ctx: ctxInternal, min: 32, max: 32,
		desc: "Shows the maximum number of index keys."},
	{name: "max_prepared_transactions", kind: kInt, boot: "0", ctx: ctxPostmaster, max: 262143,
		desc: "Sets the maximum number of simultaneously prepared transactions."},
	{name: "pqlite.max_message_size", kind: kInt, unit: "kB", boot: "8MB", ctx: ctxPostmaster, min: 1, max: 1 << 20,
		desc: "Sets the largest message a client may send."},
	{name: "pqlite.max_prepared_statements", kind: kInt, boot: "256", ctx: ctxPostmaster, max: 1 << 20,
		desc: "Sets the number of named prepared statements a session may hold."},
	{name: "pqlite.memory_limit", kind: kInt, unit: "kB", boot: "128MB", ctx: ctxPostmaster, min: 1024, max: maxInt32,
		desc: "Sets the memory the server may use for data."},
	{name: "pqlite.pool_size", kind: kInt, boot: "4", ctx: ctxPostmaster, min: 1, max: 1024,
		desc: "Sets the number of read statements executing at once."},
	{name: "pqlite.recv_timeout", kind: kInt, unit: "ms", boot: "30s", ctx: ctxPostmaster, min: 1, max: maxInt32,
		desc: "Sets how long a client may stall part-way through a message."},
	{name: "pqlite.send_timeout", kind: kInt, unit: "ms", boot: "30s", ctx: ctxPostmaster, min: 1, max: maxInt32,
		desc: "Sets how long a client may stop reading before it is dropped."},
	{name: "pqlite.statement_mem", kind: kInt, unit: "kB", boot: "8MB", ctx: ctxUser, min: 64, max: maxInt32,
		desc: "Sets the memory one statement may reserve."},
	{name: "role", kind: kString, boot: "none", ctx: ctxUser, fl: fIsName | fNoShowAll | fNoResetAll, check: checkRole,
		desc: "Sets the current role."},
	{name: "row_security", kind: kBool, boot: "on", ctx: ctxUser,
		desc: "Enables row security."},
	{name: "scram_iterations", kind: kInt, boot: "4096", ctx: ctxUser, fl: fReport, min: 1, max: maxInt32,
		desc: "Sets the iteration count for SCRAM secret generation."},
	{name: "search_path", kind: kString, boot: `"$user", public`, ctx: ctxUser, fl: fReport | fListInput | fListQuote,
		check: checkSearchPath, desc: "Sets the schema search order for names that are not schema-qualified."},
	{name: "server_encoding", kind: kString, boot: "UTF8", ctx: ctxInternal, fl: fReport | fIsName,
		desc: "Shows the server (database) character set encoding."},
	{name: "server_version", kind: kString, boot: "18.7", ctx: ctxInternal, fl: fReport,
		desc: "Shows the server version."},
	{name: "server_version_num", kind: kInt, boot: "180007", ctx: ctxInternal, min: 180007, max: 180007,
		desc: "Shows the server version as an integer."},
	{name: "session_authorization", kind: kString, ctx: ctxUser, fl: fReport | fIsName | fNoShowAll | fNoResetAll,
		check: checkSessionAuthorization, desc: "Sets the session user name."},
	{name: "standard_conforming_strings", kind: kBool, boot: "on", ctx: ctxUser, fl: fReport,
		desc: "Causes '...' strings to treat backslashes literally."},
	{name: "statement_timeout", kind: kInt, unit: "ms", boot: "0", ctx: ctxUser, max: maxInt32,
		desc: "Sets the maximum allowed duration of any statement."},
	{name: "synchronous_commit", kind: kEnum, boot: "on", ctx: ctxUser,
		enum:  []string{"local", "remote_write", "remote_apply", "on", "off"},
		alias: [][2]string{{"true", "on"}, {"false", "off"}, {"yes", "on"}, {"no", "off"}, {"1", "on"}, {"0", "off"}},
		desc:  "Sets the current transaction's synchronization level."},
	{name: "TimeZone", kind: kString, boot: "Etc/UTC", ctx: ctxUser, fl: fReport,
		check: checkTimeZone, desc: "Sets the time zone for displaying and interpreting time stamps."},
	{name: "timezone_abbreviations", kind: kString, boot: "Default", ctx: ctxUser,
		check: checkTimeZoneAbbreviations, desc: "Selects a file of time zone abbreviations."},
	{name: "transaction_deferrable", kind: kBool, boot: "off", ctx: ctxUser, fl: fNoReset | fNoResetAll, hook: checkTransactionDeferrable,
		desc: "Whether to defer a read-only serializable transaction until it can be executed with no possible serialization failures."},
	{name: "transaction_isolation", kind: kEnum, boot: "read committed", ctx: ctxUser, fl: fNoReset | fNoResetAll, enum: isolationLevels,
		hook: checkTransactionIsolation, desc: "Sets the current transaction's isolation level."},
	{name: "transaction_read_only", kind: kBool, boot: "off", ctx: ctxUser, fl: fNoReset | fNoResetAll, hook: checkTransactionReadOnly,
		desc: "Sets the current transaction's read-only status."},
	{name: "transaction_timeout", kind: kInt, unit: "ms", boot: "0", ctx: ctxUser, max: maxInt32,
		desc: "Sets the maximum allowed duration of any transaction within a session (not a prepared transaction)."},
	{name: "work_mem", kind: kInt, unit: "kB", boot: "4MB", ctx: ctxUser, min: 64, max: maxInt32,
		desc: "Sets the maximum memory to be used for query workspaces."},
	{name: "xmloption", kind: kEnum, boot: "content", ctx: ctxUser, enum: []string{"content", "document"},
		desc: "Sets whether XML data in implicit parsing and serialization operations is to be considered as documents or content fragments."},
}

// placeholderDef describes a custom setting made by SET prefix.name: a string
// that SHOW ALL does not list.
var placeholderDef = &def{name: "GUC placeholder variable", kind: kString, ctx: ctxUser, fl: fNoShowAll}

// reservedPrefix is the prefix of pqlite's own settings. SET refuses to make a
// placeholder under it, so a mistyped pqlite.* name is an error.
const reservedPrefix = "pqlite"
