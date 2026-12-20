package peerlink

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestParseAddr(t *testing.T) {
	tests := []struct {
		in      string
		want    Addr
		wantErr bool
	}{
		{in: "node-2.internal:8301", want: Addr{Raw: "node-2.internal:8301", Carrier: "h2c", URL: "http://node-2.internal:8301/raft/v1"}},
		{in: "h2c://10.0.0.5:8301", want: Addr{Raw: "h2c://10.0.0.5:8301", Carrier: "h2c", URL: "http://10.0.0.5:8301/raft/v1"}},
		{in: "h2c://10.0.0.5:8301/raft/v1#nonvoter", want: Addr{Raw: "h2c://10.0.0.5:8301/raft/v1", Carrier: "h2c", URL: "http://10.0.0.5:8301/raft/v1", NonVoter: true}},
		{in: "[::1]:8301", want: Addr{Raw: "[::1]:8301", Carrier: "h2c", URL: "http://[::1]:8301/raft/v1"}},
		{in: "ws://127.0.0.1:9000/raft/v1", want: Addr{Raw: "ws://127.0.0.1:9000/raft/v1", Carrier: "ws", URL: "ws://127.0.0.1:9000/raft/v1"}},
		{in: "ws://relay:9000", want: Addr{Raw: "ws://relay:9000", Carrier: "ws", URL: "ws://relay:9000/raft/v1"}},
		{in: "wss://raft-node-2.example.com/raft/v1", want: Addr{Raw: "wss://raft-node-2.example.com/raft/v1", Carrier: "wss", URL: "wss://raft-node-2.example.com/raft/v1"}},
		{in: "wss://raft-node-2.example.com#nonvoter", want: Addr{Raw: "wss://raft-node-2.example.com", Carrier: "wss", URL: "wss://raft-node-2.example.com/raft/v1", NonVoter: true}},
		{in: "wss://edge.example.com:8443/custom/path", want: Addr{Raw: "wss://edge.example.com:8443/custom/path", Carrier: "wss", URL: "wss://edge.example.com:8443/custom/path"}},
		{in: "node:8301#nonvoter", want: Addr{Raw: "node:8301", Carrier: "h2c", URL: "http://node:8301/raft/v1", NonVoter: true}},
		{in: "", wantErr: true},
		{in: "#nonvoter", wantErr: true},
		{in: "node-2.internal", wantErr: true},
		{in: "h2c://node", wantErr: true},
		{in: "http://node:8301", wantErr: true},
		{in: "ws://", wantErr: true},
		{in: "node:99999", wantErr: true},
		{in: "node:abc", wantErr: true},
		{in: "node:8301#voter", wantErr: true},
		{in: "node:8301?x=1", wantErr: true},
	}
	for _, tc := range tests {
		got, err := ParseAddr(tc.in)
		if tc.wantErr {
			if err == nil {
				t.Errorf("ParseAddr(%q) = %+v, want error", tc.in, got)
			}
			continue
		}
		if err != nil {
			t.Errorf("ParseAddr(%q): %v", tc.in, err)
			continue
		}
		if got != tc.want {
			t.Errorf("ParseAddr(%q) = %+v, want %+v", tc.in, got, tc.want)
		}
	}
}

