package server

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

// DropOtherTemp drops the temp schemas that no session of this server has, such as those that the sessions of
// another server made while it wrote the database, and keeps those of its own sessions.
func TestDropOtherTemp(t *testing.T) {
	ctx := context.Background()
	var fs *Server
	_, lc := serve(t, Config{Commit: applyTo(&fs)})
	fs, fc := serve(t, Config{})
	query(t, lc, "CREATE TEMP TABLE tt (a int)")
	schemas := func() string {
		return query(t, fc, "SELECT coalesce(string_agg(nspname, ',' ORDER BY nspname), '') FROM pg_namespace WHERE nspname LIKE 'pg_temp%'")
	}
	if got := schemas(); got != "pg_temp_0" {
		t.Fatalf("temp schemas on the server that applied the leader's: %q, want pg_temp_0", got)
	}
	if err := fs.DropOtherTemp(ctx); err != nil {
		t.Fatal(err)
	}
	if got := schemas(); got != "" {
		t.Fatalf("temp schemas after DropOtherTemp: %q, want none", got)
	}

	query(t, fc, "CREATE TEMP TABLE mine (a int)")
	if err := fs.DropOtherTemp(ctx); err != nil {
		t.Fatal(err)
	}
	if got := query(t, fc, "INSERT INTO mine VALUES (1); SELECT count(*) FROM mine"); got != "1" {
		t.Fatalf("the session's own temp table after DropOtherTemp: %s", got)
	}
}

// A temp schema that its session could not drop at its end, because the server did not write then, goes with
// DropOtherTemp once it does.
func TestDropOtherTempAfterFailedDrop(t *testing.T) {
	ctx := context.Background()
	var fail atomic.Bool
	refused := make(chan struct{}, 1)
	s, c := serve(t, Config{Commit: func(ctx context.Context, segs []Segment, w *Writer) error {
		if fail.Load() {
			refused <- struct{}{}
			return errors.New("not writing")
		}
		return w.Commit()
	}})
	other := listen(t, s).c
	query(t, other, "CREATE TEMP TABLE tt (a int)")
	fail.Store(true)
	other.Close(ctx)
	<-refused
	fail.Store(false)
	schemas := ""
	for dl := time.Now().Add(5 * time.Second); time.Now().Before(dl); time.Sleep(20 * time.Millisecond) {
		if err := s.DropOtherTemp(ctx); err != nil {
			t.Fatal(err)
		}
		if schemas = query(t, c, "SELECT coalesce(string_agg(nspname, ','), '') FROM pg_namespace WHERE nspname LIKE 'pg_temp%'"); schemas == "" {
			return
		}
	}
	t.Fatalf("temp schemas after the session's drop failed and DropOtherTemp ran: %q, want none", schemas)
}
