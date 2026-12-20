package peerlink

import (
	"sync"
	"time"
)

// limiter counts failed handshakes per remote host in a sliding window. A host
// at the limit is refused until its oldest failure leaves the window.
type limiter struct {
	limit  int
	window time.Duration
	mu     sync.Mutex
	hosts  map[string][]time.Time
}

func newLimiter(limit int, window time.Duration) *limiter {
	return &limiter{limit: limit, window: window, hosts: make(map[string][]time.Time)}
}

// prune drops failures older than the window. The caller holds mu.
func (r *limiter) prune(host string, now time.Time) []time.Time {
	ts := r.hosts[host]
	i := 0
	for i < len(ts) && now.Sub(ts[i]) >= r.window {
		i++
	}
	ts = ts[i:]
	if len(ts) == 0 {
		delete(r.hosts, host)
		return nil
	}
	r.hosts[host] = ts
	return ts
}

func (r *limiter) blocked(host string, now time.Time) bool {
	if r.limit <= 0 {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.prune(host, now)) >= r.limit
}

func (r *limiter) fail(host string, now time.Time) {
	if r.limit <= 0 {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.hosts) > 4096 {
		for h := range r.hosts {
			r.prune(h, now)
		}
	}
	ts := r.prune(host, now)
	if len(ts) < r.limit {
		r.hosts[host] = append(ts, now)
	}
}
