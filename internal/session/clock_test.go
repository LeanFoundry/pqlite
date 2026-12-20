package session

import (
	"context"
	"testing"
	"time"

	"github.com/LeanFoundry/pqlite/internal/pgdt"
)

// clockResults records the clock of the session each time a statement completes.
type clockResults struct {
	capture
	s      *Session
	clocks []pgdt.Clock
}

func (c *clockResults) Complete(tag string) {
	c.capture.Complete(tag)
	c.clocks = append(c.clocks, c.s.clock)
}

// message sends sql as one Query message after a pause, so that the clock of the next message differs.
func message(t *testing.T, s *Session, sql string) []pgdt.Clock {
	t.Helper()
	time.Sleep(2 * time.Millisecond)
	c := &clockResults{s: s}
	if err := s.Simple(context.Background(), sql, c); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	return c.clocks
}

func TestStatementStartIsPerMessage(t *testing.T) {
	s := open(t, nil)
	first := message(t, s, "SELECT 1; SELECT 2; SELECT 3")
	if len(first) != 3 || first[0] != first[1] || first[1] != first[2] {
		t.Fatalf("the statements of one message have clocks %v", first)
	}
	if first[0].Xact != first[0].Stmt || first[0].Stmt == 0 {
		t.Errorf("an implicit transaction starts at the statement start: %v", first[0])
	}
	second := message(t, s, "SELECT 1")
	if second[0].Stmt <= first[0].Stmt || second[0].Xact != second[0].Stmt {
		t.Errorf("the next message has clock %v after %v", second[0], first[0])
	}
}

func TestTransactionStartStaysFixed(t *testing.T) {
	s := open(t, nil)
	begin := message(t, s, "BEGIN")[0]
	if begin.Xact != begin.Stmt {
		t.Errorf("BEGIN: %v", begin)
	}
	prev := begin
	for _, sql := range []string{"SELECT 1", "SELECT 2; SELECT 3", "SELECT 4"} {
		for i, c := range message(t, s, sql) {
			if c.Xact != begin.Xact || i == 0 && c.Stmt <= prev.Stmt || i > 0 && c != prev {
				t.Fatalf("%s: clock %v after %v in the transaction that started at %d", sql, c, prev, begin.Xact)
			}
			prev = c
		}
	}
	message(t, s, "COMMIT")
	next := message(t, s, "SELECT 1")[0]
	if next.Xact <= begin.Xact || next.Xact != next.Stmt {
		t.Errorf("after COMMIT: %v, the transaction before started at %d", next, begin.Xact)
	}
}

// A transaction that the extended protocol starts takes the time of its Parse message, and each later
// message has a statement start of its own until Sync ends it.
func TestExtendedMessagesHaveClocks(t *testing.T) {
	s := open(t, nil)
	ctx := context.Background()
	step := func(f func() error) pgdt.Clock {
		t.Helper()
		time.Sleep(2 * time.Millisecond)
		if err := f(); err != nil {
			t.Fatal(err)
		}
		return s.clock
	}
	parsed := step(func() error { return s.Parse(ctx, "", "SELECT 1", nil) })
	bound := step(func() error { return s.Bind(ctx, "", "", nil, nil, nil) })
	executed := step(func() error { _, err := s.Execute(ctx, "", 0, &capture{}); return err })
	if parsed.Xact != parsed.Stmt || bound.Xact != parsed.Xact || executed.Xact != parsed.Xact {
		t.Errorf("transaction starts: parse %v, bind %v, execute %v", parsed, bound, executed)
	}
	if !(parsed.Stmt < bound.Stmt && bound.Stmt < executed.Stmt) {
		t.Errorf("statement starts: parse %v, bind %v, execute %v", parsed, bound, executed)
	}
	step(func() error { return s.Sync(ctx) })
	reparsed := step(func() error { return s.Parse(ctx, "", "SELECT 1", nil) })
	if reparsed.Xact <= parsed.Xact || reparsed.Xact != reparsed.Stmt {
		t.Errorf("after Sync: %v, the transaction before started at %d", reparsed, parsed.Xact)
	}
}

