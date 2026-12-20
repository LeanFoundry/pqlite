// geninitsql writes the gzipped copies of the SQL files of PostgreSQL 18.7 under third_party/postgres
// that initdb runs, into internal/initsql. Run it with go generate ./internal/initsql.
package main

import (
	"bytes"
	"compress/gzip"
	"flag"
	"log"
	"os"
	"path/filepath"
)

func main() {
	root := flag.String("root", "", "repository root")
	flag.Parse()
	if *root == "" {
		log.Fatal("geninitsql: -root is required")
	}
	srcs, err := filepath.Glob(filepath.Join(*root, "third_party/postgres/src/backend/catalog/*.sql"))
	if err != nil || len(srcs) == 0 {
		log.Fatalf("geninitsql: no SQL files found: %v", err)
	}
	for _, src := range srcs {
		b, err := os.ReadFile(src)
		if err != nil {
			log.Fatal(err)
		}
		var buf bytes.Buffer
		zw, err := gzip.NewWriterLevel(&buf, gzip.BestCompression)
		if err != nil {
			log.Fatal(err)
		}
		if _, err := zw.Write(b); err != nil {
			log.Fatal(err)
		}
		if err := zw.Close(); err != nil {
			log.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(*root, "internal/initsql", filepath.Base(src)+".gz"), buf.Bytes(), 0o644); err != nil {
			log.Fatal(err)
		}
	}
}
