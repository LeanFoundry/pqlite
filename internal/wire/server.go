package wire

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"errors"
	"hash/fnv"
	mrand "math/rand/v2"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
)

// AuthMethod is how the configured user proves its identity.
type AuthMethod string

const (
	AuthTrust AuthMethod = "trust"
	AuthSCRAM AuthMethod = "scram-sha-256"
)

const smallMessage = 64 << 10 // messages up to this size skip the inbound budget

// Config holds the settings of plan section 5 that the wire layer enforces.
// Zero values select the defaults in parentheses.
type Config struct {
	Handler Handler

	// User is the one user that may connect; Password is its SCRAM password.
	User     string
	Password string
	Auth     AuthMethod

	MaxConns       int           // max_connections (128)
	AuthTimeout    time.Duration // authentication_timeout (30 s)
	RecvTimeout    time.Duration // pqlite.recv_timeout (30 s)
	SendTimeout    time.Duration // pqlite.send_timeout (30 s)
	MaxMessageSize int           // pqlite.max_message_size (8 MB)
	InboundBudget  int64         // process-wide budget for messages over 64 KB (16 MB, or twice MaxMessageSize if that is more)

	// NodeID names the node of a cluster. The process IDs of its sessions start with 8 bits taken from it (pidPrefix), so
	// that two nodes with different IDs never give the same one. Empty: 31 random bits.
	NodeID string

	// Log receives the events worth a log line, such as a client dropped
	// after pqlite.send_timeout. Nil discards them.
	Log func(format string, args ...any)
}

// Server accepts connections and runs one goroutine per connection.
type Server struct {
	cfg      Config
	verifier *scramVerifier
	budget   *budget

	ctx      context.Context
	stop     context.CancelFunc
	stopping atomic.Bool // Shutdown has begun
	wg       sync.WaitGroup

	mu        sync.Mutex
	closed    bool
	live      int // sessions past the startup packet
	listeners map[net.Listener]struct{}
	conns     map[net.Conn]struct{}
	cancels   map[uint32]*cancelKey
}

// cancelKey lets a cancel request interrupt the query a connection is running.
type cancelKey struct {
	key    []byte
	mu     sync.Mutex
	cancel context.CancelFunc
}

func (k *cancelKey) set(f context.CancelFunc) {
	k.mu.Lock()
	k.cancel = f
	k.mu.Unlock()
}

// NewServer applies the defaults to cfg and derives the SCRAM verifier.
func NewServer(cfg Config) (*Server, error) {
	if cfg.MaxConns == 0 {
		cfg.MaxConns = 128
	}
	for _, d := range []*time.Duration{&cfg.AuthTimeout, &cfg.RecvTimeout, &cfg.SendTimeout} {
		if *d == 0 {
			*d = 30 * time.Second
		}
	}
	if cfg.MaxMessageSize == 0 {
		cfg.MaxMessageSize = 8 << 20
	}
	if cfg.InboundBudget == 0 {
		cfg.InboundBudget = max(16<<20, 2*int64(cfg.MaxMessageSize))
	}
	if cfg.Auth == "" {
		cfg.Auth = AuthTrust
	}
	s := &Server{
		cfg:       cfg,
		budget:    newBudget(cfg.InboundBudget),
		listeners: map[net.Listener]struct{}{},
		conns:     map[net.Conn]struct{}{},
		cancels:   map[uint32]*cancelKey{},
	}
	s.ctx, s.stop = context.WithCancel(context.Background())
	if cfg.Auth == AuthSCRAM {
		v, err := newScramVerifier(cfg.Password)
		if err != nil {
			return nil, err
		}
		s.verifier = v
	}
	return s, nil
}

// ListenUnix listens on dir/.s.PGSQL.<port> with mode 0777, the PostgreSQL
// default for unix_socket_permissions.
func ListenUnix(dir string, port int) (net.Listener, error) {
	path := filepath.Join(dir, ".s.PGSQL."+strconv.Itoa(port))
	ln, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0o777); err != nil {
		ln.Close()
		return nil, err
	}
	return ln, nil
}

// ErrServerClosed is returned by Serve after Close.
var ErrServerClosed = errors.New("wire: server closed")

// Serve accepts connections on ln until Close or a permanent accept error. It
// retries a temporary one with a delay of 5 ms doubling to 1 s, as net/http
// does. It closes ln.
func (s *Server) Serve(ln net.Listener) error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		ln.Close()
		return ErrServerClosed
	}
	s.listeners[ln] = struct{}{}
	s.mu.Unlock()
	defer ln.Close()
	var delay time.Duration
	for {
		nc, err := ln.Accept()
		if err != nil {
			s.mu.Lock()
			closed := s.closed
			s.mu.Unlock()
			if closed {
				return ErrServerClosed
			}
			if ne, ok := err.(net.Error); ok && ne.Temporary() {
				delay = min(max(2*delay, 5*time.Millisecond), time.Second)
				select {
				case <-time.After(delay):
					continue
				case <-s.ctx.Done():
					return ErrServerClosed
				}
			}
			return err
		}
		delay = 0
		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			nc.Close()
			return ErrServerClosed
		}
		if len(s.conns)-s.live >= 2*s.cfg.MaxConns { // in startup, as PostgreSQL's child slots
			s.mu.Unlock()
			nc.Close()
			continue
		}
		s.conns[nc] = struct{}{}
		s.wg.Add(1)
		s.mu.Unlock()
		go s.handle(nc, false)
	}
}

