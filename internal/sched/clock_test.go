package sched

import (
	"sync"
	"time"
)

// fakeClock is a manually advanced Clock.
type fakeClock struct {
	mu     sync.Mutex
	now    time.Time
	timers []*fakeTimer
}

type fakeTimer struct {
	c       chan time.Time
	when    time.Time
	every   time.Duration // 0 for a one-shot timer
	stopped bool
	clk     *fakeClock
}

func newFakeClock() *fakeClock {
	return &fakeClock{now: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
}

func (f *fakeClock) Now() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.now
}

func (f *fakeClock) add(d, every time.Duration) Timer {
	f.mu.Lock()
	defer f.mu.Unlock()
	t := &fakeTimer{c: make(chan time.Time, 1), when: f.now.Add(d), every: every, clk: f}
	f.timers = append(f.timers, t)
	return t
}

func (f *fakeClock) NewTimer(d time.Duration) Timer  { return f.add(d, 0) }
func (f *fakeClock) NewTicker(d time.Duration) Timer { return f.add(d, d) }

func (t *fakeTimer) C() <-chan time.Time { return t.c }

func (t *fakeTimer) Stop() {
	t.clk.mu.Lock()
	t.stopped = true
	t.clk.mu.Unlock()
}

// Advance moves the clock forward and fires every timer that is due.
func (f *fakeClock) Advance(d time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.now = f.now.Add(d)
	for _, t := range f.timers {
		for !t.stopped && !t.when.After(f.now) {
			select {
			case t.c <- f.now:
			default:
			}
			if t.every == 0 {
				t.stopped = true
				break
			}
			t.when = t.when.Add(t.every)
		}
	}
}

// active returns the number of timers not yet fired or stopped.
func (f *fakeClock) active() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, t := range f.timers {
		if !t.stopped {
			n++
		}
	}
	return n
}

// created returns the number of timers ever created.
func (f *fakeClock) created() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.timers)
}
