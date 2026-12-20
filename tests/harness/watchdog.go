package harness

import (
	"sync"
	"time"
)

const (
	// WatchdogLimit is the RSS above which a server under test is killed.
	WatchdogLimit = 192 << 20
	// WatchdogInterval is how often the watchdog samples VmRSS.
	WatchdogInterval = 200 * time.Millisecond
)

// Watchdog samples the RSS of a process and calls onExceed once when it passes
// a limit. It stops by itself when the process is gone or after onExceed.
type Watchdog struct {
	stop     chan struct{}
	done     chan struct{}
	stopOnce sync.Once

	mu       sync.Mutex
	peak     int64
	exceeded int64
}

// StartWatchdog samples pid every interval, starting at once.
func StartWatchdog(pid int, limit int64, interval time.Duration, onExceed func(rss int64)) *Watchdog {
	w := &Watchdog{stop: make(chan struct{}), done: make(chan struct{})}
	go w.run(pid, limit, interval, onExceed)
	return w
}

func (w *Watchdog) run(pid int, limit int64, interval time.Duration, onExceed func(rss int64)) {
	defer close(w.done)
	tick := time.NewTicker(interval)
	defer tick.Stop()
	for {
		rss, err := ReadRSS(pid)
		if err != nil {
			return
		}
		w.mu.Lock()
		w.peak = max(w.peak, rss)
		if rss > limit {
			w.exceeded = rss
		}
		w.mu.Unlock()
		if rss > limit {
			onExceed(rss)
			return
		}
		select {
		case <-w.stop:
			return
		case <-tick.C:
		}
	}
}

// Stop ends sampling and waits for the sampler to return.
func (w *Watchdog) Stop() {
	w.stopOnce.Do(func() { close(w.stop) })
	<-w.done
}

// Peak returns the highest sampled RSS in bytes.
func (w *Watchdog) Peak() int64 {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.peak
}

// Exceeded returns the RSS that passed the limit, or 0 if none did.
func (w *Watchdog) Exceeded() int64 {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.exceeded
}
