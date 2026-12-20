package peerlink

import (
	"context"
	"io"
	"net/http"
	"time"

	"github.com/coder/websocket"
)

// wsMaxMessage is the largest WebSocket message on either side: writes are cut
// into messages of at most this size and the read limit rejects larger ones.
const wsMaxMessage = 64 << 10

// wsCarrier carries one stream as one WebSocket with binary messages.
type wsCarrier struct {
	c      *websocket.Conn
	ctx    context.Context
	cancel context.CancelFunc
	cur    io.Reader
}

func newWSCarrier(c *websocket.Conn) *wsCarrier {
	c.SetReadLimit(wsMaxMessage)
	ctx, cancel := context.WithCancel(context.Background())
	return &wsCarrier{c: c, ctx: ctx, cancel: cancel}
}

func (w *wsCarrier) read(p []byte) (int, error) {
	for {
		if w.cur == nil {
			typ, r, err := w.c.Reader(w.ctx)
			if err != nil {
				switch websocket.CloseStatus(err) {
				case websocket.StatusNormalClosure, websocket.StatusGoingAway:
					return 0, io.EOF
				}
				return 0, err
			}
			if typ != websocket.MessageBinary {
				w.c.Close(websocket.StatusUnsupportedData, "binary messages only")
				return 0, websocket.CloseError{Code: websocket.StatusUnsupportedData}
			}
			w.cur = r
		}
		n, err := w.cur.Read(p)
		if err == io.EOF {
			w.cur = nil
			if n > 0 {
				return n, nil
			}
			continue
		}
		return n, err
	}
}

func (w *wsCarrier) write(p []byte, dl time.Time) error {
	ctx := w.ctx
	if !dl.IsZero() {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, dl)
		defer cancel()
	}
	return w.c.Write(ctx, websocket.MessageBinary, p)
}

func (w *wsCarrier) close() {
	go func() {
		w.c.Close(websocket.StatusNormalClosure, "")
		w.cancel()
	}()
}

// keepalive pings every interval and closes the stream when a ping is not
// answered within one interval, so a dead link is noticed within two
// intervals. It records the round trip time of the last ping.
func (w *wsCarrier) keepalive(sc *streamConn, interval time.Duration, rtt func(time.Duration), onDead func(error)) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-sc.Done():
			return
		case <-t.C:
		}
		ctx, cancel := context.WithTimeout(w.ctx, interval)
		start := time.Now()
		err := w.c.Ping(ctx)
		cancel()
		if err != nil {
			select {
			case <-sc.Done():
			default:
				onDead(err)
				sc.Close()
			}
			return
		}
		rtt(time.Since(start))
	}
}

func wsHTTPClient() *http.Client {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.ForceAttemptHTTP2 = false
	var p http.Protocols
	p.SetHTTP1(true)
	tr.Protocols = &p
	return &http.Client{Transport: tr}
}
