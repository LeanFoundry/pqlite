package wire

import (
	"testing"
	"time"
)

func TestBudgetAcquireRelease(t *testing.T) {
	b := newBudget(10)
	if !b.acquire(6, time.Second, nil) {
		t.Fatal("first acquire of 6 of 10 failed")
	}
	if b.acquire(5, 20*time.Millisecond, nil) {
		t.Fatal("acquire of 5 with 4 free succeeded")
	}
	done := make(chan bool)
	go func() { done <- b.acquire(5, 5*time.Second, nil) }()
	time.Sleep(20 * time.Millisecond)
	b.release(6)
	if !<-done {
		t.Fatal("waiter was not admitted after release")
	}
}

func TestBudgetWaitIsBounded(t *testing.T) {
	b := newBudget(10)
	b.acquire(10, time.Second, nil)
	start := time.Now()
	if b.acquire(1, 50*time.Millisecond, nil) {
		t.Fatal("acquire succeeded with nothing free")
	}
	if d := time.Since(start); d < 40*time.Millisecond || d > 2*time.Second {
		t.Fatalf("waited %v, want about 50ms", d)
	}
}
