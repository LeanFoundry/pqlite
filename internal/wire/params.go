package wire

// DefaultParams returns the ParameterStatus entries PostgreSQL 18.7 sends at
// startup (tests/golden/wire/startup_params.tsv) with their default values for
// a session of user. server_version is the bare version without a
// suffix (a server adds its own, as pqlite does: session.Config.Version); TimeZone is the zone a PostgreSQL initdb picks on a
// host running in UTC.
func DefaultParams(user string) []Param {
	return []Param{
		{"in_hot_standby", "off"},
		{"integer_datetimes", "on"},
		{"TimeZone", "Etc/UTC"},
		{"IntervalStyle", "postgres"},
		{"search_path", `"$user", public`},
		{"is_superuser", "on"},
		{"application_name", ""},
		{"default_transaction_read_only", "off"},
		{"scram_iterations", "4096"},
		{"DateStyle", "ISO, MDY"},
		{"standard_conforming_strings", "on"},
		{"session_authorization", user},
		{"client_encoding", "UTF8"},
		{"server_version", "18.7"},
		{"server_encoding", "UTF8"},
	}
}
