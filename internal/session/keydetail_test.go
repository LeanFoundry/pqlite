package session

import (
	"errors"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// TestUniqueViolationDetailUsesSessionSettings: the key of an expression index in the DETAIL of a unique violation
// is written with the TimeZone and DateStyle of the session. The text is PostgreSQL 18.7's.
func TestUniqueViolationDetailUsesSessionSettings(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `CREATE TABLE kd (b timestamptz)`)
	mustRun(t, s, `CREATE UNIQUE INDEX kd_i ON kd ((b > '2020-01-01 00:00:00+00'::timestamptz))`)
	mustRun(t, s, `SET TimeZone = 'Asia/Jakarta'`)
	mustRun(t, s, `SET DateStyle = 'SQL, DMY'`)
	_, err := run(s, `INSERT INTO kd VALUES ('2021-01-01+00'), ('2022-01-01+00')`)
	var pe *pgerr.Error
	if !errors.As(err, &pe) || pe.Code != pgerr.UniqueViolation {
		t.Fatalf("err = %v, want 23505", err)
	}
	want := `Key ((b > '01/01/2020 07:00:00 WIB'::timestamp with time zone))=(t) already exists.`
	if pe.Detail != want {
		t.Errorf("detail %q, want %q", pe.Detail, want)
	}
}
