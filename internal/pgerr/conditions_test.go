package pgerr

import (
	"slices"
	"testing"
)

// TestConditionCodes: a condition name that errcodes.txt gives to two SQLSTATEs stands for both.
func TestConditionCodes(t *testing.T) {
	for name, want := range map[string][]string{
		"string_data_right_truncation":       {"01004", "22001"},
		"null_value_not_allowed":             {"22004", "39004"},
		"modifying_sql_data_not_permitted":   {"2F002", "38002"},
		"prohibited_sql_statement_attempted": {"2F003", "38003"},
		"reading_sql_data_not_permitted":     {"2F004", "38004"},
		"unique_violation":                   {"23505"},
		"nope":                               nil,
	} {
		if got := ConditionCodes(name); !slices.Equal(got, want) {
			t.Errorf("ConditionCodes(%q) = %v; want %v", name, got, want)
		}
	}
}
