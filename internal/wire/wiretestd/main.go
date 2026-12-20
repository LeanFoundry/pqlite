// Command wiretestd serves the wire package with a fake handler for the
// black-box tests in tests/wire, until cmd/pqlite can run queries. The handler
// answers SELECT 1, an empty query, SELECT error and SELECT sleep (blocks
// until cancelled). It prints one line, "tcp=HOST:PORT unix=PATH", once both
// listeners are up.
package main

import (
	"context"
	"flag"
	"fmt"
	"net"
	"os"
	"strings"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/wire"
)

func main() {
	var (
		addr    = flag.String("addr", "127.0.0.1:0", "TCP listen address")
		unixDir = flag.String("unix", "", "directory for the Unix socket")
		auth    = flag.String("auth", "trust", "trust or scram-sha-256")
		cfg     wire.Config
	)
	flag.IntVar(&cfg.MaxConns, "max-conns", 0, "max_connections")
	flag.DurationVar(&cfg.AuthTimeout, "auth-timeout", 0, "authentication_timeout")
	flag.DurationVar(&cfg.RecvTimeout, "recv-timeout", 0, "pqlite.recv_timeout")
	flag.DurationVar(&cfg.SendTimeout, "send-timeout", 0, "pqlite.send_timeout")
	flag.IntVar(&cfg.MaxMessageSize, "max-message-size", 0, "pqlite.max_message_size")
	flag.Parse()
	cfg.Handler = handler{}
	cfg.User, cfg.Password, cfg.Auth = "postgres", "secret", wire.AuthMethod(*auth)

	if err := run(cfg, *addr, *unixDir); err != nil {
		fmt.Fprintln(os.Stderr, "wiretestd:", err)
		os.Exit(1)
	}
}

func run(cfg wire.Config, addr, unixDir string) error {
	srv, err := wire.NewServer(cfg)
	if err != nil {
		return err
	}
	tcp, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	port := tcp.Addr().(*net.TCPAddr).Port
	unix, err := wire.ListenUnix(unixDir, port)
	if err != nil {
		return err
	}
	errc := make(chan error, 2)
	go func() { errc <- srv.Serve(tcp) }()
	go func() { errc <- srv.Serve(unix) }()
	fmt.Printf("tcp=%s unix=%s/.s.PGSQL.%d\n", tcp.Addr(), unixDir, port)
	return <-errc
}

type handler struct{}

func (handler) Open(_ context.Context, st wire.Startup) (wire.Session, error) {
	return session{params: wire.DefaultParams(st.User)}, nil
}

type session struct{ params []wire.Param }

func (s session) Params() []wire.Param { return s.params }
func (session) TxStatus() byte         { return 'I' }
func (session) Close()                 {}

func (session) Simple(ctx context.Context, sql string, w wire.Results) error {
	switch {
	case strings.TrimSpace(sql) == "":
		w.Empty()
	case sql == "SELECT 1" || strings.HasPrefix(sql, "SELECT 1 "):
		w.RowDescription([]wire.Column{{Name: []byte("?column?"), DataTypeOID: 23, DataTypeSize: 4, TypeModifier: -1}})
		if err := w.DataRow([][]byte{[]byte("1")}); err != nil {
			return err
		}
		w.Complete("SELECT 1")
	case sql == "SELECT error":
		return pgerr.New("22012", "division by zero")
	case sql == "SELECT sleep":
		<-ctx.Done()
		return ctx.Err()
	default:
		return pgerr.New("42601", "syntax error at or near %q", sql)
	}
	return nil
}
