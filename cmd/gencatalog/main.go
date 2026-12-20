// gencatalog generates, from the pg_*.h and *.dat files of PostgreSQL 18.7 under
// third_party/postgres, the catalog blob that initdb loads, the Go OID constants and the
// checklist of built-in functions. It ports what Catalog.pm, genbki.pl and Gen_fmgrtab.pl do with
// those files. Run it with go generate ./internal/catalog/bootstrap.
package main

import (
	"flag"
	"log"
	"os"
	"path/filepath"
)

func main() {
	root := flag.String("root", "", "repository root")
	flag.Parse()
	if *root == "" {
		log.Fatal("gencatalog: -root is required")
	}
	r, err := generate(filepath.Join(*root, "third_party/postgres/src/include/catalog"))
	if err != nil {
		log.Fatal(err)
	}
	blob, err := r.blob()
	if err != nil {
		log.Fatal(err)
	}
	oids, err := r.oidSource()
	if err != nil {
		log.Fatal(err)
	}
	fmgr, err := r.fmgroidsSource()
	if err != nil {
		log.Fatal(err)
	}
	for path, data := range map[string][]byte{
		"internal/catalog/bootstrap/catalog.bin.gz": blob,
		"internal/pgoid/oid.go":                     oids,
		"internal/pgoid/fmgroids.go":                fmgr,
		"docs/builtins.tsv":                         r.builtinsTSV(),
	} {
		if err := os.WriteFile(filepath.Join(*root, path), data, 0o644); err != nil {
			log.Fatal(err)
		}
	}
}
