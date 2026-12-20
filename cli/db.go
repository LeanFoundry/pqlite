package cli

import (
	"flag"
	"github.com/LeanFoundry/pqlite/server"
	"io"
	"log"
	"os"
)

// dbFile is the database file in the data directory; its lock file adds ".lock".
const dbFile = server.DBFile

const errNoDataDir = "the data directory is required: pass -D DIR or set PQLITE_DATA"

// newLogger returns the logger of both commands: plain lines on stderr.
func newLogger(stderr io.Writer) *log.Logger {
	return log.New(stderr, "pqlite: ", log.LstdFlags|log.Lmsgprefix)
}

// dataDirFlag defines -D, which PQLITE_DATA stands in for.
func dataDirFlag(fs *flag.FlagSet) *string {
	return fs.String("D", os.Getenv("PQLITE_DATA"), "data directory (default: $PQLITE_DATA)")
}