func TestHandshakeAndIdentity(t *testing.T) {
	for _, c := range carriers {
		t.Run(c.name, func(t *testing.T) {
			a := startNode(t, "node-a", nil)
			b := startNode(t, "node-b", nil)
			b.cluster.Store("cluster-1")
			lis := b.link.Listen(0x90)

			conn, id := dial1(t, a.link, c.addr(b.h2c()), 0x90)
			if id.NodeID != "node-b" || id.Nonce != "nonce-node-b" || id.ClusterID != "cluster-1" || id.Client {
				t.Fatalf("dialer saw identity %+v", id)
			}
			srv := accept1(t, lis)
			sid, ok := IdentityOf(srv)
			if !ok || sid.NodeID != "node-a" || sid.Nonce != "nonce-node-a" || sid.ClusterID != "" || sid.Client {
				t.Fatalf("listener saw identity %+v ok=%v", sid, ok)
			}

			if _, err := conn.Write([]byte("hello")); err != nil {
				t.Fatal(err)
			}
			got := make([]byte, 5)
			if _, err := io.ReadFull(srv, got); err != nil || string(got) != "hello" {
				t.Fatalf("server read %q, %v", got, err)
			}
			if _, err := srv.Write([]byte("world")); err != nil {
				t.Fatal(err)
			}
			if _, err := io.ReadFull(conn, got); err != nil || string(got) != "world" {
				t.Fatalf("client read %q, %v", got, err)
			}

			// ClusterID is read per handshake.
			b.cluster.Store("cluster-2")
			pid, err := a.link.Probe(ctxT(t), c.addr(b.h2c()))
			if err != nil || pid.ClusterID != "cluster-2" {
				t.Fatalf("Probe = %+v, %v", pid, err)
			}
		})
	}
}

