package cli

import (
	"flag"
	"fmt"
	"io"

	"github.com/LeanFoundry/pqlite/server"
)

// initdb creates the data directory and a database in it, with the system catalogs and the objects
// of the system SQL files that pqlite can create.
func initdb(args []string, stderr io.Writer) int {
	fs := flag.NewFlagSet("initdb", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprintln(stderr, "usage: pqlite initdb -D DIR [-U user]")
		fs.PrintDefaults()
	}
	dir := dataDirFlag(fs)
	user := fs.String("U", "postgres", "superuser name (the name of role 10 in pg_authid)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	lg := newLogger(stderr)
	switch {
	case fs.NArg() > 0:
		lg.Printf("FATAL: unexpected argument %q", fs.Arg(0))
		return 2
	case *dir == "":
		lg.Print("FATAL: " + errNoDataDir)
		return 2
	}
	total, skipped, err := server.Init(*dir, *user)
	if err != nil {
		lg.Printf("FATAL: initdb: %v", err)
		return 1
	}
	lg.Printf("skipped %d of %d statements", skipped, total)
	return 0
}
