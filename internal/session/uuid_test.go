package session

import (
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// TestUUIDColumns: uuid and uuid[] columns keep, order and compare their values as PostgreSQL does, and a uuid column is a key.
func TestUUIDColumns(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE uu_s (id uuid PRIMARY KEY, ids uuid[])")
	mustRun(t, s, `INSERT INTO uu_s VALUES
		('FFFFFFFF-0000-0000-0000-000000000000', '{ffffffff-0000-0000-0000-000000000000}'),
		('{00000000-0000-0000-0000-0000000000ff}', '{00000000000000000000000000000001,NULL}'),
		('80000000000000000000000000000000', NULL)`)
	if got := strings.Join(rowsOf(t, s, "SELECT id FROM uu_s ORDER BY id"), "\n"); got !=
		"00000000-0000-0000-0000-0000000000ff\n80000000-0000-0000-0000-000000000000\nffffffff-0000-0000-0000-000000000000" {
		t.Errorf("order: %q", got)
	}
	if got := rowsOf(t, s, "SELECT ids FROM uu_s WHERE ids[1] = '00000000-0000-0000-0000-000000000001'"); strings.Join(got, "") != "{00000000-0000-0000-0000-000000000001,NULL}" {
		t.Errorf("array element: %q", got)
	}
	if got := rowsOf(t, s, "SELECT id FROM uu_s WHERE ids < '{80000000-0000-0000-0000-000000000000}'"); strings.Join(got, "") != "00000000-0000-0000-0000-0000000000ff" {
		t.Errorf("array comparison: %q", got)
	}
	for _, c := range [][2]string{
		{"SELECT 'A0EEBC99-9C0B-4EF8-BB6D-6BB9BD380A11'::bpchar::uuid", "a0eebc99-9c0b-4ef8-bb6d-6bb9bd380a11"},
		{"SELECT count(DISTINCT id) FROM (SELECT id FROM uu_s UNION ALL SELECT id FROM uu_s) q", "3"},
		{"SELECT max(id::text) FROM uu_s WHERE id IN ('80000000-0000-0000-0000-000000000000', '{FFFFFFFF-0000-0000-0000-000000000000}')", "ffffffff-0000-0000-0000-000000000000"},
		{"SELECT count(*) FROM uu_s WHERE id = ANY (ARRAY['80000000-0000-0000-0000-000000000000'::uuid, NULL])", "1"},
		{"SELECT count(*) FROM uu_s WHERE id > '7fffffff-ffff-ffff-ffff-ffffffffffff' AND id <= 'ffffffff-0000-0000-0000-000000000000'", "2"},
		{"SELECT id FROM uu_s ORDER BY ids DESC NULLS LAST LIMIT 1", "ffffffff-0000-0000-0000-000000000000"},
	} {
		if got := cell(t, s, c[0]); got != c[1] {
			t.Errorf("%s = %q, want %q", c[0], got, c[1])
		}
	}
	mustRun(t, s, "CREATE INDEX uu_s_ids ON uu_s (id DESC)")
	mustRun(t, s, "UPDATE uu_s SET id = '00000000-0000-0000-0000-000000000000' WHERE id = '80000000-0000-0000-0000-000000000000'")
	if got := cell(t, s, "SELECT min(id::text) FROM uu_s"); got != "00000000-0000-0000-0000-000000000000" {
		t.Errorf("after the update: %q", got)
	}
	_, err := run(s, "INSERT INTO uu_s (id) VALUES ('00000000-0000-0000-0000-0000000000FF')")
	wantErr(t, err, pgerr.UniqueViolation, `duplicate key value violates unique constraint "uu_s_pkey"`)
	_, err = run(s, "INSERT INTO uu_s (id) VALUES ('not-a-uuid')")
	wantErr(t, err, pgerr.InvalidTextRepresentation, `invalid input syntax for type uuid: "not-a-uuid"`)
	_, err = run(s, "INSERT INTO uu_s (id, ids) VALUES (gen_random_uuid(), '{x}')")
	wantErr(t, err, pgerr.InvalidTextRepresentation, `invalid input syntax for type uuid: "x"`)
}

// TestUUIDGenerators: uuidv7 ascends within a statement, and the version, variant and time are in the bits
// that RFC 9562 gives them.
func TestUUIDGenerators(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE uu_n (i int)")
	mustRun(t, s, "INSERT INTO uu_n SELECT i FROM (WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 1000) SELECT i FROM n) q")
	if got := cell(t, s, `SELECT count(*) = 1000 AND bool_and(a < b) FROM (
		SELECT uuidv7() AS a, uuidv7() AS b FROM uu_n) q`); got != "t" {
		t.Errorf("uuidv7 order within a statement: %s", got)
	}
	if got := cell(t, s, "SELECT count(DISTINCT u) FROM (SELECT uuidv7() u FROM uu_n a, uu_n b WHERE b.i <= 2) q"); got != "2000" {
		t.Errorf("distinct uuidv7: %s", got)
	}
	if got := rowsOf(t, s, "SELECT uuid_extract_version(uuidv7(interval '1 hour')), uuid_extract_timestamp(uuidv7(interval '1 hour')) > now() + interval '59 minutes'"); strings.Join(got, "") != "7|t" {
		t.Errorf("uuidv7(interval): %q", got)
	}
	_, err := run(s, "SELECT uuidv7(interval 'infinity')")
	pe := wantErr(t, err, pgerr.DatetimeValueOutOfRange, "interval out of range for UUID version 7")
	if pe.Detail != "UUID version 7 does not support infinite intervals." {
		t.Errorf("detail %q", pe.Detail)
	}
	_, err = run(s, "SELECT uuidv7(interval '-60 years')")
	wantErr(t, err, pgerr.DatetimeValueOutOfRange, "timestamp out of range for UUID version 7")
	// The example of RFC 9562, appendix A.1: 2022-02-22 19:22:22 UTC, version 1.
	const v1 = "'c232ab00-9414-11ec-b3c8-9f6bdeced846'"
	if got := rowsOf(t, s, "SELECT uuid_extract_version("+v1+"), extract(epoch FROM uuid_extract_timestamp("+v1+")), uuid_extract_version('00000000-0000-0000-c000-000000000000')"); strings.Join(got, "") != "1|1645557742.000000|<null>" {
		t.Errorf("version 1: %q", got)
	}
}
