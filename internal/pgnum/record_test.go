//go:build pgrecord

package pgnum

// The recorder writes testdata/corpus/<op>.tsv.gz from the reference PostgreSQL 18.7 server, one
// operator per run:
//
//	PQLITE_CORPUS_OP=add go test -tags pgrecord -run TestRecordCorpus -count=1 -timeout 9m ./internal/pgnum
//
// It talks to 127.0.0.1:55432 (PQLITE_REFPG_PORT overrides the port) as user postgres and never
// starts or stops the server. Every pair of corpus_gen_test.go runs as one extended-protocol
// statement with text parameters of type numeric (int4 for the scale of round and trunc).
// Statement_timeout is 5 s; a timeout fails the recording (narrow the generator, never edit the
// file). Rows: operand a, operand b or "-", then "ok" and the result text, or "err", the SQLSTATE
// and the quoted message; tab separated.

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/LeanFoundry/pqlite/internal/pgoid"
)

var corpusSQL = map[string]string{
	"add":   "SELECT $1 + $2",
	"sub":   "SELECT $1 - $2",
	"mul":   "SELECT $1 * $2",
	"div":   "SELECT $1 / $2",
	"mod":   "SELECT $1 % $2",
	"power": "SELECT power($1, $2)",
	"sqrt":  "SELECT sqrt($1)",
	"ln":    "SELECT ln($1)",
	"exp":   "SELECT exp($1)",
	"round": "SELECT round($1, $2::int4)",
	"trunc": "SELECT trunc($1, $2::int4)",
}

func TestRecordCorpus(t *testing.T) {
	op := os.Getenv("PQLITE_CORPUS_OP")
	sql, ok := corpusSQL[op]
	if !ok {
		t.Fatalf("PQLITE_CORPUS_OP=%q, want one of %s", op, strings.Join(corpusOps, " "))
	}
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
	res := conn.ExecParams(ctx, "SELECT version()", nil, nil, nil, nil).Read()
	if res.Err != nil {
		t.Fatal(res.Err)
	}
	ver := string(res.Rows[0][0])
	if !strings.HasPrefix(ver, "PostgreSQL 18.7 ") {
		t.Fatalf("server is %q, want PostgreSQL 18.7", ver)
	}
	if _, err := conn.Exec(ctx, "SET statement_timeout = '5s'").ReadAll(); err != nil {
		t.Fatal(err)
	}

	pairs := genPairs(op)
	oids := []uint32{pgoid.NUMERICOID}
	switch op {
	case "sqrt", "ln", "exp":
	case "round", "trunc":
		oids = append(oids, pgoid.INT4OID)
	default:
		oids = append(oids, pgoid.NUMERICOID)
	}

	h := sha256.New()
	var rows bytes.Buffer
	for i, p := range pairs {
		fmt.Fprintf(h, "%s\t%s\n", p[0], p[1])
		params := [][]byte{[]byte(p[0])}
		if len(oids) == 2 {
			params = append(params, []byte(p[1]))
		}
		res := conn.ExecParams(ctx, sql, params, oids, nil, nil).Read()
		if res.Err != nil {
			pe, ok := res.Err.(*pgconn.PgError)
			if !ok || pe.Code == "57014" {
				t.Fatalf("row %d (%s %s): %v", i, p[0], p[1], res.Err)
			}
			fmt.Fprintf(&rows, "%s\t%s\terr\t%s\t%s\n", p[0], p[1], pe.Code, strconv.Quote(pe.Message))
			continue
		}
		if res.Rows[0][0] == nil {
			t.Fatalf("row %d (%s %s): NULL result", i, p[0], p[1])
		}
		fmt.Fprintf(&rows, "%s\t%s\tok\t%s\n", p[0], p[1], res.Rows[0][0])
	}

	var out bytes.Buffer
	zw, err := gzip.NewWriterLevel(&out, gzip.BestCompression)
	if err != nil {
		t.Fatal(err)
	}
	fmt.Fprintf(zw, "# Recorded from %s\n# by `PQLITE_CORPUS_OP=%s go test -tags pgrecord -run TestRecordCorpus ./internal/pgnum` (record_test.go) on %s; statement `%s`; sha256 of operands %s. Do not edit.\n",
		ver, op, time.Now().UTC().Format("2006-01-02"), sql, hex.EncodeToString(h.Sum(nil)))
	fmt.Fprint(zw, "# a b|- ok result | err sqlstate message\n")
	zw.Write(rows.Bytes())
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll("testdata/corpus", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("testdata/corpus/"+op+".tsv.gz", out.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Logf("%s: %d rows, %d bytes gzip", op, len(pairs), out.Len())
}
