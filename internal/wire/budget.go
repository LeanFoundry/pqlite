package wire

import (
	"sync"
	"time"
)

// budget is the process-wide inbound message budget of plan section 4: a
// message over smallMessage reserves its length before its body is read.
type budget struct {
	mu      sync.Mutex
	free    int64
	changed chan struct{} // closed and replaced on every release
}

func newBudget(total int64) *budget {
	return &budget{free: total, changed: make(chan struct{})}
}

// acquire reserves n bytes, waiting at most wait or until stop is closed. It reports whether it did.
func (b *budget) acquire(n int64, wait time.Duration, stop <-chan struct{}) bool {
	timer := time.NewTimer(wait)
	defer timer.Stop()
	for {
		b.mu.Lock()
		if b.free >= n {
			b.free -= n
			b.mu.Unlock()
			return true
		}
		changed := b.changed
		b.mu.Unlock()
		select {
		case <-changed:
		case <-timer.C:
			return false
		case <-stop:
			return false
		}
	}
}

func (b *budget) release(n int64) {
	b.mu.Lock()
	b.free += n
	close(b.changed)
	b.changed = make(chan struct{})
	b.mu.Unlock()
}
