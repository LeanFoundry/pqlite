package sched

import (
	"context"
	"testing"
)

func parking(c *Config[*fakeConn]) { c.ParkLimit = 1 }

func TestParkedLeaseGivesItsSlot(t *testing.T) {
	h := newHarness(t, 1, parking)
	ctx := context.Background()
	a, err := h.s.AcquireRead(ctx, Budget{})
	if err != nil {
		t.Fatal(err)
	}
	if !h.s.Park(a) || !h.s.Park(a) { // parking twice gives nothing twice
		t.Fatal("the lease is not parked")
	}
	b, err := h.s.AcquireRead(ctx, NoWait())
	if err != nil {
		t.Fatalf("the slot of a parked lease is not free: %v", err)
	}
	// a waits for a slot while b holds it, and gets it when b is done.
	done := make(chan error, 1)
	go func() { done <- h.s.Unpark(ctx, Budget{}, a) }()
	waitFor(t, "a to queue", func() bool { return h.readQueued() == 1 })
	h.s.Release(b)
	if err := recv(t, done); err != nil {
		t.Fatal(err)
	}
	if _, err := h.s.AcquireRead(ctx, NoWait()); err == nil {
		t.Fatal("a holds a slot again, and another lease got one")
	}
	h.s.Release(a)
	c, err := h.s.AcquireRead(ctx, NoWait())
	if err != nil {
		t.Fatalf("releasing a lease that was parked and unparked leaves the slot taken: %v", err)
	}
	h.s.Release(c)
}

func TestParkedLeaseReleasedWithoutUnpark(t *testing.T) {
	h := newHarness(t, 1, parking)
	ctx := context.Background()
	a, _ := h.s.AcquireRead(ctx, Budget{})
	h.s.Park(a)
	h.s.Release(a) // a slot that was given up is not given up twice
	for range 2 {
		l, err := h.s.AcquireRead(ctx, NoWait())
		if err != nil {
			t.Fatal(err)
		}
		h.s.Release(l)
	}
	w, _ := h.s.AcquireWrite(ctx, Budget{})
	if h.s.Park(w) { // a writer lease is not parked
		t.Fatal("the writer lease is parked")
	}
	h.s.Release(w)
}

func TestParkLimit(t *testing.T) {
	h := newHarness(t, 2, parking)
	ctx := context.Background()
	a, _ := h.s.AcquireRead(ctx, Budget{})
	b, _ := h.s.AcquireRead(ctx, Budget{})
	if !h.s.Park(a) {
		t.Fatal("the first lease is not parked")
	}
	if h.s.Park(b) {
		t.Fatal("a second lease is parked over the limit")
	}
	if _, err := h.s.AcquireRead(ctx, NoWait()); err != nil {
		t.Fatalf("the slot of the parked lease is not free: %v", err)
	}
	h.s.Release(a) // a parked lease that is released leaves room for another
	h.s.Release(b)
	c, _ := h.s.AcquireRead(ctx, NoWait())
	if !h.s.Park(c) {
		t.Fatal("the room of a released parked lease was not freed")
	}
	h.s.Release(c)
}
