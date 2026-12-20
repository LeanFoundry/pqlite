//go:build pgrecord

package pgdt

// The recorder writes testdata/posix.tsv from the reference PostgreSQL 18.7 server:
//
//	go test -tags pgrecord -run '^TestRecordPosix$' -count=1 ./internal/pgdt
//
// It talks to 127.0.0.1:55432 (PQLITE_REFPG_PORT overrides the port) as user postgres and never starts
// or stops the server. For each POSIX time zone specification it records what the server makes of a
// grid of instants and of the local times around every transition of the zone. Our zone only picks the
// probe points; the server gives every expected value.

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

// posixSpecs are the zones of the corpus: the forms of rules, the default rules, rules that wrap the year,
// that never or always apply, with negative and large times, and zones without rules.
var posixSpecs = []string{
	"XXX3YYY,M3.2.0,M11.1.0",
	"XXX3YYY",
	"<+0330>-3:30<+0430>,J79/24,J263/24",
	"AAA-2BBB,M3.5.0,M10.5.0/3",
	"EST5EDT,M3.2.0/-1,M11.1.0",
	"AAA3BBB,J1/0,J365/25",
	"AAA3BBB,0,365",
	"SSS-10TTT,M10.1.0,M4.1.0/3",
	"<-03>3<-02>,M3.5.0/-2,M10.5.0/-1",
	"AAA5BBB6,M3.2.0,M11.1.0",
	"XXX3YYY,M2.5.0,M2.5.6",
	"XXX3YYY,60,300",
	"XXX3YYY,M3.2.0/50,M11.1.0/-30",
	"GMT0BST,M3.5.0/1,M10.5.0",
	"XXX3YYY4",
	"XXX3Y",
	"EST5",
	"<+03>-03",
	"XXX-1:30",
	"UTC+5",
	"AAA3BBB,0,365/99",
	"XXX3YYY;",
}

// probeYears are the years of the grid of instants: the first years of a table, a leap and a century year,
// the end of a table, and the far ends of the range.
var probeYears = []int{1, 1400, 1769, 1770, 1771, 1800, 1900, 1969, 1970, 2000, 2024, 2025, 2037, 2100, 2400, 2768, 2769, 2770, 2771, 3000, 12000, 100000, 290000}

// transitionYears are the years in which the transitions of the zone are probed.
var transitionYears = [][2]int{{1769, 1772}, {1969, 1971}, {2024, 2026}, {2099, 2101}, {2768, 2772}, {100000, 100002}, {290000, 290001}}

func TestRecordPosix(t *testing.T) {
	ctx := context.Background()
	port := os.Getenv("PQLITE_REFPG_PORT")
	if port == "" {
		port = "55432"
	}
	conn, err := pgconn.Connect(ctx, "host=127.0.0.1 port="+port+" user=postgres dbname=postgres sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	query := func(sql string) [][][]byte {
		t.Helper()
		results, err := conn.Exec(ctx, sql).ReadAll()
		if err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
		return results[len(results)-1].Rows
	}
	ver := string(query("SELECT version()")[0][0])
	if !strings.HasPrefix(ver, "PostgreSQL 18.7 ") {
		t.Fatalf("server is %q, want PostgreSQL 18.7", ver)
	}
	query("SET datestyle TO 'Postgres, MDY'")

	var out strings.Builder
	fmt.Fprintf(&out, "# Recorded from %s\n# by `go test -tags pgrecord -run '^TestRecordPosix$' ./internal/pgdt` (posix_record_test.go) on %s. Do not edit.\n",
		ver, time.Now().UTC().Format("2006-01-02"))
	out.WriteString("# out zone epoch text: the instant epoch, built without floating point, ::text under SET timezone TO zone\n")
	out.WriteString("# in zone local epoch: extract(epoch from local::timestamp AT TIME ZONE zone)\n")
	rows := 0
	for _, spec := range posixSpecs {
		z, ok := LookupZone(spec)
		if !ok {
			t.Fatalf("%q is not a zone", spec)
		}
		var instants, locals []int64
		for _, y := range probeYears {
			for _, m := range []int{1, 4, 7, 10} {
				for _, d := range []int{1, 15} {
					instants = append(instants, unixOf(y, m, d, 12, 0, 0))
				}
			}
		}
		for _, w := range transitionYears {
			t0, end := unixOf(w[0], 1, 1, 0, 0, 0), unixOf(w[1], 1, 1, 0, 0, 0)
			for at := t0; at < end; {
				before, b, after, found := z.NextBoundary(at)
				if !found || b >= end {
					break
				}
				for _, d := range []int64{-3600, -1, 0, 1, 1800, 3600} {
					instants = append(instants, b+d)
					locals = append(locals, b-int64(before.West)+d, b-int64(after.West)+d)
				}
				at = b + 1
			}
		}
		query("SET timezone TO " + sqlLit(spec))
		var vals []string
		for _, n := range instants {
			vals = append(vals, "("+strconv.FormatInt(n, 10)+")")
		}
		for _, r := range query("SELECT n, ((timestamp '1970-01-01' + (n / 86400)::int * interval '1 day' + (n % 86400)::int * interval '1 second') AT TIME ZONE interval '0')::text FROM (VALUES " + strings.Join(vals, ",") + ") v(n)") {
			fmt.Fprintf(&out, "out\t%s\t%s\t%s\n", spec, r[0], r[1])
			rows++
		}
		vals = vals[:0]
		for _, n := range locals {
			vals = append(vals, "("+sqlLit(isoOf(n))+")")
		}
		if len(vals) == 0 { // a zone without transitions: local times in the grid
			for _, n := range instants {
				vals = append(vals, "("+sqlLit(isoOf(n))+")")
			}
		}
		for _, r := range query("SELECT x, extract(epoch from x::timestamp AT TIME ZONE " + sqlLit(spec) + ")::bigint FROM (VALUES " + strings.Join(vals, ",") + ") v(x)") {
			fmt.Fprintf(&out, "in\t%s\t%s\t%s\n", spec, r[0], r[1])
			rows++
		}
	}
	path := filepath.Join("testdata", "posix.tsv")
	if err := os.WriteFile(path, []byte(out.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Logf("%d rows, %d bytes", rows, out.Len())
}

func sqlLit(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }
