package peerlink

import (
	"io"
	"net"
	"os"
	"sync"
	"time"
)

// carrier is the byte transport under one stream. read is called only from
// the pump goroutine of the owning streamConn. close must be idempotent and
// must unblock a pending read.
type carrier interface {
	read(p []byte) (int, error)
	write(p []byte, deadline time.Time) error
	close()
}

// bufSize is the size of the buffers the pump reads into.
const bufSize = 32 << 10

var bufPool = sync.Pool{New: func() any { b := make([]byte, bufSize); return &b }}

type chunk struct {
	buf *[]byte
	b   []byte
}

// streamConn turns a carrier into a net.Conn. A pump goroutine reads from the
// carrier at all times, so control traffic such as WebSocket pongs is handled
// while the application is not reading. The pump hands one chunk at a time to
// the reader and blocks while the application does not read; a peer that stops
// reading therefore stops answering and the keepalive closes the stream.
type streamConn struct {
	c      carrier
	local  net.Addr
	remote net.Addr

	pump   chan chunk
	pumpEr error // set before pump is closed

	readMu sync.Mutex
	cur    chunk
	rd     deadline

	writeMu sync.Mutex
	wdMu    sync.Mutex
	wd      time.Time
	maxW    int

	closed    chan struct{}
	closeOnce sync.Once
	onClose   func()
}

func newStreamConn(c carrier, local, remote net.Addr, maxWrite int, onClose func()) *streamConn {
	s := &streamConn{
		c:       c,
		local:   local,
		remote:  remote,
		pump:    make(chan chunk),
		rd:      makeDeadline(),
		maxW:    maxWrite,
		closed:  make(chan struct{}),
		onClose: onClose,
	}
	go s.runPump()
	return s
}

func (s *streamConn) runPump() {
	for {
		bp := bufPool.Get().(*[]byte)
		n, err := s.c.read(*bp)
		if n > 0 {
			select {
			case s.pump <- chunk{buf: bp, b: (*bp)[:n]}:
			case <-s.closed:
				bufPool.Put(bp)
				s.pumpEr = net.ErrClosed
				close(s.pump)
				return
			}
		} else {
			bufPool.Put(bp)
		}
		if err != nil {
			s.pumpEr = err
			close(s.pump)
			return
		}
	}
}

// Done is closed when the stream is closed.
func (s *streamConn) Done() <-chan struct{} { return s.closed }

func (s *streamConn) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	s.readMu.Lock()
	defer s.readMu.Unlock()
	for len(s.cur.b) == 0 {
		if s.cur.buf != nil {
			bufPool.Put(s.cur.buf)
			s.cur = chunk{}
		}
		if s.rd.expired() {
			return 0, os.ErrDeadlineExceeded
		}
		select {
		case ch, ok := <-s.pump:
			if !ok {
				select {
				case <-s.closed:
					return 0, net.ErrClosed
				default:
				}
				err := s.pumpEr
				s.Close()
				return 0, err
			}
			s.cur = ch
		case <-s.rd.wait():
			return 0, os.ErrDeadlineExceeded
		case <-s.closed:
			return 0, net.ErrClosed
		}
	}
	n := copy(p, s.cur.b)
	s.cur.b = s.cur.b[n:]
	return n, nil
}

func (s *streamConn) Write(p []byte) (int, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	written := 0
	for len(p) > 0 {
		select {
		case <-s.closed:
			return written, net.ErrClosed
		default:
		}
		n := len(p)
		if s.maxW > 0 && n > s.maxW {
			n = s.maxW
		}
		s.wdMu.Lock()
		dl := s.wd
		s.wdMu.Unlock()
		if !dl.IsZero() && !time.Now().Before(dl) {
			return written, os.ErrDeadlineExceeded
		}
		if err := s.c.write(p[:n], dl); err != nil {
			select {
			case <-s.closed:
				err = net.ErrClosed
			default:
			}
			return written, err
		}
		written += n
		p = p[n:]
	}
	return written, nil
}

func (s *streamConn) Close() error {
	s.closeOnce.Do(func() {
		close(s.closed)
		s.c.close()
		if s.onClose != nil {
			s.onClose()
		}
	})
	return nil
}

func (s *streamConn) LocalAddr() net.Addr  { return s.local }
func (s *streamConn) RemoteAddr() net.Addr { return s.remote }

func (s *streamConn) SetDeadline(t time.Time) error {
	s.rd.set(t)
	return s.SetWriteDeadline(t)
}

func (s *streamConn) SetReadDeadline(t time.Time) error {
	s.rd.set(t)
	return nil
}

func (s *streamConn) SetWriteDeadline(t time.Time) error {
	s.wdMu.Lock()
	s.wd = t
	s.wdMu.Unlock()
	return nil
}

// deadline is a resettable read deadline with a channel that closes on expiry.
type deadline struct {
	mu     sync.Mutex
	timer  *time.Timer
	cancel chan struct{}
}

func makeDeadline() deadline { return deadline{cancel: make(chan struct{})} }

func (d *deadline) set(t time.Time) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.timer != nil && !d.timer.Stop() {
		<-d.cancel // wait for the timer callback to finish closing the channel
	}
	d.timer = nil
	closed := isClosed(d.cancel)
	if t.IsZero() {
		if closed {
			d.cancel = make(chan struct{})
		}
		return
	}
	if dur := time.Until(t); dur > 0 {
		if closed {
			d.cancel = make(chan struct{})
		}
		ch := d.cancel
		d.timer = time.AfterFunc(dur, func() { close(ch) })
		return
	}
	if !closed {
		close(d.cancel)
	}
}

func (d *deadline) wait() chan struct{} {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.cancel
}

func (d *deadline) expired() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return isClosed(d.cancel)
}

func isClosed(c chan struct{}) bool {
	select {
	case <-c:
		return true
	default:
		return false
	}
}

type addr string

func (a addr) Network() string { return "peerlink" }
func (a addr) String() string  { return string(a) }

var _ io.ReadWriteCloser = (*streamConn)(nil)
