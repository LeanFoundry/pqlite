package peerlink

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

var (
	keyA = bytes.Repeat([]byte{0xA1}, 32)
	keyB = bytes.Repeat([]byte{0xB2}, 32)
	keyC = bytes.Repeat([]byte{0xC3}, 32)
)

// countingListener counts accepted TCP connections.
type countingListener struct {
	net.Listener
	accepted atomic.Int64
}

func (c *countingListener) Accept() (net.Conn, error) {
	conn, err := c.Listener.Accept()
	if err == nil {
		c.accepted.Add(1)
	}
	return conn, err
}

type testNode struct {
	link     *Link
	ln       *countingListener
	cluster  atomic.Value // string
	failures chan string
}

func (n *testNode) h2c() string { return n.ln.Addr().String() }
func (n *testNode) ws() string  { return "ws://" + n.ln.Addr().String() + DefaultPath }

// carriers lists both carriers by the address form that reaches a node.
var carriers = []struct {
	name string
	addr func(addr string) string
}{
	{"h2c", func(a string) string { return a }},
	{"ws", func(a string) string { return "ws://" + a + DefaultPath }},
}

// startNode creates a Link that serves on a loopback port. mut may adjust the
// config before the Link is created.
func startNode(t *testing.T, id string, mut func(*Config)) *testNode {
	t.Helper()
	n := &testNode{failures: make(chan string, 64)}
	n.cluster.Store("")
	cfg := Config{
		NodeID:      id,
		Nonce:       "nonce-" + id,
		ClusterID:   func() string { return n.cluster.Load().(string) },
		ClusterKeys: [][]byte{keyA},
		Timeout:     5 * time.Second,
		OnAuthFailure: func(h string) {
			select {
			case n.failures <- h:
			default:
			}
		},
	}
	if mut != nil {
		mut(&cfg)
	}
	l, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	n.link = l
	n.ln = &countingListener{Listener: ln}
	served := make(chan error, 1)
	go func() { served <- l.Serve(n.ln) }()
	t.Cleanup(func() {
		l.Close()
		select {
		case err := <-served:
			if err != nil {
				t.Errorf("Serve: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Error("Serve did not return after Close")
		}
	})
	return n
}

func ctxT(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	t.Cleanup(cancel)
	return ctx
}

// accept1 accepts one conn from lis with a timeout.
func accept1(t *testing.T, lis net.Listener) net.Conn {
	t.Helper()
	type res struct {
		c   net.Conn
		err error
	}
	ch := make(chan res, 1)
	go func() { c, err := lis.Accept(); ch <- res{c, err} }()
	select {
	case r := <-ch:
		if r.err != nil {
			t.Fatalf("Accept: %v", r.err)
		}
		t.Cleanup(func() { r.c.Close() })
		return r.c
	case <-time.After(10 * time.Second):
		t.Fatal("Accept timed out")
		return nil
	}
}

// dial1 dials and registers cleanup.
func dial1(t *testing.T, l *Link, addr string, c byte) (net.Conn, Identity) {
	t.Helper()
	conn, id, err := l.Dial(ctxT(t), addr, c)
	if err != nil {
		t.Fatalf("Dial %s: %v", addr, err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn, id
}

func randBytes(n int) []byte {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return b
}

// waitFor polls cond until it is true or the timeout passes.
func waitFor(t *testing.T, timeout time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// setVar sets a package variable for the length of a test.
func setVar[T any](t *testing.T, p *T, v T) {
	t.Helper()
	old := *p
	*p = v
	t.Cleanup(func() { *p = old })
}

// proxy is a TCP forwarder that can freeze (a black hole: connections stay
// open and no bytes move) and can tee each direction into a writer.
type proxy struct {
	ln     net.Listener
	target string
	frozen atomic.Bool
	tap    [2]io.Writer // client to server, server to client
	mu     sync.Mutex
	conns  []net.Conn
}

func newProxy(t *testing.T, target string, tap [2]io.Writer) *proxy {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := &proxy{ln: ln, target: target, tap: tap}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			up, err := net.Dial("tcp", target)
			if err != nil {
				c.Close()
				continue
			}
			p.mu.Lock()
			p.conns = append(p.conns, c, up)
			p.mu.Unlock()
			go p.pump(c, up, p.tap[0])
			go p.pump(up, c, p.tap[1])
		}
	}()
	t.Cleanup(func() {
		ln.Close()
		p.mu.Lock()
		for _, c := range p.conns {
			c.Close()
		}
		p.mu.Unlock()
	})
	return p
}

func (p *proxy) addr() string { return p.ln.Addr().String() }

func (p *proxy) pump(src, dst net.Conn, tap io.Writer) {
	defer src.Close()
	defer dst.Close()
	buf := make([]byte, 32<<10)
	for {
		n, err := src.Read(buf)
		if n > 0 {
			for p.frozen.Load() {
				time.Sleep(5 * time.Millisecond)
			}
			if tap != nil {
				tap.Write(buf[:n])
			}
			if _, werr := dst.Write(buf[:n]); werr != nil {
				return
			}
		}
		if err != nil {
			return
		}
	}
}

// wsFrameStats parses the WebSocket frames of one direction of a proxied
// connection and records the largest frame payload.
type wsFrameStats struct {
	maxPayload atomic.Int64
	frames     atomic.Int64
	fragmented atomic.Int64
}

// writer returns the tee target; parsing runs until the pipe closes.
func (w *wsFrameStats) writer(t *testing.T) io.Writer {
	pr, pw := io.Pipe()
	t.Cleanup(func() { pw.Close() })
	go func() {
		br := bufio.NewReader(pr)
		// Skip the HTTP upgrade message.
		var tail []byte
		for {
			b, err := br.ReadByte()
			if err != nil {
				return
			}
			tail = append(tail, b)
			if len(tail) > 4 {
				tail = tail[1:]
			}
			if bytes.Equal(tail, []byte("\r\n\r\n")) {
				break
			}
		}
		for {
			var h [2]byte
			if _, err := io.ReadFull(br, h[:]); err != nil {
				return
			}
			fin := h[0]&0x80 != 0
			op := h[0] & 0x0f
			masked := h[1]&0x80 != 0
			n := int64(h[1] & 0x7f)
			switch n {
			case 126:
				var e [2]byte
				if _, err := io.ReadFull(br, e[:]); err != nil {
					return
				}
				n = int64(e[0])<<8 | int64(e[1])
			case 127:
				var e [8]byte
				if _, err := io.ReadFull(br, e[:]); err != nil {
					return
				}
				n = 0
				for _, c := range e {
					n = n<<8 | int64(c)
				}
			}
			if masked {
				var m [4]byte
				if _, err := io.ReadFull(br, m[:]); err != nil {
					return
				}
			}
			if _, err := io.CopyN(io.Discard, br, n); err != nil {
				return
			}
			if op == 2 || op == 0 { // data frames only
				w.frames.Add(1)
				if !fin || op == 0 {
					w.fragmented.Add(1)
				}
				for {
					cur := w.maxPayload.Load()
					if n <= cur || w.maxPayload.CompareAndSwap(cur, n) {
						break
					}
				}
			}
		}
	}()
	return pw
}

func bytesReader(b []byte) io.Reader { return bytes.NewReader(b) }
