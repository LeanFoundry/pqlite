package peerlink

import (
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"sync"
	"time"
)

// h2cMaxWrite bounds one write to the carrier. Each write becomes one or more
// HTTP/2 DATA frames and is flushed.
const h2cMaxWrite = 32 << 10

// newH2CTransport returns an HTTP/2 transport for prior-knowledge cleartext
// connections. Streams to one host:port share one TCP connection.
func newH2CTransport(interval time.Duration, dialTimeout time.Duration) *http.Transport {
	var p http.Protocols
	p.SetUnencryptedHTTP2(true)
	return &http.Transport{
		Protocols: &p,
		HTTP2: &http.HTTP2Config{
			SendPingTimeout: interval,
			PingTimeout:     interval,
		},
		DialContext: (&net.Dialer{Timeout: dialTimeout, KeepAlive: 15 * time.Second}).DialContext,
		// Proxy is deliberately nil: private h2c links do not go through proxies.
		IdleConnTimeout: 0,
	}
}

// h2cClient is the dialer side of an h2c stream: the request body carries the
// outbound direction and the response body the inbound direction.
type h2cClient struct {
	pw     *io.PipeWriter
	body   io.ReadCloser
	cancel context.CancelFunc
}

// openH2C posts to a.URL and waits for the response headers. The returned
// duration is the time from sending the request to receiving the headers.
func openH2C(ctx context.Context, tr *http.Transport, rawURL string) (*h2cClient, time.Duration, error) {
	pr, pw := io.Pipe()
	sctx, cancel := context.WithCancel(context.Background())
	req, err := http.NewRequestWithContext(sctx, http.MethodPost, rawURL, pr)
	if err != nil {
		cancel()
		return nil, 0, err
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	stop := context.AfterFunc(ctx, cancel)
	start := time.Now()
	resp, err := tr.RoundTrip(req)
	rtt := time.Since(start)
	if !stop() || err != nil {
		cancel()
		pw.Close()
		if err == nil {
			resp.Body.Close()
			err = ctx.Err()
		} else if ctx.Err() != nil {
			err = ctx.Err()
		}
		return nil, 0, err
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		cancel()
		pw.Close()
		return nil, 0, statusError(resp.StatusCode)
	}
	return &h2cClient{pw: pw, body: resp.Body, cancel: cancel}, rtt, nil
}

func (h *h2cClient) read(p []byte) (int, error) { return h.body.Read(p) }

func (h *h2cClient) write(p []byte, dl time.Time) error {
	if !dl.IsZero() {
		t := time.AfterFunc(time.Until(dl), func() { h.pw.CloseWithError(os.ErrDeadlineExceeded) })
		defer t.Stop()
	}
	_, err := h.pw.Write(p)
	return err
}

func (h *h2cClient) close() {
	h.pw.Close()
	h.body.Close()
	h.cancel()
}

// h2cServer is the listener side of an h2c stream, inside an http.Handler.
type h2cServer struct {
	w    http.ResponseWriter
	rc   *http.ResponseController
	body io.ReadCloser
	mu   sync.Mutex
	done chan struct{}
	once sync.Once
}

func newH2CServer(w http.ResponseWriter, r *http.Request) (*h2cServer, error) {
	rc := http.NewResponseController(w)
	w.Header().Set("Content-Type", "application/octet-stream")
	w.WriteHeader(http.StatusOK)
	if err := rc.Flush(); err != nil {
		return nil, err
	}
	return &h2cServer{w: w, rc: rc, body: r.Body, done: make(chan struct{})}, nil
}

func (h *h2cServer) read(p []byte) (int, error) { return h.body.Read(p) }

func (h *h2cServer) write(p []byte, dl time.Time) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	select {
	case <-h.done:
		return net.ErrClosed
	default:
	}
	// The deadline bounds this write only. Left armed, the HTTP/2 server
	// resets the stream when it passes, even with no write in flight, so a
	// listener silent past the handshake deadline would lose its stream.
	_ = h.rc.SetWriteDeadline(dl)
	if !dl.IsZero() {
		defer func() { _ = h.rc.SetWriteDeadline(time.Time{}) }()
	}
	if _, err := h.w.Write(p); err != nil {
		return err
	}
	return h.rc.Flush()
}

func (h *h2cServer) close() { h.once.Do(func() { close(h.done) }) }

// wait blocks until the stream is closed and no write is in flight, after
// which the handler may return.
func (h *h2cServer) wait() {
	<-h.done
	_ = h.rc.SetWriteDeadline(time.Now())
	h.mu.Lock()
	h.mu.Unlock()
}
