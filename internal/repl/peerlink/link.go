// Package peerlink is the authenticated stream layer between sqlraft nodes.
//
// A stream is one h2c POST or one WebSocket. Inside it run TLS 1.3 with
// X25519MLKEM768 on ephemeral self-signed certificates, an HMAC handshake
// bound to the TLS exporter, and a one-byte channel tag. Everything above the
// carrier is identical for both carriers.
package peerlink

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
)

// Channel tags, the first byte after the handshake.
const (
	ChanRaft    byte = 1 // raft transport
	ChanCluster byte = 2 // join, probe-with-stats, forwarded proposals, autopilot stats
	ChanDriver  byte = 3 // driver write transactions
	ChanPG      byte = 4 // PostgreSQL sessions that followers forward to the leader (pqlite mode)
	ChanStream  byte = 5 // a replica's stream of the primary's changes (pqlite mode without Raft)
	// 0x80..0xFF: application channels (Link.Listen / Link.Dial / DialClient).
)

// FirstAppChannel is the lowest channel tag usable by client keys.
const FirstAppChannel byte = 0x80

// Package variables that tests shorten. They are read when a Link is created.
var (
	// KeepaliveInterval is the interval of the keepalive on both carriers. A
	// dead link is noticed within two intervals.
	KeepaliveInterval = 15 * time.Second
	// FailureLimit is the number of failed handshakes from one remote host
	// within FailureWindow after which further streams from it are refused.
	FailureLimit = 10
	// FailureWindow is the sliding window of the failed handshake limit.
	FailureWindow = time.Minute
)

const defaultTimeout = 10 * time.Second

// Identity describes the authenticated remote side of a stream.
type Identity struct {
	NodeID    string // hex of 16 random bytes
	Nonce     string // random per process
	ClusterID string // "" on a new node
	Client    bool   // peer authenticated with a client key: only channels >= 0x80
}

// Config configures a Link.
type Config struct {
	NodeID      string
	Nonce       string
	ClusterID   func() string // current cluster id, "" if none; called per handshake
	ClusterKeys [][]byte      // first signs, all accepted
	ClientKeys  [][]byte
	Timeout     time.Duration // dial and handshake timeout
	Logger      *slog.Logger
	// OnAuthFailure is called for every failed handshake with the remote
	// host (without port); nil is allowed.
	OnAuthFailure func(remoteHost string)
	// OnDuplicate is called on the listener side when a cluster member
	// authenticates with this link's own NodeID and another Nonce: a second
	// process that shares this node's identity. nil is allowed.
	OnDuplicate func(remoteHost string, remote Identity)
}

// Stats holds plain counters. Maps are keyed by carrier name.
type Stats struct {
	AuthFailures uint64                   // failed handshakes, both roles
	RateLimited  uint64                   // streams refused by the failure limit
	Dials        map[string]uint64        // outbound stream attempts
	OpenStreams  int64                    // streams currently open, both roles
	LastRTT      map[string]time.Duration // WebSocket: last ping; h2c: last request to response headers
}

type counters struct {
	authFailures atomic.Uint64
	rateLimited  atomic.Uint64
	dials        [3]atomic.Uint64
	rtt          [3]atomic.Int64
	open         atomic.Int64
}

func carrierIndex(c string) int {
	switch c {
	case CarrierH2C:
		return 0
	case CarrierWS:
		return 1
	}
	return 2
}

var carrierNames = [3]string{CarrierH2C, CarrierWS, CarrierWSS}

// Link is one node's peer link: a listener side and a dialer side.
type Link struct {
	cfg      Config
	log      *slog.Logger
	timeout  time.Duration
	interval time.Duration
	srvTLS   *tls.Config
	st       counters
	lim      *limiter
	d        *dialer

	mu        sync.Mutex
	closed    bool
	listeners map[byte]*chanListener
	streams   map[*streamConn]struct{}
	srv       *http.Server
}

// New creates a Link. It does not listen; mount Handler or call Serve.
func New(cfg Config) (*Link, error) {
	if cfg.NodeID == "" {
		return nil, errors.New("peerlink: NodeID is required")
	}
	if len(cfg.ClusterKeys) == 0 && len(cfg.ClientKeys) == 0 {
		return nil, errors.New("peerlink: at least one cluster key or client key is required")
	}
	for _, k := range append(append([][]byte{}, cfg.ClusterKeys...), cfg.ClientKeys...) {
		if len(k) == 0 {
			return nil, errors.New("peerlink: empty key")
		}
	}
	if cfg.Nonce == "" {
		var b [16]byte
		if _, err := rand.Read(b[:]); err != nil {
			return nil, err
		}
		cfg.Nonce = hex.EncodeToString(b[:])
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = defaultTimeout
	}
	if cfg.ClusterID == nil {
		cfg.ClusterID = func() string { return "" }
	}
	log := cfg.Logger
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	cert, err := newCertificate()
	if err != nil {
		return nil, err
	}
	l := &Link{
		cfg:       cfg,
		log:       log,
		timeout:   cfg.Timeout,
		interval:  KeepaliveInterval,
		srvTLS:    serverTLS(cert),
		lim:       newLimiter(FailureLimit, FailureWindow),
		listeners: make(map[byte]*chanListener),
		streams:   make(map[*streamConn]struct{}),
	}
	l.d = &dialer{
		tr:        newH2CTransport(l.interval, cfg.Timeout),
		ws:        wsHTTPClient(),
		interval:  l.interval,
		timeout:   cfg.Timeout,
		st:        &l.st,
		log:       log,
		newStream: l.newStream,
		onAuth:    l.authFailed,
	}
	return l, nil
}

// newStream registers a stream so Close can reach it and Stats can count it.
func (l *Link) newStream(c carrier, local, remote string, maxW int) *streamConn {
	l.st.open.Add(1)
	var sc *streamConn
	sc = newStreamConn(c, addr(local), addr(remote), maxW, func() {
		l.mu.Lock()
		delete(l.streams, sc)
		l.mu.Unlock()
		l.st.open.Add(-1)
	})
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		sc.Close()
		return sc
	}
	l.streams[sc] = struct{}{}
	l.mu.Unlock()
	return sc
}

func (l *Link) authFailed(host string) {
	l.st.authFailures.Add(1)
	if l.cfg.OnAuthFailure != nil {
		l.cfg.OnAuthFailure(host)
	}
}

// Stats returns a snapshot of the counters.
func (l *Link) Stats() Stats {
	s := Stats{
		AuthFailures: l.st.authFailures.Load(),
		RateLimited:  l.st.rateLimited.Load(),
		OpenStreams:  l.st.open.Load(),
		Dials:        make(map[string]uint64, 3),
		LastRTT:      make(map[string]time.Duration, 3),
	}
	for i, n := range carrierNames {
		s.Dials[n] = l.st.dials[i].Load()
		s.LastRTT[n] = time.Duration(l.st.rtt[i].Load())
	}
	return s
}

// Close stops the server started by Serve, closes every listener and stream.
func (l *Link) Close() error {
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		return nil
	}
	l.closed = true
	srv := l.srv
	lis := make([]*chanListener, 0, len(l.listeners))
	for _, cl := range l.listeners {
		lis = append(lis, cl)
	}
	streams := make([]*streamConn, 0, len(l.streams))
	for s := range l.streams {
		streams = append(streams, s)
	}
	l.mu.Unlock()
	for _, cl := range lis {
		cl.Close()
	}
	for _, s := range streams {
		s.Close()
	}
	l.d.tr.CloseIdleConnections()
	l.d.ws.CloseIdleConnections()
	if srv != nil {
		return srv.Close()
	}
	return nil
}

func (l *Link) isClosed() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.closed
}

// Dial opens a stream to addr, runs the inner TLS and the handshake, writes
// the channel tag and returns the stream with the peer's identity.
func (l *Link) Dial(ctx context.Context, addr string, c byte) (net.Conn, Identity, error) {
	if len(l.cfg.ClusterKeys) == 0 {
		return nil, Identity{}, errors.New("peerlink: no cluster key configured")
	}
	if l.isClosed() {
		return nil, Identity{}, net.ErrClosed
	}
	ctx, cancel := context.WithTimeout(ctx, l.timeout)
	defer cancel()
	tc, sc, in, err := l.dialHandshake(ctx, addr)
	if err != nil {
		return nil, Identity{}, err
	}
	if err := writeTag(tc, sc, c, l.timeout); err != nil {
		sc.Close()
		return nil, Identity{}, err
	}
	id := identityFromHello(in)
	return &peerConn{Conn: tc, id: id, sc: sc}, id, nil
}

// Probe runs only the handshake and returns who answered. The stream is closed
// before it returns.
func (l *Link) Probe(ctx context.Context, addr string) (Identity, error) {
	if len(l.cfg.ClusterKeys) == 0 {
		return Identity{}, errors.New("peerlink: no cluster key configured")
	}
	if l.isClosed() {
		return Identity{}, net.ErrClosed
	}
	ctx, cancel := context.WithTimeout(ctx, l.timeout)
	defer cancel()
	tc, sc, in, err := l.dialHandshake(ctx, addr)
	if err != nil {
		return Identity{}, err
	}
	tc.Close()
	sc.Close()
	return identityFromHello(in), nil
}

func (l *Link) dialHandshake(ctx context.Context, address string) (*tls.Conn, *streamConn, *hello, error) {
	a, err := ParseAddr(address)
	if err != nil {
		return nil, nil, nil, err
	}
	info := authInfo{NodeID: l.cfg.NodeID, Nonce: l.cfg.Nonce, ClusterID: l.cfg.ClusterID()}
	return l.d.dialAndShake(ctx, a, kindPeer, l.cfg.ClusterKeys[0], l.cfg.ClusterKeys, info)
}

// DialClient is for processes that are not cluster members. It authenticates
// with a client key and may only open application channels.
func DialClient(ctx context.Context, address string, clientKey []byte, c byte) (net.Conn, error) {
	if len(clientKey) == 0 {
		return nil, errors.New("peerlink: empty client key")
	}
	a, err := ParseAddr(address)
	if err != nil {
		return nil, err
	}
	d := sharedClientDialer()
	ctx, cancel := context.WithTimeout(ctx, d.timeout)
	defer cancel()
	tc, sc, _, err := d.dialAndShake(ctx, a, kindClient, clientKey, [][]byte{clientKey}, authInfo{})
	if err != nil {
		return nil, err
	}
	if err := writeTag(tc, sc, c, d.timeout); err != nil {
		sc.Close()
		return nil, err
	}
	return &peerConn{Conn: tc, id: Identity{}, sc: sc}, nil
}

func writeTag(tc *tls.Conn, sc *streamConn, c byte, timeout time.Duration) error {
	sc.SetWriteDeadline(time.Now().Add(timeout))
	_, err := tc.Write([]byte{c})
	sc.SetWriteDeadline(time.Time{})
	return err
}

// peerConn is a stream after the handshake and the channel tag.
type peerConn struct {
	*tls.Conn
	id Identity
	sc *streamConn
}

func (p *peerConn) Close() error {
	err := p.Conn.Close()
	p.sc.Close()
	return err
}

// Identity returns the authenticated identity of the remote side.
func (p *peerConn) Identity() Identity { return p.id }

// IdentityOf returns the identity of the remote side of a stream returned by
// Dial or by a Listen listener.
func IdentityOf(c net.Conn) (Identity, bool) {
	if p, ok := c.(interface{ Identity() Identity }); ok {
		return p.Identity(), true
	}
	return Identity{}, false
}

// dialer is the client half shared by Link and DialClient.
type dialer struct {
	tr        *http.Transport
	ws        *http.Client
	interval  time.Duration
	timeout   time.Duration
	st        *counters
	log       *slog.Logger
	newStream func(c carrier, local, remote string, maxW int) *streamConn
	onAuth    func(host string)
}

var (
	clientDialerOnce sync.Once
	clientDialer     *dialer
)

func sharedClientDialer() *dialer {
	clientDialerOnce.Do(func() {
		clientDialer = &dialer{
			tr:       newH2CTransport(KeepaliveInterval, defaultTimeout),
			ws:       wsHTTPClient(),
			interval: KeepaliveInterval,
			timeout:  defaultTimeout,
			st:       new(counters),
			log:      slog.New(slog.DiscardHandler),
			newStream: func(c carrier, local, remote string, maxW int) *streamConn {
				return newStreamConn(c, addr(local), addr(remote), maxW, nil)
			},
		}
	})
	return clientDialer
}

// open creates the carrier stream for a. The returned error for a refused
// rate-limited stream mentions the status.
func (d *dialer) open(ctx context.Context, a Addr) (*streamConn, error) {
	d.st.dials[carrierIndex(a.Carrier)].Add(1)
	u, err := url.Parse(a.URL)
	if err != nil {
		return nil, err
	}
	host := u.Host
	switch a.Carrier {
	case CarrierH2C:
		h, rtt, err := openH2C(ctx, d.tr, a.URL)
		if err != nil {
			return nil, err
		}
		d.st.rtt[0].Store(int64(rtt))
		return d.newStream(h, "h2c", host, h2cMaxWrite), nil
	default:
		c, resp, err := websocket.Dial(ctx, a.URL, &websocket.DialOptions{
			HTTPClient:      d.ws,
			CompressionMode: websocket.CompressionDisabled,
		})
		if err != nil {
			if resp != nil {
				return nil, fmt.Errorf("peerlink: websocket dial %s: %w (HTTP %d)", a.Raw, err, resp.StatusCode)
			}
			return nil, err
		}
		w := newWSCarrier(c)
		sc := d.newStream(w, a.Carrier, host, wsMaxMessage)
		idx := carrierIndex(a.Carrier)
		go w.keepalive(sc, d.interval, func(r time.Duration) { d.st.rtt[idx].Store(int64(r)) },
			func(err error) { d.log.Warn("peerlink keepalive failed", "remote", host, "err", err) })
		return sc, nil
	}
}

// dialAndShake opens a stream and runs the TLS and handshake as the dialer.
func (d *dialer) dialAndShake(ctx context.Context, a Addr, kind byte, key []byte, accept [][]byte, info authInfo) (*tls.Conn, *streamConn, *hello, error) {
	sc, err := d.open(ctx, a)
	if err != nil {
		return nil, nil, nil, err
	}
	stop := context.AfterFunc(ctx, func() { sc.Close() })
	if dl, ok := ctx.Deadline(); ok {
		sc.SetDeadline(dl)
	}
	tc := tls.Client(sc, clientTLS())
	var in *hello
	err = tc.HandshakeContext(ctx)
	if err == nil {
		in, err = handshakeDialer(tc, key, kind, info, accept)
	}
	if !stop() {
		sc.Close()
		return nil, nil, nil, fmt.Errorf("peerlink: handshake with %s: %w", a.Raw, context.Cause(ctx))
	}
	if err != nil {
		sc.Close()
		var ae *errAuth
		if errors.As(err, &ae) && d.onAuth != nil {
			d.onAuth(hostOf(sc.remote.String()))
		}
		return nil, nil, nil, fmt.Errorf("peerlink: handshake with %s: %w", a.Raw, err)
	}
	sc.SetDeadline(time.Time{})
	return tc, sc, in, nil
}

// Handler serves GET (WebSocket upgrade) and POST (h2c stream) on /raft/v1.
func (l *Link) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc(DefaultPath, l.serveHTTP)
	return mux
}

// Serve runs an http.Server with HTTP/1.1 and unencrypted HTTP/2 on ln until
// Close. It returns nil after Close.
func (l *Link) Serve(ln net.Listener) error {
	var p http.Protocols
	p.SetHTTP1(true)
	p.SetUnencryptedHTTP2(true)
	srv := &http.Server{
		Handler:           l.Handler(),
		Protocols:         &p,
		HTTP2:             &http.HTTP2Config{SendPingTimeout: l.interval, PingTimeout: l.interval},
		ReadHeaderTimeout: l.timeout,
		ErrorLog:          slog.NewLogLogger(l.log.Handler(), slog.LevelDebug),
	}
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		return net.ErrClosed
	}
	l.srv = srv
	l.mu.Unlock()
	err := srv.Serve(ln)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