// ServeTrusted serves nc, a connection that another node forwards, with no password: the link between the nodes has
// authenticated it. It returns when the connection ends.
func (s *Server) ServeTrusted(nc net.Conn) error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		nc.Close()
		return ErrServerClosed
	}
	s.conns[nc] = struct{}{}
	s.wg.Add(1)
	s.mu.Unlock()
	s.handle(nc, true)
	return nil
}

// Close stops the listeners, closes every connection and waits for the
// connection goroutines to finish.
func (s *Server) Close() error {
	s.closeSockets()
	s.stop()
	s.wg.Wait()
	return nil
}

func (s *Server) closeSockets() {
	s.mu.Lock()
	s.closed = true
	for ln := range s.listeners {
		ln.Close()
	}
	for nc := range s.conns {
		nc.Close()
	}
	s.mu.Unlock()
}

// Shutdown stops the listeners, cancels the running statements, sends FATAL
// 57P01 to every session, idle ones included, and waits for them to end. If ctx
// ends first it closes the connections without waiting and returns ctx.Err().
func (s *Server) Shutdown(ctx context.Context) error {
	s.stopping.Store(true)
	s.mu.Lock()
	s.closed = true
	for ln := range s.listeners {
		ln.Close()
	}
	// Wake the sessions blocked in a read; netReader keeps the deadline expired.
	for nc := range s.conns {
		nc.SetReadDeadline(time.Now())
	}
	s.mu.Unlock()
	s.stop()
	done := make(chan struct{})
	go func() {
		s.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		s.closeSockets()
		return ctx.Err()
	}
}

func (s *Server) handle(nc net.Conn, trusted bool) {
	defer func() {
		nc.Close()
		s.mu.Lock()
		delete(s.conns, nc)
		s.mu.Unlock()
		s.wg.Done()
	}()
	c := newConn(s, nc)
	c.trusted = trusted
	c.serve()
}

// admit counts a session against max_connections.
func (s *Server) admit() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.live >= s.cfg.MaxConns {
		return false
	}
	s.live++
	return true
}

func (s *Server) leave() {
	s.mu.Lock()
	s.live--
	s.mu.Unlock()
}

// register allocates the process ID and secret key of a session. The key has
// 32 bytes for protocol 3.2 and 4 for 3.0, as in PostgreSQL 18. The process ID is random, positive, not in use, and
// has the node's prefix: a notification carries it to the listeners of every node, so a counter would give the same
// one on each. Two nodes whose IDs have the same prefix (1 in 256) may still give one number to two sessions, which
// only makes a client take another session's notification for its own.
func (s *Server) register(minor int) (uint32, *cancelKey) {
	n := 4
	if minor >= 2 {
		n = 32
	}
	k := &cancelKey{key: make([]byte, n)}
	rand.Read(k.key)
	for {
		pid := mrand.Uint32() & 0x7fffffff
		if s.cfg.NodeID != "" {
			pid = pidPrefix(s.cfg.NodeID)<<23 | pid&0x7fffff
		}
		s.mu.Lock()
		if _, used := s.cancels[pid]; pid != 0 && !used {
			s.cancels[pid] = k
			s.mu.Unlock()
			return pid, k
		}
		s.mu.Unlock()
	}
}

// pidPrefix is the 8 bits that the process IDs of the node id start with after the sign bit: its FNV-1a hash folded.
func pidPrefix(id string) uint32 {
	h := fnv.New32a()
	h.Write([]byte(id))
	v := h.Sum32()
	return (v ^ v>>8 ^ v>>16 ^ v>>24) & 0xff
}

func (s *Server) unregister(pid uint32) {
	s.mu.Lock()
	delete(s.cancels, pid)
	s.mu.Unlock()
}

// cancelRequest interrupts the running query of the session with this process
// ID and key. A wrong key or an idle session does nothing, as in PostgreSQL.
func (s *Server) cancelRequest(pid uint32, key []byte) {
	s.mu.Lock()
	k := s.cancels[pid]
	s.mu.Unlock()
	if k == nil || subtle.ConstantTimeCompare(k.key, key) != 1 {
		return
	}
	k.mu.Lock()
	if k.cancel != nil {
		k.cancel()
	}
	k.mu.Unlock()
}
