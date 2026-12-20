package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/LeanFoundry/pqlite/internal/wire"
	"github.com/LeanFoundry/pqlite/server"
)

// shutdownGrace is how long the sessions get to end after 57P01.
const shutdownGrace = 3 * time.Second

// settings collects the -c name=value flags.
type settings map[string]string

func (s settings) String() string { return "" }

func (s settings) Set(v string) error {
	name, value, ok := strings.Cut(v, "=")
	if !ok || name == "" {
		return errors.New("want name=value")
	}
	s[strings.ToLower(strings.ReplaceAll(name, "-", "_"))] = value // as ParseLongOption does
	return nil
}

// listenUnix listens on the Unix socket for port in dir. A socket file that
// nothing answers on, left by a killed server, is removed first.
func listenUnix(dir string, port int) (net.Listener, error) {
	ln, err := wire.ListenUnix(dir, port)
	if err == nil || !errors.Is(err, syscall.EADDRINUSE) {
		return ln, err
	}
	path := filepath.Join(dir, ".s.PGSQL."+strconv.Itoa(port))
	if c, derr := net.Dial("unix", path); derr == nil {
		c.Close()
		return nil, fmt.Errorf("another server is listening on %s", path)
	} else if !errors.Is(derr, syscall.ECONNREFUSED) {
		return nil, err
	}
	if fi, serr := os.Lstat(path); serr != nil || fi.Mode()&fs.ModeSocket == 0 {
		return nil, err
	}
	if err := os.Remove(path); err != nil {
		return nil, err
	}
	return wire.ListenUnix(dir, port)
}

// listenTCP listens on every address host resolves to, as PostgreSQL's
// listen_addresses does for localhost. host may be a comma-separated list, and
// "*" stands for every IPv4 and IPv6 address. With port 0 the first listener
// picks the port and the others use it. An address that fails is skipped with
// a log line unless none succeeds.
func listenTCP(host string, port int, lg *log.Logger) ([]net.Listener, error) {
	var ips []string
	for _, h := range strings.Split(host, ",") {
		h = strings.TrimSpace(h)
		if h == "*" {
			ips = append(ips, "0.0.0.0", "::")
			continue
		}
		addrs, err := net.DefaultResolver.LookupIPAddr(context.Background(), h)
		if err != nil {
			return nil, err
		}
		for _, a := range addrs {
			ips = append(ips, a.IP.String())
		}
	}
	var lns []net.Listener
	var first error
	seen := map[string]bool{}
	for _, ip := range ips {
		if seen[ip] {
			continue
		}
		seen[ip] = true
		network := "tcp6" // the IPv6 socket takes no IPv4 connections, as in PostgreSQL, so "::" does not clash with 0.0.0.0
		if !strings.Contains(ip, ":") {
			network = "tcp4"
		}
		ln, err := net.Listen(network, net.JoinHostPort(ip, strconv.Itoa(port)))
		if err != nil {
			lg.Printf("not listening on %s: %v", ip, err)
			if first == nil {
				first = err
			}
			continue
		}
		if port == 0 {
			port = ln.Addr().(*net.TCPAddr).Port
		}
		lns = append(lns, ln)
	}
	if len(lns) == 0 {
		return nil, first
	}
	return lns, nil
}

// listen makes the TCP listeners for host and port and, if sock is not empty, the Unix listener in
// that directory, and logs each address.
func listen(host string, port int, sock string, lg *log.Logger) ([]net.Listener, error) {
	lns, err := listenTCP(host, port, lg)
	if err != nil {
		return nil, err
	}
	tcpPort := lns[0].Addr().(*net.TCPAddr).Port
	for _, ln := range lns {
		lg.Printf("listening on %s", ln.Addr())
	}
	if sock != "" {
		u, err := listenUnix(sock, tcpPort)
		if err != nil {
			for _, ln := range lns {
				ln.Close()
			}
			return nil, err
		}
		lns = append(lns, u)
		lg.Printf("listening on %s", u.Addr())
	}
	return lns, nil
}

// serveExtension runs ext.Serve with the listeners in place of the server, until it returns.
func serveExtension(ext *Extension, cfg server.Config, host string, port int, sock string, fatal func(string, ...any) int) int {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	lns, err := listen(host, port, sock, cfg.Log)
	if err != nil {
		return fatal("%v", err)
	}
	err = ext.Serve(ctx, cfg, lns)
	for _, ln := range lns {
		ln.Close()
	}
	if err != nil {
		return fatal("%v", err)
	}
	return 0
}

// serve runs the server until SIGTERM or SIGINT.
func serve(args []string, stderr io.Writer, ext *Extension) int {
	fl := flag.NewFlagSet("serve", flag.ContinueOnError)
	fl.SetOutput(stderr)
	fl.Usage = func() {
		fmt.Fprintln(stderr, "usage: pqlite serve -D DIR [-h host] [-p port] [-k socketdir] [-U user] [--auth trust|scram-sha-256] [-c name=value]...")
		fl.PrintDefaults()
	}
	dir := dataDirFlag(fl)
	host := fl.String("h", "localhost", "TCP listen address")
	port := fl.Int("p", 5432, "TCP port")
	sock := fl.String("k", "", "directory for the Unix socket (none if empty)")
	user := fl.String("U", "postgres", "the user that may connect")
	auth := fl.String("auth", "trust", "trust or scram-sha-256 (password from $PQLITE_PASSWORD)")
	conf := settings{}
	fl.Var(conf, "c", "set a setting at start, name=value (repeatable)")
	if ext != nil && ext.Flags != nil {
		ext.Flags(fl)
	}
	if err := fl.Parse(args); err != nil {
		return 2
	}
	lg := newLogger(stderr)
	usage := func(format string, a ...any) int {
		lg.Printf("FATAL: "+format, a...)
		return 2
	}
	switch {
	case fl.NArg() > 0:
		return usage("unexpected argument %q", fl.Arg(0))
	case *dir == "":
		return usage(errNoDataDir)
	case *auth != "trust" && *auth != "scram-sha-256":
		return usage("--auth: %q is not trust or scram-sha-256", *auth)
	case *auth == "scram-sha-256" && os.Getenv("PQLITE_PASSWORD") == "":
		return usage("--auth scram-sha-256 needs the password in PQLITE_PASSWORD")
	case *port < 0 || *port > 65535:
		return usage("invalid port %d", *port)
	}
	extActive := false
	if ext != nil && ext.Active != nil {
		var err error
		if extActive, err = ext.Active(); err != nil {
			return usage("%v", err)
		}
	}
	fatal := func(format string, a ...any) int {
		lg.Printf("FATAL: "+format, a...)
		return 1
	}

	cfg := server.Config{
		Dir:      *dir,
		User:     *user,
		Password: os.Getenv("PQLITE_PASSWORD"),
		Auth:     *auth,
		Settings: conf,
		Version:  Version,
		Log:      lg,
	}
	if extActive && ext.Serve != nil {
		return serveExtension(ext, cfg, *host, *port, *sock, fatal)
	}

	srv, err := server.Open(cfg)
	if err != nil {
		return fatal("%v", err)
	}
	defer srv.Close()

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()

	goLimit, _, _ := server.MemoryShares(srv.Setting("pqlite.memory_limit") << 10)
	debug.SetMemoryLimit(goLimit)
	// Go runs at most pqlite.pool_size threads unless $GOMAXPROCS says otherwise: idle threads spin for work between
	// the short statements of many clients, which took half the CPU of a point select at 8 clients on 8 cores, and
	// more threads than read slots do not raise the throughput (16 and 32 clients measured).
	if os.Getenv("GOMAXPROCS") == "" {
		runtime.GOMAXPROCS(min(runtime.GOMAXPROCS(0), int(srv.Setting("pqlite.pool_size"))))
	}

	lns, err := listen(*host, *port, *sock, lg)
	if err != nil {
		return fatal("%v", err)
	}
	errc := make(chan error, len(lns))
	for _, ln := range lns {
		go func() { errc <- srv.Serve(ln) }()
	}
	lg.Printf("ready to accept connections")

	code := 0
	select {
	case <-ctx.Done():
		stop() // a second signal ends the process at once
		lg.Printf("received a termination signal: shutting down")
	case err := <-errc:
		lg.Printf("FATAL: listener failed: %v: shutting down", err)
		code = 1
	}
	sctx, cancel := context.WithTimeout(context.Background(), shutdownGrace)
	defer cancel()
	if err := srv.Shutdown(sctx); err != nil {
		lg.Printf("sessions did not end within %v: connections closed", shutdownGrace)
	}
	srv.Close()
	lg.Printf("shutdown complete")
	return code
}
