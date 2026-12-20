// Package cli is the command logic of the pqlite program: initdb, serve and version. A program that
// embeds the server adds flags, subcommands and its own way to run serve through an Extension.
package cli

import (
	"context"
	"flag"
	"fmt"
	"io"
	"net"
	"sort"
	"strings"

	"github.com/LeanFoundry/pqlite/server"
)

// Version is the build version that "pqlite version" prints and serve hands to the sessions as
// server.Config.Version. The program sets it at start; cmd/pqlite takes it from
// -ldflags "-X main.version=...".
var Version = "0.0.0-dev"

// Extension lets a program built on this package add to it. Every field is optional.
type Extension struct {
	// Flags adds flags to the serve flag set before it parses its arguments.
	Flags func(fs *flag.FlagSet)

	// Active reports, after the flags are parsed, whether Serve replaces the server of serve. A
	// non-nil error is a usage error: serve prints it and exits with 2. With a nil Active, Serve
	// is never called.
	Active func() (bool, error)

	// Serve runs in place of the server when Active reports true: serve does not open the
	// database, and Serve does. It gets the context that ends at SIGTERM or SIGINT, the
	// configuration serve would open the server with (Dir, User, Password, Auth, Settings, Version
	// and Log) and the listeners that serve made from -h, -p and -k. It owns the listeners and
	// returns nil after a shutdown that the context asked for. A non-nil error ends serve with
	// exit code 1.
	Serve func(ctx context.Context, cfg server.Config, lns []net.Listener) error

	// Commands maps the name of a subcommand to its function, which returns the exit code. A name
	// of initdb, serve or version is not looked up here.
	Commands map[string]func(args []string, stdout, stderr io.Writer) int
}

// Main runs the pqlite command with args (without the program name) and returns its exit code. ext
// may be nil.
func Main(args []string, stdout, stderr io.Writer, ext *Extension) int {
	if len(args) == 1 && (args[0] == "version" || args[0] == "--version") {
		fmt.Fprintf(stdout, "pqlite %s (PostgreSQL 18.7 compatible)\n", Version)
		return 0
	}
	if len(args) > 0 {
		switch args[0] {
		case "initdb":
			return initdb(args[1:], stderr)
		case "serve":
			return serve(args[1:], stderr, ext)
		}
		if fn := ext.command(args[0]); fn != nil {
			return fn(args[1:], stdout, stderr)
		}
	}
	fmt.Fprintln(stderr, "usage: pqlite initdb -D DIR [-U user] | pqlite serve -D DIR [options] | pqlite version"+ext.usage())
	return 2
}

// command returns the function of the subcommand name, or nil.
func (e *Extension) command(name string) func(args []string, stdout, stderr io.Writer) int {
	if e == nil {
		return nil
	}
	return e.Commands[name]
}

// usage returns the usage text of the subcommands of the extension.
func (e *Extension) usage() string {
	if e == nil {
		return ""
	}
	names := make([]string, 0, len(e.Commands))
	for name := range e.Commands {
		names = append(names, name)
	}
	sort.Strings(names)
	var b strings.Builder
	for _, name := range names {
		b.WriteString(" | pqlite " + name + " [options]")
	}
	return b.String()
}
