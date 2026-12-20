package initsql

import (
	"compress/gzip"
	"embed"
	"io"
)

//go:generate go run pqlite/cmd/geninitsql -root ../..

//go:embed *.sql.gz
var files embed.FS

// Files are the SQL files initdb runs, in the order of initdb.c (3117-3140, setup_schema at 1976).
var Files = []string{"system_functions.sql", "system_views.sql", "information_schema.sql"}

// Read returns the contents of one of Files, as under third_party/postgres/src/backend/catalog.
func Read(name string) (string, error) {
	f, err := files.Open(name + ".gz")
	if err != nil {
		return "", err
	}
	defer f.Close()
	zr, err := gzip.NewReader(f)
	if err != nil {
		return "", err
	}
	b, err := io.ReadAll(zr)
	return string(b), err
}
