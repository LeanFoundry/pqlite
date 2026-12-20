package session

import (
	"context"
	"sync"
	"time"
)

// retainBudget is the least that the prepared statements of all sessions of a Handler may hold (D7). The
// budget is the larger of it and twice pqlite.max_message_size, so that two sessions can each keep a
// statement of the largest message.
const retainBudget = 16 << 20

// retained is the budget for state that sessions keep between messages: the statement texts, with each text
// held once however many statements use it (R5), and what a statement adds to its text. A reservation that
// does not fit fails at once, except one that reserveWait makes; the caller reports 53200.
type retained struct {
	mu          sync.Mutex
	limit, used int64
	texts       map[string]*internedText
	waiters     int           // reserveWait calls that are waiting
	freed       chan struct{} // closed, and made again, when bytes are released while a call waits
}

// internedText is one statement text and the number of statements that hold it.
type internedText struct {
	text string
	refs int
}

func newRetained(limit int64) *retained {
	return &retained{limit: limit, texts: map[string]*internedText{}, freed: make(chan struct{})}
}

// reserve takes n bytes, or takes nothing and returns false when that would pass the limit.
func (r *retained) reserve(n int64) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.used+n > r.limit {
		return false
	}
	r.used += n
	return true
}

// reserveWait is reserve, except that when the bytes do not fit it waits for other sessions to release some,
// at most wait: the portals' values wait as a message waits for the inbound budget (R5). It returns false
// when the time passes or ctx ends.
func (r *retained) reserveWait(ctx context.Context, n int64, wait time.Duration) bool {
	timer := time.NewTimer(wait)
	defer timer.Stop()
	r.mu.Lock()
	defer r.mu.Unlock()
	for r.used+n > r.limit {
		r.waiters++
		freed := r.freed
		r.mu.Unlock()
		expired := false
		select {
		case <-freed:
		case <-timer.C:
			expired = true
		case <-ctx.Done():
			expired = true
		}
		r.mu.Lock()
		r.waiters--
		if expired && r.used+n > r.limit {
			return false
		}
	}
	r.used += n
	return true
}

// free takes n bytes back and wakes the calls of reserveWait. The caller holds mu.
func (r *retained) free(n int64) {
	r.used -= n
	if r.waiters > 0 {
		close(r.freed)
		r.freed = make(chan struct{})
	}
}

func (r *retained) release(n int64) {
	r.mu.Lock()
	r.free(n)
	r.mu.Unlock()
}

// Reserve and Release make the budget a spool.Budget: a spool asks for its window and writes to a file when it
// does not get it. Spools get memory only while the budget is at most half used after it, so that the windows of
// suspended portals cannot leave the statements and portals without room.
func (r *retained) Reserve(n int64) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.used+n > r.limit/2 {
		return false
	}
	r.used += n
	return true
}

func (r *retained) Release(n int64) { r.release(n) }

// intern returns the copy of text that every holder shares, and counts a reference to it. The first
// holder reserves the bytes of the text; false means they do not fit and nothing was taken.
func (r *retained) intern(text string) (string, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if t := r.texts[text]; t != nil {
		t.refs++
		return t.text, true
	}
	if r.used+int64(len(text)) > r.limit {
		return "", false
	}
	r.used += int64(len(text))
	r.texts[text] = &internedText{text: text, refs: 1}
	return text, true
}

// unintern drops one reference to a text that intern returned; the last one releases its bytes.
func (r *retained) unintern(text string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	t := r.texts[text]
	if t.refs--; t.refs == 0 {
		delete(r.texts, text)
		r.free(int64(len(text)))
	}
}
