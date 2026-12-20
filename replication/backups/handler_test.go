package backups

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/repl/nodeutil"
)

func TestErrorStatus(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want int
	}{
		{ErrBackupNotFound, http.StatusNotFound},
		{ErrBackupIdempotency, http.StatusConflict},
		{ErrBackupConflict, http.StatusConflict},
		{ErrBackupPublication, http.StatusConflict},
		{ErrBackupQueueFull, http.StatusTooManyRequests},
		{ErrBackupTooLarge, http.StatusRequestEntityTooLarge},
		{ErrNoBackupTarget, http.StatusBadRequest},
		{ErrBackupDisabled, http.StatusBadRequest},
		{errBadRequest{"x"}, http.StatusBadRequest},
		{nodeutil.ErrNotReady, http.StatusServiceUnavailable},
		{nodeutil.ErrClosed, http.StatusServiceUnavailable},
		{fmt.Errorf("wrapped: %w", ErrBackupNotFound), http.StatusNotFound},
		{errors.New("other"), http.StatusInternalServerError},
	} {
		if got := ErrorStatus(tc.err); got != tc.want {
			t.Errorf("ErrorStatus(%v) = %d, want %d", tc.err, got, tc.want)
		}
	}
}

type stubBackups struct{ Backups }

func (stubBackups) BackupStatus() BackupStatus { return BackupStatus{} }

func (stubBackups) StartBackup(context.Context, string) (BackupJob, error) {
	return BackupJob{}, ErrBackupQueueFull
}

// A handler with a forward function offers every call to it, serves the calls
// it declines on its own backend and turns that backend's 421 into a retryable
// 503; one without forwarding keeps the 421.
func TestNewHandlerForwardAndRetry(t *testing.T) {
	do := func(h http.Handler, method, path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader("")))
		return w
	}
	var seen Call
	forward := func(_ context.Context, c Call) (Reply, bool) {
		seen = c
		if c.Op == OpGet {
			return Reply{Status: http.StatusTeapot, Body: []byte("{}\n")}, true
		}
		return Reply{}, false
	}
	h := NewHandler(stubBackups{}, forward, nil)
	if w := do(h, "GET", "/backups/bk-1"); w.Code != http.StatusTeapot || seen != (Call{Op: OpGet, ID: "bk-1"}) {
		t.Errorf("forwarded call: %d, %+v", w.Code, seen)
	}
	if w := do(h, "GET", "/backups/status"); w.Code != http.StatusOK || seen.Op != OpStatus {
		t.Errorf("declined call: %d, %+v", w.Code, seen)
	}
	w := do(h, "POST", "/backups")
	if w.Code != http.StatusBadRequest {
		t.Errorf("start without a key: %d", w.Code)
	}
	r := httptest.NewRequest("POST", "/backups", strings.NewReader(""))
	r.Header.Set("Idempotency-Key", "k")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	if rec.Code != http.StatusTooManyRequests || seen != (Call{Op: OpStart, Key: "k"}) {
		t.Errorf("start: %d, %+v", rec.Code, seen)
	}
	if got := RetryNotLeader(Reply{Status: http.StatusMisdirectedRequest}); got.Status != http.StatusServiceUnavailable || got.RetryAfter != RetryAfter {
		t.Errorf("RetryNotLeader = %+v", got)
	}
	if got := RetryNotLeader(Reply{Status: http.StatusOK}); got.RetryAfter != "" || got.Status != http.StatusOK {
		t.Errorf("RetryNotLeader changed a 200: %+v", got)
	}
	status := func(error) int { return http.StatusMisdirectedRequest }
	if got := NewHandler(stubBackups{}, nil, status); do(got, "POST", "/backups").Code != http.StatusMisdirectedRequest {
		t.Error("an error does not take the status function, and without forwarding the 421 stays")
	}
}
