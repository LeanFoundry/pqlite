// Command recordparams connects to a PostgreSQL server with protocol 3.0 and
// prints the ParameterStatus messages of the startup as "name<TAB>value"
// lines, in the order the server sent them. tests/golden/wire/record.sh runs
// it against the reference server.
// Usage: recordparams HOST:PORT USER DATABASE
package main

import (
	"fmt"
	"net"
	"os"

	"github.com/jackc/pgx/v5/pgproto3"
)

func main() {
	if len(os.Args) != 4 {
		fmt.Fprintln(os.Stderr, "usage: recordparams HOST:PORT USER DATABASE")
		os.Exit(2)
	}
	if err := run(os.Args[1], os.Args[2], os.Args[3]); err != nil {
		fmt.Fprintln(os.Stderr, "recordparams:", err)
		os.Exit(1)
	}
}

func run(addr, user, database string) error {
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		return err
	}
	defer conn.Close()
	fe := pgproto3.NewFrontend(conn, conn)
	fe.Send(&pgproto3.StartupMessage{
		ProtocolVersion: pgproto3.ProtocolVersion30,
		Parameters:      map[string]string{"user": user, "database": database},
	})
	if err := fe.Flush(); err != nil {
		return err
	}
	for {
		msg, err := fe.Receive()
		if err != nil {
			return err
		}
		switch m := msg.(type) {
		case *pgproto3.ParameterStatus:
			fmt.Printf("%s\t%s\n", m.Name, m.Value)
		case *pgproto3.ReadyForQuery:
			return nil
		case *pgproto3.ErrorResponse:
			return fmt.Errorf("server error %s: %s", m.Code, m.Message)
		case *pgproto3.AuthenticationOk, *pgproto3.BackendKeyData:
		default:
			return fmt.Errorf("unexpected %T", msg)
		}
	}
}