func TestWrongKeyRejectedOnBothSides(t *testing.T) {
	for _, c := range carriers {
		t.Run(c.name, func(t *testing.T) {
			a := startNode(t, "node-a", nil)
			b := startNode(t, "node-b", func(cfg *Config) { cfg.ClusterKeys = [][]byte{keyB} })
			b.link.Listen(0x90)
			a.link.Listen(0x90)

			// A dials B: B rejects the MAC, A's dial fails.
			if _, _, err := a.link.Dial(ctxT(t), c.addr(b.h2c()), 0x90); err == nil {
				t.Fatal("dial with the wrong key succeeded")
			}
			select {
			case h := <-b.failures:
				if h != "127.0.0.1" {
					t.Errorf("failure host = %q", h)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("listener did not report the failed handshake")
			}
			if n := b.link.Stats().AuthFailures; n != 1 {
				t.Errorf("listener AuthFailures = %d, want 1", n)
			}

			// B dials A: A rejects, the same way.
			if _, _, err := b.link.Dial(ctxT(t), c.addr(a.h2c()), 0x90); err == nil {
				t.Fatal("reverse dial with the wrong key succeeded")
			}
			select {
			case <-a.failures:
			case <-time.After(5 * time.Second):
				t.Fatal("A did not report the failed handshake")
			}
			if _, err := a.link.Probe(ctxT(t), c.addr(b.h2c())); err == nil {
				t.Fatal("probe with the wrong key succeeded")
			}
		})
	}
}

func TestKeyRotation(t *testing.T) {
	for _, c := range carriers {
		t.Run(c.name, func(t *testing.T) {
			// A signs with keyA and also accepts keyB; B signs with keyB and
			// accepts keyA second. Each side's first key is the other's second.
			a := startNode(t, "node-a", func(cfg *Config) { cfg.ClusterKeys = [][]byte{keyA, keyB} })
			b := startNode(t, "node-b", func(cfg *Config) { cfg.ClusterKeys = [][]byte{keyB, keyA} })
			lisA := a.link.Listen(0x91)
			lisB := b.link.Listen(0x91)

			dial1(t, a.link, c.addr(b.h2c()), 0x91)
			accept1(t, lisB)
			dial1(t, b.link, c.addr(a.h2c()), 0x91)
			accept1(t, lisA)

			// A node that only knows the new key cannot talk to one that only
			// knows the old key.
			old := startNode(t, "node-old", nil)                                                      // keyA only
			fresh := startNode(t, "node-new", func(cfg *Config) { cfg.ClusterKeys = [][]byte{keyB} }) // keyB only
			if _, err := fresh.link.Probe(ctxT(t), c.addr(old.h2c())); err == nil {
				t.Fatal("keys with no overlap authenticated")
			}
		})
	}
}

func TestClientKeys(t *testing.T) {
	for _, c := range carriers {
		t.Run(c.name, func(t *testing.T) {
			n := startNode(t, "node-a", func(cfg *Config) { cfg.ClientKeys = [][]byte{keyC} })
			peer := startNode(t, "node-b", nil)
			app := n.link.Listen(0x80)
			raftL := n.link.Listen(ChanRaft)
			clusterL := n.link.Listen(ChanCluster)
			driverL := n.link.Listen(ChanDriver)
			addr := c.addr(n.h2c())

			// A client key opens an application channel.
			cc, err := DialClient(ctxT(t), addr, keyC, 0x80)
			if err != nil {
				t.Fatalf("DialClient: %v", err)
			}
			defer cc.Close()
			srv := accept1(t, app)
			id, _ := IdentityOf(srv)
			if !id.Client || id.NodeID != "" {
				t.Fatalf("listener identity = %+v, want client", id)
			}
			if _, err := cc.Write([]byte("ping")); err != nil {
				t.Fatal(err)
			}
			buf := make([]byte, 4)
			if _, err := io.ReadFull(srv, buf); err != nil || string(buf) != "ping" {
				t.Fatalf("read %q, %v", buf, err)
			}
			if _, err := srv.Write([]byte("pong")); err != nil {
				t.Fatal(err)
			}
			if _, err := io.ReadFull(cc, buf); err != nil || string(buf) != "pong" {
				t.Fatalf("client read %q, %v", buf, err)
			}
			if FirstAppChannel != 0x80 {
				t.Fatal("FirstAppChannel")
			}

			// It is refused on the internal channels: the listener closes the
			// stream and nothing reaches the channel listeners.
			for _, ch := range []byte{ChanRaft, ChanCluster, ChanDriver, ChanPG} {
				rc, err := DialClient(ctxT(t), addr, keyC, ch)
				if err != nil {
					t.Fatalf("DialClient(%d): %v", ch, err)
				}
				rc.SetReadDeadline(time.Now().Add(5 * time.Second))
				if _, err := rc.Read(make([]byte, 1)); err == nil {
					t.Fatalf("channel %d: read returned data, want a closed stream", ch)
				} else if errors.Is(err, context.DeadlineExceeded) || strings.Contains(err.Error(), "deadline") {
					t.Fatalf("channel %d: stream was not closed: %v", ch, err)
				}
				rc.Close()
			}
			// A cluster peer on the same channels still gets through, and it is
			// the first conn each listener sees.
			for ch, lis := range map[byte]net.Listener{ChanRaft: raftL, ChanCluster: clusterL, ChanDriver: driverL} {
				dial1(t, peer.link, addr, ch)
				pc := accept1(t, lis)
				if pid, _ := IdentityOf(pc); pid.Client || pid.NodeID != "node-b" {
					t.Fatalf("channel %d: first conn was %+v, want the cluster peer", ch, pid)
				}
			}
		})
	}
}

// A peer dials the stream channel of replication and exchanges bytes with the listener, which sees the peer's
// node ID; a client key is refused on it, as on the other channels below 0x80.
func TestChanStream(t *testing.T) {
	if ChanStream != 5 {
		t.Fatalf("ChanStream = %d, want 5", ChanStream)
	}
	for _, c := range carriers {
		t.Run(c.name, func(t *testing.T) {
			n := startNode(t, "node-a", func(cfg *Config) { cfg.ClientKeys = [][]byte{keyC} })
			peer := startNode(t, "node-b", nil)
			lis := n.link.Listen(ChanStream)
			addr := c.addr(n.h2c())

			conn, _ := dial1(t, peer.link, addr, ChanStream)
			srv := accept1(t, lis)
			if id, _ := IdentityOf(srv); id.Client || id.NodeID != "node-b" {
				t.Fatalf("listener identity = %+v, want the cluster peer node-b", id)
			}
			if _, err := conn.Write([]byte("ping")); err != nil {
				t.Fatal(err)
			}
			buf := make([]byte, 4)
			if _, err := io.ReadFull(srv, buf); err != nil || string(buf) != "ping" {
				t.Fatalf("read %q, %v", buf, err)
			}

			rc, err := DialClient(ctxT(t), addr, keyC, ChanStream)
			if err != nil {
				t.Fatalf("DialClient: %v", err)
			}
			defer rc.Close()
			rc.SetReadDeadline(time.Now().Add(5 * time.Second))
			if _, err := rc.Read(make([]byte, 1)); err == nil || strings.Contains(err.Error(), "deadline") {
				t.Fatalf("a client key on the stream channel: read = %v, want the stream closed", err)
			}
		})
	}
}

func TestClientKeysWrongKeys(t *testing.T) {
	for _, c := range carriers {
		t.Run(c.name, func(t *testing.T) {
			n := startNode(t, "node-a", func(cfg *Config) { cfg.ClientKeys = [][]byte{keyC} })
			n.link.Listen(0x80)
			addr := c.addr(n.h2c())
			// The cluster key used as a client key fails: the client label is
			// not accepted under a peer key.
			if _, err := DialClient(ctxT(t), addr, keyA, 0x80); err == nil {
				t.Fatal("peer key accepted as client key")
			}
			// A client key used as a peer key fails too.
			other := startNode(t, "node-b", func(cfg *Config) { cfg.ClusterKeys = [][]byte{keyC} })
			if _, err := other.link.Probe(ctxT(t), addr); err == nil {
				t.Fatal("client key accepted as peer key")
			}
			if n.link.Stats().AuthFailures < 2 {
				t.Errorf("AuthFailures = %d, want at least 2", n.link.Stats().AuthFailures)
			}
		})
	}
}

func TestProbeLeavesNoStreams(t *testing.T) {
	for _, c := range carriers {
		t.Run(c.name, func(t *testing.T) {
			a := startNode(t, "node-a", nil)
			b := startNode(t, "node-b", nil)
			for range 3 {
				id, err := a.link.Probe(ctxT(t), c.addr(b.h2c()))
				if err != nil || id.NodeID != "node-b" || id.Nonce != "nonce-node-b" {
					t.Fatalf("Probe = %+v, %v", id, err)
				}
			}
			// Self detection: probing one's own address returns the own nonce.
			self, err := a.link.Probe(ctxT(t), c.addr(a.h2c()))
			if err != nil || self.NodeID != "node-a" || self.Nonce != "nonce-node-a" {
				t.Fatalf("self Probe = %+v, %v", self, err)
			}
			waitFor(t, 5*time.Second, "all probe streams to close", func() bool {
				return a.link.Stats().OpenStreams == 0 && b.link.Stats().OpenStreams == 0
			})
		})
	}
}

func TestProbeReportsDuplicateNodeIDToListener(t *testing.T) {
	for _, c := range carriers {
		t.Run(c.name, func(t *testing.T) {
			got := make(chan Identity, 4)
			a := startNode(t, "node-a", func(cfg *Config) {
				cfg.OnDuplicate = func(_ string, id Identity) { got <- id }
			})
			b := startNode(t, "node-b", nil)
			// A different node ID is not a duplicate, and neither is the
			// node's own nonce.
			if _, err := b.link.Probe(ctxT(t), c.addr(a.h2c())); err != nil {
				t.Fatal(err)
			}
			if _, err := a.link.Probe(ctxT(t), c.addr(a.h2c())); err != nil {
				t.Fatal(err)
			}
			select {
			case id := <-got:
				t.Fatalf("OnDuplicate for %+v", id)
			case <-time.After(200 * time.Millisecond):
			}
			// A second process with node-a's ID and another nonce.
			twin := startNode(t, "node-a", func(cfg *Config) { cfg.Nonce = "other-nonce" })
			if _, err := twin.link.Probe(ctxT(t), c.addr(a.h2c())); err != nil {
				t.Fatal(err)
			}
			select {
			case id := <-got:
				if id.NodeID != "node-a" || id.Nonce != "other-nonce" {
					t.Fatalf("OnDuplicate identity = %+v", id)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("OnDuplicate was not called")
			}
		})
	}
}

func TestUnknownChannelClosed(t *testing.T) {
	for _, c := range carriers {
		t.Run(c.name, func(t *testing.T) {
			a := startNode(t, "node-a", nil)
			b := startNode(t, "node-b", nil)
			conn, _ := dial1(t, a.link, c.addr(b.h2c()), 0xA0) // nobody listens
			conn.SetReadDeadline(time.Now().Add(5 * time.Second))
			if _, err := conn.Read(make([]byte, 1)); err == nil || strings.Contains(err.Error(), "deadline") {
				t.Fatalf("read on a channel without listener = %v, want the stream closed", err)
			}
		})
	}
}

func TestPayload1MiB(t *testing.T) {
	for _, c := range carriers {
		t.Run(c.name, func(t *testing.T) {
			a := startNode(t, "node-a", nil)
			b := startNode(t, "node-b", nil)
			lis := b.link.Listen(0x90)
			cc, _ := dial1(t, a.link, c.addr(b.h2c()), 0x90)
			sc := accept1(t, lis)
			up, down := randBytes(1<<20), randBytes(1<<20)

			var wg sync.WaitGroup
			errs := make(chan error, 4)
			send := func(w io.Writer, p []byte) {
				defer wg.Done()
				if _, err := w.Write(p); err != nil {
					errs <- err
				}
			}
			recv := func(r io.Reader, want []byte) {
				defer wg.Done()
				got := make([]byte, len(want))
				if _, err := io.ReadFull(r, got); err != nil {
					errs <- err
					return
				}
				if !bytes.Equal(got, want) {
					errs <- errors.New("payload differs")
				}
			}
			wg.Add(4)
			go send(cc, up)
			go send(sc, down)
			go recv(sc, up)
			go recv(cc, down)
			wg.Wait()
			close(errs)
			for err := range errs {
				t.Error(err)
			}
		})
	}
}

func TestWebSocketMessagesAtMost64KiB(t *testing.T) {
	a := startNode(t, "node-a", nil)
	b := startNode(t, "node-b", nil)
	lis := b.link.Listen(0x90)
	var up, down wsFrameStats
	p := newProxy(t, b.h2c(), [2]io.Writer{up.writer(t), down.writer(t)})

	cc, _ := dial1(t, a.link, "ws://"+p.addr()+DefaultPath, 0x90)
	sc := accept1(t, lis)
	data := randBytes(1 << 20)
	done := make(chan error, 4)
	for _, w := range []io.Writer{cc, sc} {
		go func() { _, err := w.Write(data); done <- err }()
	}
	for _, r := range []io.Reader{sc, cc} {
		go func() { _, err := io.ReadFull(r, make([]byte, len(data))); done <- err }()
	}
	for range 4 {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	for name, st := range map[string]*wsFrameStats{"client to server": &up, "server to client": &down} {
		waitFor(t, 5*time.Second, name+" frames parsed", func() bool { return st.frames.Load() > 0 })
		if m := st.maxPayload.Load(); m > 64<<10 {
			t.Errorf("%s: largest message %d bytes, want at most 65536", name, m)
		}
		if st.fragmented.Load() != 0 {
			t.Errorf("%s: fragmented messages seen", name)
		}
	}
	if up.frames.Load() < 1<<20/(64<<10) {
		t.Errorf("only %d frames for 1 MiB", up.frames.Load())
	}
}

func TestH2CStreamsShareOneTCPConnection(t *testing.T) {
	a := startNode(t, "node-a", nil)
	b := startNode(t, "node-b", nil)
	lis := b.link.Listen(0x90)

	var conns []net.Conn
	for range 5 {
		c, _ := dial1(t, a.link, b.h2c(), 0x90)
		conns = append(conns, c)
	}
	// Concurrent dials too.
	var wg sync.WaitGroup
	var mu sync.Mutex
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c, _, err := a.link.Dial(ctxT(t), b.h2c(), 0x90)
			if err != nil {
				t.Error(err)
				return
			}
			mu.Lock()
			conns = append(conns, c)
			mu.Unlock()
		}()
	}
	wg.Wait()
	if _, err := a.link.Probe(ctxT(t), b.h2c()); err != nil {
		t.Fatal(err)
	}
	for range conns {
		accept1(t, lis)
	}
	for _, c := range conns {
		defer c.Close()
	}
	if n := b.ln.accepted.Load(); n != 1 {
		t.Fatalf("listener accepted %d TCP connections for %d streams, want 1", n, len(conns))
	}
	st := a.link.Stats()
	if st.Dials["h2c"] != 26 || st.OpenStreams < 25 {
		t.Errorf("stats = %+v", st)
	}
	if st.LastRTT["h2c"] <= 0 {
		t.Errorf("h2c RTT not recorded: %+v", st.LastRTT)
	}
}

func TestKeepaliveDetectsDeadLink(t *testing.T) {
	setVar(t, &KeepaliveInterval, 150*time.Millisecond)

	t.Run("blackhole", func(t *testing.T) {
		for _, c := range carriers {
			t.Run(c.name, func(t *testing.T) {
				a := startNode(t, "node-a", nil)
				b := startNode(t, "node-b", nil)
				lis := b.link.Listen(0x90)
				p := newProxy(t, b.h2c(), [2]io.Writer{})
				conn, _ := dial1(t, a.link, c.addr(p.addr()), 0x90)
				srv := accept1(t, lis)

				// The link works, then the path stops carrying bytes.
				conn.Write([]byte("x"))
				io.ReadFull(srv, make([]byte, 1))
				p.frozen.Store(true)

				readErr := make(chan error, 1)
				go func() { _, err := conn.Read(make([]byte, 1)); readErr <- err }()
				start := time.Now()
				select {
				case err := <-readErr:
					if err == nil {
						t.Fatal("read returned data on a frozen link")
					}
					if d := time.Since(start); d > 10*KeepaliveInterval {
						t.Errorf("dead link noticed after %v, want within about 2 intervals", d)
					}
				case <-time.After(5 * time.Second):
					t.Fatal("dead link was not detected")
				}
			})
		}
	})

	t.Run("ws peer stops reading", func(t *testing.T) {
		a := startNode(t, "node-a", nil)
		b := startNode(t, "node-b", nil)
		lis := b.link.Listen(0x90)
		conn, _ := dial1(t, a.link, b.ws(), 0x90)
		accept1(t, lis) // accepted and never read
		conn.Write(randBytes(4096))

		readErr := make(chan error, 1)
		go func() { _, err := conn.Read(make([]byte, 1)); readErr <- err }()
		select {
		case err := <-readErr:
			if err == nil {
				t.Fatal("read returned data")
			}
		case <-time.After(5 * time.Second):
			t.Fatal("a peer that stopped reading was not detected")
		}
		if rtt := a.link.Stats().LastRTT["ws"]; rtt < 0 {
			t.Errorf("rtt = %v", rtt)
		}
	})

	t.Run("healthy idle link survives", func(t *testing.T) {
		for _, c := range carriers {
			t.Run(c.name, func(t *testing.T) {
				a := startNode(t, "node-a", nil)
				b := startNode(t, "node-b", nil)
				lis := b.link.Listen(0x90)
				conn, _ := dial1(t, a.link, c.addr(b.h2c()), 0x90)
				srv := accept1(t, lis)
				time.Sleep(10 * KeepaliveInterval)
				// The application never read during the idle time, yet the
				// pings were answered and the stream still works.
				if _, err := conn.Write([]byte("still")); err != nil {
					t.Fatal(err)
				}
				buf := make([]byte, 5)
				if _, err := io.ReadFull(srv, buf); err != nil || string(buf) != "still" {
					t.Fatalf("read %q, %v", buf, err)
				}
				if c.name == "ws" && a.link.Stats().LastRTT["ws"] <= 0 {
					t.Error("ws RTT not recorded by keepalive")
				}
			})
		}
	})
}

func TestFailedHandshakeRateLimit(t *testing.T) {
	setVar(t, &FailureLimit, 3)
	setVar(t, &FailureWindow, time.Minute)
	for _, c := range carriers {
		t.Run(c.name, func(t *testing.T) {
			good := startNode(t, "node-a", nil)
			bad := startNode(t, "node-x", func(cfg *Config) { cfg.ClusterKeys = [][]byte{keyB} })
			target := startNode(t, "node-b", nil)
			target.link.Listen(0x90)
			addr := c.addr(target.h2c())
			for range 3 {
				if _, err := bad.link.Probe(ctxT(t), addr); err == nil {
					t.Fatal("bad key accepted")
				}
			}
			waitFor(t, 5*time.Second, "failures to be counted", func() bool { return target.link.Stats().AuthFailures >= 3 })
			// The host is now blocked, even with the right key.
			_, err := good.link.Probe(ctxT(t), addr)
			if err == nil || !strings.Contains(err.Error(), "429") {
				t.Fatalf("Probe after the limit = %v, want an HTTP 429 refusal", err)
			}
			if target.link.Stats().RateLimited == 0 {
				t.Error("RateLimited not counted")
			}
		})
	}
}

func TestLimiterWindow(t *testing.T) {
	l := newLimiter(2, time.Minute)
	t0 := time.Unix(1000, 0)
	l.fail("h", t0)
	if l.blocked("h", t0) {
		t.Fatal("blocked after one failure")
	}
	l.fail("h", t0.Add(time.Second))
	if !l.blocked("h", t0.Add(2*time.Second)) {
		t.Fatal("not blocked at the limit")
	}
	if l.blocked("other", t0) {
		t.Fatal("other host blocked")
	}
	if l.blocked("h", t0.Add(61*time.Second)) == false {
		return
	}
	t.Fatal("still blocked after the oldest failure left the window")
}

func TestLinkClose(t *testing.T) {
	a := startNode(t, "node-a", nil)
	b := startNode(t, "node-b", nil)
	lis := b.link.Listen(0x90)
	conn, _ := dial1(t, a.link, b.h2c(), 0x90)
	srv := accept1(t, lis)
	b.link.Close()
	if _, err := lis.Accept(); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("Accept after Close = %v", err)
	}
	srv.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := srv.Read(make([]byte, 1)); err == nil {
		t.Fatal("stream survived Close")
	}
	conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := conn.Read(make([]byte, 1)); err == nil {
		t.Fatal("peer stream survived Close")
	}
	if _, _, err := b.link.Dial(ctxT(t), a.h2c(), 0x90); err == nil {
		t.Fatal("Dial after Close succeeded")
	}
}