// A Describe or Bind after Sync starts the transaction, and a message that comes later in it does not
// change its start.
func TestExtendedMessageStartsTransaction(t *testing.T) {
	s := open(t, nil)
	ctx := context.Background()
	step := func(f func() error) pgdt.Clock {
		t.Helper()
		time.Sleep(2 * time.Millisecond)
		if err := f(); err != nil {
			t.Fatal(err)
		}
		return s.clock
	}
	step(func() error { return s.Parse(ctx, "S", "SELECT 1", nil) })
	step(func() error { return s.Sync(ctx) })
	described := step(func() error { _, _, _, err := s.DescribeStatement(ctx, "S"); return err })
	bound := step(func() error { return s.Bind(ctx, "", "S", nil, nil, nil) })
	executed := step(func() error { _, err := s.Execute(ctx, "", 0, &capture{}); return err })
	if described.Xact != described.Stmt || bound.Xact != described.Xact || executed.Xact != described.Xact || bound.Stmt <= described.Stmt {
		t.Errorf("describe %v, bind %v, execute %v", described, bound, executed)
	}
	step(func() error { return s.Sync(ctx) })
	rebound := step(func() error { return s.Bind(ctx, "", "S", nil, nil, nil) })
	if rebound.Xact != rebound.Stmt || rebound.Xact <= described.Xact {
		t.Errorf("a Bind after Sync: %v, the transaction before started at %d", rebound, described.Xact)
	}
}

// A failed block keeps its start time through the messages it refuses, until ROLLBACK ends it.
func TestFailedBlockKeepsStart(t *testing.T) {
	s := open(t, nil)
	begin := message(t, s, "BEGIN")[0]
	time.Sleep(2 * time.Millisecond)
	if _, err := run(s, "SELECT 1/0"); err == nil {
		t.Fatal("no division by zero")
	}
	for _, sql := range []string{"SELECT 1", "SELECT 2"} {
		time.Sleep(2 * time.Millisecond)
		if _, err := run(s, sql); err == nil || s.TxStatus() != 'E' {
			t.Fatalf("%s in a failed block: %v, status %c", sql, err, s.TxStatus())
		}
		if s.clock.Xact != begin.Xact || s.clock.Stmt <= begin.Stmt {
			t.Fatalf("%s: clock %v, the transaction started at %d", sql, s.clock, begin.Xact)
		}
	}
	message(t, s, "ROLLBACK")
	next := message(t, s, "SELECT 1")[0]
	if next.Xact <= begin.Xact || next.Xact != next.Stmt {
		t.Errorf("after ROLLBACK: %v, the transaction before started at %d", next, begin.Xact)
	}
}

func TestEnvCarriesZoneAndClock(t *testing.T) {
	s := open(t, nil)
	for _, c := range []struct{ set, name string }{
		{"SET TIME ZONE 'America/Los_Angeles'", "America/Los_Angeles"},
		{"SET TIME ZONE 3", "<+03>-03"},
		{"SET TIME ZONE 'est5'", "EST5"},
		{"SET TIME ZONE 'UTC'", "UTC"},
	} {
		mustRun(t, s, c.set)
		env, _ := s.env()
		if env.Zone == nil || env.Zone.Name() != c.name {
			t.Errorf("%s: zone %v, want %s", c.set, env.Zone, c.name)
		}
		if env.Clock != &s.clock {
			t.Errorf("%s: the environment does not carry the clock of the session", c.set)
		}
	}
	mustRun(t, s, "SET TIME ZONE 'America/Los_Angeles'")
	env, _ := s.env()
	if got := env.Zone.OffsetAt(1700000000); got != (pgdt.Offset{West: 28800, Abbrev: "PST"}) {
		t.Errorf("Los Angeles in November 2023: %+v", got)
	}
}

// The plan cache is shared by all sessions, so the set of time zone abbreviations is part of its key:
// a literal that names an abbreviation folds with the set of the session that planned it.
func TestEnvKeyHasAbbreviationSet(t *testing.T) {
	s := open(t, nil)
	keys := map[string]string{}
	for _, set := range []string{"Default", "Australia", "India"} {
		mustRun(t, s, "SET timezone_abbreviations = '"+set+"'")
		env, key := s.env()
		if env.Abbrevs != set {
			t.Errorf("%s: the environment has the set %q", set, env.Abbrevs)
		}
		if other, dup := keys[key]; dup {
			t.Errorf("the sets %s and %s have the key %q", other, set, key)
		}
		keys[key] = set
	}
}
