//go:build pgrecord

package pgtypes

// The date and time recorder writes internal/pgdt/testdata/dtio.tsv from the reference PostgreSQL
// 18.7 server. The corpus is dtcorpus_test.go. Record it and the files of record_test.go with two
// separate runs; the anchored patterns keep one from running the other:
//
//	go test -tags pgrecord -run '^TestRecordDT$' -count=1 -timeout 9m ./internal/pgtypes
//	go test -tags pgrecord -run '^TestRecord$' -count=1 -timeout 9m ./internal/pgtypes
//
// It talks to 127.0.0.1:55432 (PQLITE_REFPG_PORT overrides the port) as user postgres and never
// starts or stops the server. The rows are grouped by (datestyle, intervalstyle, timezone,
// timezone_abbreviations) and each group is one round of SET. A row without a typmod is one Bind of
// "SELECT $1, $1" with the type's OID as the parameter type and result formats text and binary:
// the input function, the output function and the send function in one round trip. A row with a
// typmod goes through COPY into a typed column (viaCopy), never "$1::type(typmod)": PostgreSQL
// hands the typmod to the input function there only for interval, as COPY does for every type.
// The file keeps the order of the corpus, not of the groups.

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

func TestRecordDT(t *testing.T) {
	ctx := t.Context()
	port := os.Getenv("PQLITE_REFPG_PORT")
	if port == "" {
		port = "55432"
	}
	conn, err := pgconn.Connect(ctx, "host=127.0.0.1 port="+port+" user=postgres dbname=postgres sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	r := &recorder{t: t, ctx: ctx, conn: conn}
	ver := string(r.scalar("SELECT version()"))
	if !strings.HasPrefix(ver, "PostgreSQL 18.7 ") {
		t.Fatalf("server is %q, want PostgreSQL 18.7", ver)
	}
	rows := dtCorpusRows(t)
	results := make([]result, len(rows))
	for _, g := range dtGroups(rows) {
		s := rows[g[0]].set
		r.exec(fmt.Sprintf("SET datestyle = %s; SET intervalstyle = %s; SET timezone = %s; SET timezone_abbreviations = %s",
			sqlLit(s.datestyle), sqlLit(s.intervalstyle), sqlLit(s.timezone), sqlLit(s.abbrevs)))
		for _, i := range g {
			results[i] = r.dtRun(rows[i])
		}
	}
	var out strings.Builder
	fmt.Fprintf(&out, "# Recorded from %s\n# by `go test -tags pgrecord -run '^TestRecordDT$' ./internal/pgtypes` (dtrecord_test.go) on %s. Do not edit.\n",
		ver, time.Now().UTC().Format("2006-01-02"))
	out.WriteString("# block name typmod datestyle intervalstyle timezone tzabbrevs input ok output sendhex | err sqlstate message\n")
	for i, row := range rows {
		s := row.set
		fmt.Fprintf(&out, "%s\t%s\t%d\t%s\t%s\t%s\t%s\t%s\t%s\n", row.block, row.typ, row.typmod, s.datestyle, s.intervalstyle, s.timezone, s.abbrevs,
			q(row.input), results[i].fields())
	}
	path := filepath.Join("..", "pgdt", "testdata", "dtio.tsv")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(out.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Logf("%d rows, %d bytes", len(rows), out.Len())
}

func sqlLit(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

// dtRun records one row under the settings that are already set.
func (r *recorder) dtRun(row dtRow) result {
	if row.typmod >= 0 {
		col, ok := dtTypmodSQL(row.typ, row.typmod)
		if !ok {
			r.t.Fatalf("no typmod SQL for %v", row)
		}
		return r.viaCopy(col, []byte(copyText(row.input)+"\n"), false)
	}
	res := r.conn.ExecParams(r.ctx, "SELECT $1, $1", [][]byte{[]byte(row.input)}, []uint32{dtOIDs[row.typ]}, []int16{0}, []int16{0, 1}).Read()
	if res.Err != nil {
		pe, ok := res.Err.(*pgconn.PgError)
		if !ok {
			r.t.Fatal(res.Err)
		}
		return result{code: pe.Code, msg: pe.Message}
	}
	return result{text: string(res.Rows[0][0]), send: append([]byte(nil), res.Rows[0][1]...), hasSend: true}
}
