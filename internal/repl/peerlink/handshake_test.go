package peerlink

import (
	"crypto/tls"
	"errors"
	"net"
	"sync"
	"testing"
)

// tlsPair runs the inner TLS over a loopback TCP connection and returns the
// dialer side and the listener side.
func tlsPair(t *testing.T) (cli, srv *tls.Conn) {
	t.Helper()
	cert, err := newCertificate()
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	type res struct {
		c   *tls.Conn
		err error
	}
	ch := make(chan res, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			ch <- res{nil, err}
			return
		}
		s := tls.Server(c, serverTLS(cert))
		ch <- res{s, s.Handshake()}
	}()
	raw, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	cli = tls.Client(raw, clientTLS())
	if err := cli.Handshake(); err != nil {
		t.Fatal(err)
	}
	r := <-ch
	if r.err != nil {
		t.Fatal(r.err)
	}
	t.Cleanup(func() { cli.Close(); r.c.Close() })
	return cli, r.c
}

var testInfo = authInfo{NodeID: "n1", Nonce: "nonce1", ClusterID: "c1"}

// runPair runs a dialer function and the listener handshake against each other.
func runPair(t *testing.T, dialer func(c *tls.Conn) error, peerKeys, clientKeys [][]byte) (dialErr, listenErr error, in *hello) {
	t.Helper()
	cli, srv := tlsPair(t)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		dialErr = dialer(cli)
		if dialErr != nil {
			cli.Close()
		}
	}()
	in, listenErr = handshakeListener(srv, peerKeys, clientKeys, authInfo{NodeID: "n2", Nonce: "nonce2", ClusterID: "c1"})
	if listenErr != nil {
		srv.Close()
	}
	wg.Wait()
	return
}

func isAuth(err error) bool {
	var ae *errAuth
	return errors.As(err, &ae)
}

func TestInnerTLSParameters(t *testing.T) {
	cli, srv := tlsPair(t)
	for _, c := range []*tls.Conn{cli, srv} {
		cs := c.ConnectionState()
		if cs.Version != tls.VersionTLS13 {
			t.Errorf("TLS version %#x", cs.Version)
		}
		if cs.CurveID != tls.X25519MLKEM768 {
			t.Errorf("curve %v, want X25519MLKEM768", cs.CurveID)
		}
	}
	// Both sides derive the same exporter value; sessions differ.
	exp := func(c *tls.Conn) []byte {
		cs := c.ConnectionState()
		b, err := cs.ExportKeyingMaterial(labelPeer, nil, 32)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	cli2, _ := tlsPair(t)
	e1, e2, e3 := exp(cli), exp(srv), exp(cli2)
	if string(e1) != string(e2) || string(e1) == string(e3) {
		t.Error("exporter values do not identify the session")
	}
}

func TestHandshakeValidMAC(t *testing.T) {
	d, l, in := runPair(t, func(c *tls.Conn) error {
		out, err := handshakeDialer(c, keyA, kindPeer, testInfo, [][]byte{keyA})
		if err == nil && (out.NodeID != "n2" || out.Nonce != "nonce2" || out.ClusterID != "c1") {
			err = errors.New("wrong listener identity")
		}
		return err
	}, [][]byte{keyA}, nil)
	if d != nil || l != nil {
		t.Fatalf("dialer %v, listener %v", d, l)
	}
	if in.NodeID != "n1" || in.Nonce != "nonce1" || in.ClusterID != "c1" || in.Kind != kindPeer {
		t.Fatalf("listener saw %+v", in)
	}
}

func TestHandshakeWrongDialerKey(t *testing.T) {
	// Dialer signs with a key the listener does not hold.
	d, l, _ := runPair(t, func(c *tls.Conn) error {
		_, err := handshakeDialer(c, keyB, kindPeer, testInfo, [][]byte{keyB})
		return err
	}, [][]byte{keyA}, nil)
	if !isAuth(l) || d == nil {
		t.Fatalf("listener %v, dialer %v", l, d)
	}
}

// fakeListener answers a dialer hello with a reply built by reply.
func TestDialerVerifiesListenerMAC(t *testing.T) {
	tests := []struct {
		name  string
		tweak func(h *hello)
		role  byte
		key   []byte
	}{
		{name: "tampered node id", tweak: func(h *hello) { h.NodeID = "other" }, role: rolListener, key: keyA},
		{name: "tampered cluster id", tweak: func(h *hello) { h.ClusterID = "other" }, role: rolListener, key: keyA},
		{name: "swapped role", role: rolDialer, key: keyA},
		{name: "wrong key same id", tweak: func(h *hello) { h.KeyID = keyID(keyA) }, role: rolListener, key: keyB},
		{name: "unknown key id", role: rolListener, key: keyB},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cli, srv := tlsPair(t)
			errc := make(chan error, 1)
			go func() {
				_, err := handshakeDialer(cli, keyA, kindPeer, testInfo, [][]byte{keyA})
				errc <- err
			}()
			if _, err := readHello(srv); err != nil {
				t.Fatal(err)
			}
			h, err := buildHello(tc.key, kindPeer, tc.role, srv.ConnectionState(), authInfo{NodeID: "n2", Nonce: "nonce2"})
			if err != nil {
				t.Fatal(err)
			}
			if tc.tweak != nil {
				tc.tweak(h)
			}
			b, _ := h.marshal()
			srv.Write(b)
			if err := <-errc; !isAuth(err) {
				t.Fatalf("dialer error = %v, want an authentication failure", err)
			}
		})
	}
}