func (l *Link) serveHTTP(w http.ResponseWriter, r *http.Request) {
	host := hostOf(r.RemoteAddr)
	if l.isClosed() {
		http.Error(w, "closing", http.StatusServiceUnavailable)
		return
	}
	if l.lim.blocked(host, time.Now()) {
		l.st.rateLimited.Add(1)
		http.Error(w, "too many failed handshakes", http.StatusTooManyRequests)
		return
	}
	switch {
	case r.Method == http.MethodGet && strings.EqualFold(r.Header.Get("Upgrade"), "websocket"):
		c, err := websocket.Accept(w, r, &websocket.AcceptOptions{CompressionMode: websocket.CompressionDisabled})
		if err != nil {
			return
		}
		wc := newWSCarrier(c)
		sc := l.newStream(wc, "ws-listener", r.RemoteAddr, wsMaxMessage)
		go wc.keepalive(sc, l.interval, func(d time.Duration) { l.st.rtt[1].Store(int64(d)) },
			func(err error) { l.log.Warn("peerlink keepalive failed", "remote", r.RemoteAddr, "err", err) })
		l.serveStream(sc, host)
	case r.Method == http.MethodPost:
		if r.ProtoMajor < 2 {
			http.Error(w, "h2c required", http.StatusHTTPVersionNotSupported)
			return
		}
		hs, err := newH2CServer(w, r)
		if err != nil {
			return
		}
		sc := l.newStream(hs, "h2c-listener", r.RemoteAddr, h2cMaxWrite)
		l.serveStream(sc, host)
		hs.wait()
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

// serveStream runs the listener side on sc and returns when sc is closed.
func (l *Link) serveStream(sc *streamConn, host string) {
	defer sc.Close()
	ctx, cancel := context.WithTimeout(context.Background(), l.timeout)
	defer cancel()
	sc.SetDeadline(time.Now().Add(l.timeout))
	tc := tls.Server(sc, l.srvTLS)
	err := tc.HandshakeContext(ctx)
	var in *hello
	if err == nil {
		info := authInfo{NodeID: l.cfg.NodeID, Nonce: l.cfg.Nonce, ClusterID: l.cfg.ClusterID()}
		in, err = handshakeListener(tc, l.cfg.ClusterKeys, l.cfg.ClientKeys, info)
	}
	if err != nil {
		var ae *errAuth
		switch {
		case errors.As(err, &ae):
			l.log.Warn("peerlink handshake rejected", "remote", host, "reason", ae.reason)
			l.lim.fail(host, time.Now())
			l.authFailed(host)
		case benign(err):
		default:
			l.log.Debug("peerlink tls handshake failed", "remote", host, "err", err)
			l.lim.fail(host, time.Now())
		}
		return
	}
	id := identityFromHello(in)
	if !id.Client && l.cfg.OnDuplicate != nil && id.NodeID == l.cfg.NodeID && id.Nonce != l.cfg.Nonce {
		l.cfg.OnDuplicate(host, id)
	}
	var tag [1]byte
	if _, err := io.ReadFull(tc, tag[:]); err != nil {
		return // a probe closes without a tag
	}
	sc.SetDeadline(time.Time{})
	if id.Client && tag[0] < FirstAppChannel {
		l.log.Warn("peerlink client key refused on internal channel", "remote", host, "channel", tag[0])
		return
	}
	cl := l.listener(tag[0])
	if cl == nil {
		l.log.Debug("peerlink stream on channel without listener", "channel", tag[0])
		return
	}
	pc := &peerConn{Conn: tc, id: id, sc: sc}
	select {
	case cl.q <- pc:
	case <-cl.done:
		return
	case <-sc.Done():
		return
	}
	<-sc.Done()
}

func benign(err error) bool {
	return errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, net.ErrClosed) ||
		errors.Is(err, os.ErrDeadlineExceeded) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

func (l *Link) listener(c byte) *chanListener {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.listeners[c]
}

// Listen returns a listener for inbound streams whose channel tag is c. A
// second Listen on the same tag closes the first listener.
func (l *Link) Listen(c byte) net.Listener {
	cl := &chanListener{l: l, c: c, q: make(chan net.Conn, 16), done: make(chan struct{})}
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		cl.Close()
		return cl
	}
	old := l.listeners[c]
	l.listeners[c] = cl
	l.mu.Unlock()
	if old != nil {
		old.Close()
	}
	return cl
}

type chanListener struct {
	l    *Link
	c    byte
	q    chan net.Conn
	done chan struct{}
	once sync.Once
}

func (cl *chanListener) Accept() (net.Conn, error) {
	select {
	case <-cl.done:
		return nil, net.ErrClosed
	default:
	}
	select {
	case c := <-cl.q:
		return c, nil
	case <-cl.done:
		return nil, net.ErrClosed
	}
}

func (cl *chanListener) Close() error {
	cl.once.Do(func() {
		close(cl.done)
		cl.l.mu.Lock()
		if cl.l.listeners[cl.c] == cl {
			delete(cl.l.listeners, cl.c)
		}
		cl.l.mu.Unlock()
		for {
			select {
			case c := <-cl.q:
				c.Close()
			default:
				return
			}
		}
	})
	return nil
}

func (cl *chanListener) Addr() net.Addr { return addr(fmt.Sprintf("channel-%d", cl.c)) }

func statusError(code int) error {
	if code == http.StatusTooManyRequests {
		return errors.New("peerlink: peer refused the stream: too many failed handshakes from this host (HTTP 429)")
	}
	return fmt.Errorf("peerlink: peer answered HTTP %d", code)
}
