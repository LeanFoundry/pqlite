// Command recordext plays every script of tests/wire/extscript against a
// server and writes <DIR>/<script>.trace. tests/golden/wire/record.sh runs it
// against the reference server. If a script fails, nothing is written.
// Usage: recordext HOST:PORT USER DATABASE DIR
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/LeanFoundry/pqlite/tests/wire/extscript"
)

func main() {
	if len(os.Args) != 5 {
		fmt.Fprintln(os.Stderr, "usage: recordext HOST:PORT USER DATABASE DIR")
		os.Exit(2)
	}
	if err := run(os.Args[1], os.Args[2], os.Args[3], os.Args[4]); err != nil {
		fmt.Fprintln(os.Stderr, "recordext:", err)
		os.Exit(1)
	}
}

func run(addr, user, database, dir string) error {
	traces := map[string]string{}
	for _, s := range extscript.Scripts {
		steps, err := extscript.Run(addr, user, database, s, 30*time.Second)
		if err != nil {
			return fmt.Errorf("script %s: %w", s.Name, err)
		}
		traces[s.Name] = extscript.Format(steps)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	for _, s := range extscript.Scripts {
		if err := os.WriteFile(filepath.Join(dir, s.Name+".trace"), []byte(traces[s.Name]), 0o644); err != nil {
			return err
		}
		fmt.Println("recorded", s.Name)
	}
	return nil
}