func TestNewValidation(t *testing.T) {
	if _, err := New(Config{ClusterKeys: [][]byte{keyA}}); err == nil {
		t.Error("missing NodeID accepted")
	}
	if _, err := New(Config{NodeID: "n"}); err == nil {
		t.Error("missing keys accepted")
	}
	if _, err := New(Config{NodeID: "n", ClusterKeys: [][]byte{{}}}); err == nil {
		t.Error("empty key accepted")
	}
}

// TestListenerMayStaySilentPastTheHandshakeTimeout covers a stream whose
// listener answers later than the dial and handshake timeout: the handshake's
// write deadline must not stay armed on the carrier.
func TestListenerMayStaySilentPastTheHandshakeTimeout(t *testing.T) {
	short := func(c *Config) { c.Timeout = 300 * time.Millisecond }
	for _, c := range carriers {
		t.Run(c.name, func(t *testing.T) {
			a := startNode(t, "node-a", short)
			b := startNode(t, "node-b", short)
			lis := b.link.Listen(0x90)
			cc, _ := dial1(t, a.link, c.addr(b.h2c()), 0x90)
			if _, err := cc.Write([]byte("?")); err != nil {
				t.Fatal(err)
			}
			sc := accept1(t, lis)
			buf := make([]byte, 1)
			if _, err := io.ReadFull(sc, buf); err != nil {
				t.Fatal(err)
			}
			time.Sleep(time.Second)
			if _, err := sc.Write([]byte("late")); err != nil {
				t.Fatalf("listener write after a silent second: %v", err)
			}
			got := make([]byte, 4)
			if _, err := io.ReadFull(cc, got); err != nil || string(got) != "late" {
				t.Fatalf("dialer read %q, %v", got, err)
			}
		})
	}
}
