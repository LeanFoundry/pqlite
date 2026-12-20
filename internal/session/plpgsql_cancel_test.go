package session

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/LeanFoundry/pqlite/internal/wire"
)

// TestPLCancelInHandlerLoop: a timeout that comes while a block with an EXCEPTION section keeps failing and
// catching ends the statement with 57014, and leaves no subtransaction behind.
func TestPLCancelInHandlerLoop(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `SET statement_timeout = '300ms'`)
	err := s.Simple(context.Background(), `DO $$ BEGIN LOOP BEGIN PERFORM 1/0; EXCEPTION WHEN OTHERS THEN NULL; END; END LOOP; END $$`, &capture{})
	wantErr(t, err, "57014", "canceling statement due to statement timeout")
	if len(s.frames) != 0 {
		t.Errorf("%d subtransactions are left", len(s.frames))
	}
	assertRows(t, rowsText(t, s, `SELECT 1`), [][]string{{"1"}})
}

// TestPLCancelCaught: WHEN QUERY_CANCELED catches the cancel, which OTHERS does not, and the statement goes on
// without the timeout, as in PostgreSQL, where the timer has fired.
func TestPLCancelCaught(t *testing.T) {
	s := open(t, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	c := &capture{}
	err := s.Simple(ctx, `DO $$ BEGIN BEGIN LOOP PERFORM 1; END LOOP; EXCEPTION WHEN QUERY_CANCELED THEN RAISE NOTICE 'caught'; END; PERFORM 1; RAISE NOTICE 'after'; END $$`, c)
	if err != nil {
		t.Fatal(err)
	}
	if len(c.notices) != 2 || c.notices[0].Message != "caught" || c.notices[1].Message != "after" {
		t.Errorf("notices %v", c.notices)
	}
	ctx2, cancel2 := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel2()
	err = s.Simple(ctx2, `DO $$ BEGIN BEGIN LOOP PERFORM 1; END LOOP; EXCEPTION WHEN OTHERS THEN NULL; END; END $$`, &capture{})
	wantErr(t, err, "57014", "canceling statement due to statement timeout")
}

// TestPLCancelAfterCaught: a handler that caught one cancel does not make the rest of the function immune to the
// next one: a second cancel request ends it with 57014, as in PostgreSQL, where only the one interrupt is consumed.
func TestPLCancelAfterCaught(t *testing.T) {
	s := open(t, nil)
	base, stop := context.WithCancel(context.Background())
	defer stop()
	first, cancelFirst := context.WithCancel(base)
	var mu sync.Mutex
	var cancelNext context.CancelFunc
	// What the server does: the next cancel request cancels the context that Rearm gives.
	var arm func() context.Context
	arm = func() context.Context {
		c, cn := context.WithCancel(base)
		mu.Lock()
		cancelNext = cn
		mu.Unlock()
		return wire.WithRearm(c, arm)
	}
	ctx := wire.WithRearm(first, arm)
	time.AfterFunc(200*time.Millisecond, cancelFirst)
	time.AfterFunc(600*time.Millisecond, func() {
		mu.Lock()
		defer mu.Unlock()
		if cancelNext != nil {
			cancelNext()
		}
	})
	c := &capture{}
	start := time.Now()
	err := s.Simple(ctx, `DO $$ BEGIN BEGIN LOOP PERFORM 1; END LOOP; EXCEPTION WHEN QUERY_CANCELED THEN RAISE NOTICE 'caught'; END; LOOP PERFORM 1; END LOOP; END $$`, c)
	wantErr(t, err, "57014", "canceling statement due to user request")
	if len(c.notices) != 1 || c.notices[0].Message != "caught" {
		t.Errorf("notices %v", c.notices)
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("the statement ended after %v", d)
	}
}