func TestListenerRejectsTamperedAndSwapped(t *testing.T) {
	tests := []struct {
		name  string
		build func(c *tls.Conn) *hello
	}{
		{"tampered nonce", func(c *tls.Conn) *hello {
			h, _ := buildHello(keyA, kindPeer, rolDialer, c.ConnectionState(), testInfo)
			h.Nonce = "forged"
			return h
		}},
		{"swapped role", func(c *tls.Conn) *hello {
			h, _ := buildHello(keyA, kindPeer, rolListener, c.ConnectionState(), testInfo)
			return h
		}},
		{"peer mac under client kind", func(c *tls.Conn) *hello {
			h, _ := buildHello(keyA, kindPeer, rolDialer, c.ConnectionState(), testInfo)
			h.Kind = kindClient
			return h
		}},
		{"unknown kind", func(c *tls.Conn) *hello {
			h, _ := buildHello(keyA, kindPeer, rolDialer, c.ConnectionState(), testInfo)
			h.Kind = 'X'
			return h
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			d, l, _ := runPair(t, func(c *tls.Conn) error {
				b, err := tc.build(c).marshal()
				if err != nil {
					return err
				}
				if _, err := c.Write(b); err != nil {
					return err
				}
				_, err = readHello(c)
				return err
			}, [][]byte{keyA}, [][]byte{keyA})
			if !isAuth(l) {
				t.Fatalf("listener error = %v, want an authentication failure", l)
			}
			if d == nil {
				t.Fatal("dialer completed")
			}
		})
	}
}

func TestClientHandshake(t *testing.T) {
	d, l, in := runPair(t, func(c *tls.Conn) error {
		out, err := handshakeDialer(c, keyC, kindClient, testInfo, [][]byte{keyC})
		if err == nil && out.Kind != kindClient {
			err = errors.New("listener answered in peer mode")
		}
		return err
	}, [][]byte{keyA}, [][]byte{keyC})
	if d != nil || l != nil {
		t.Fatalf("dialer %v, listener %v", d, l)
	}
	if in.Kind != kindClient || in.NodeID != "" || in.Nonce != "" {
		t.Fatalf("client sent %+v, want no node id", in)
	}
	if id := identityFromHello(in); !id.Client {
		t.Fatal("identity not marked as client")
	}
}

// TestRelayAttack puts a middle-man between a dialer and a listener. It
// terminates both TLS sessions and forwards the handshake message. The
// listener must reject it: the MAC was computed over the exporter of the
// dialer's session, not of the listener's.
func TestRelayAttack(t *testing.T) {
	cliConn, mitmFront := tlsPair(t) // dialer <-> middle-man
	mitmBack, srv := tlsPair(t)      // middle-man <-> listener

	dialErr := make(chan error, 1)
	go func() {
		_, err := handshakeDialer(cliConn, keyA, kindPeer, testInfo, [][]byte{keyA})
		dialErr <- err
	}()
	listenErr := make(chan error, 1)
	go func() {
		_, err := handshakeListener(srv, [][]byte{keyA}, nil, authInfo{NodeID: "n2", Nonce: "nonce2"})
		if err != nil {
			srv.Close()
		}
		listenErr <- err
	}()

	// The middle-man copies the dialer's hello into the back session and the
	// reply into the front session.
	h, err := readHello(mitmFront)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := h.marshal()
	if _, err := mitmBack.Write(b); err != nil {
		t.Fatal(err)
	}
	if reply, err := readHello(mitmBack); err == nil {
		rb, _ := reply.marshal()
		mitmFront.Write(rb)
	} else {
		mitmFront.Close()
	}

	if err := <-listenErr; !isAuth(err) {
		t.Fatalf("listener accepted a relayed handshake: %v", err)
	}
	if err := <-dialErr; err == nil {
		t.Fatal("dialer completed through the relay")
	}
}

func TestRelayedReplyRejectedByDialer(t *testing.T) {
	// A real listener answers the middle-man. The reply, forwarded into the
	// dialer's session, carries the exporter of the other session.
	cliConn, mitmFront := tlsPair(t)
	mitmBack, srv := tlsPair(t)
	dialErr := make(chan error, 1)
	go func() {
		_, err := handshakeDialer(cliConn, keyA, kindPeer, testInfo, [][]byte{keyA})
		dialErr <- err
	}()
	go handshakeListener(srv, [][]byte{keyA}, nil, authInfo{NodeID: "n2", Nonce: "nonce2"})

	// The middle-man is itself a valid dialer towards the listener.
	go func() {
		out, _ := buildHello(keyA, kindPeer, rolDialer, mitmBack.ConnectionState(), testInfo)
		b, _ := out.marshal()
		mitmBack.Write(b)
	}()
	reply, err := readHello(mitmBack)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := readHello(mitmFront); err != nil {
		t.Fatal(err)
	}
	rb, _ := reply.marshal()
	mitmFront.Write(rb)
	if err := <-dialErr; !isAuth(err) {
		t.Fatalf("dialer error = %v, want an authentication failure", err)
	}
}

func TestKeyIDs(t *testing.T) {
	if keyID(keyA) == keyID(keyB) {
		t.Fatal("distinct keys share an identifier")
	}
	if keyID(keyA) != keyID(append([]byte(nil), keyA...)) {
		t.Fatal("identifier is not deterministic")
	}
	if findKey([][]byte{keyA, keyB}, keyID(keyB)) == nil || findKey([][]byte{keyA}, keyID(keyB)) != nil {
		t.Fatal("findKey")
	}
}

func TestHelloRoundTripAndLimits(t *testing.T) {
	h := &hello{Kind: kindPeer, KeyID: keyID(keyA), NodeID: "a", Nonce: "b", ClusterID: "c", MAC: make([]byte, 32)}
	b, err := h.marshal()
	if err != nil {
		t.Fatal(err)
	}
	got, err := readHello(bytesReader(b))
	if err != nil || got.NodeID != "a" || got.Nonce != "b" || got.ClusterID != "c" {
		t.Fatalf("round trip = %+v, %v", got, err)
	}
	h.NodeID = string(make([]byte, 256))
	if _, err := h.marshal(); err == nil {
		t.Fatal("overlong field accepted")
	}
	if _, err := readHello(bytesReader([]byte{0xff, 0xff})); !isAuth(err) {
		t.Fatalf("oversize frame error = %v", err)
	}
	if _, err := readHello(bytesReader(b[:10])); err == nil {
		t.Fatal("truncated hello accepted")
	}
}
