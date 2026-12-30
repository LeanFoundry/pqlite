// Package nodeutil holds what the Raft node, the streaming node and the
// standalone backups share and that does not link Raft: the readiness errors,
// the node ID file, random and short IDs, and a few small helpers.
package nodeutil

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/LeanFoundry/pqlite/third_party/liustack-sqlite/raw"
)

var (
	ErrNotReady = errors.New("pqlite: node not ready")
	ErrClosed   = errors.New("pqlite: node closed")
)

// NotReadyError carries the readiness reason.
type NotReadyError struct{ Reason string }

func (e *NotReadyError) Error() string { return "pqlite: not ready: " + e.Reason }
func (e *NotReadyError) Unwrap() error { return ErrNotReady }

// ReadinessReason is the reason of a NotReadyError, else the text of err.
func ReadinessReason(err error) string {
	if e, ok := err.(*NotReadyError); ok {
		return e.Reason
	}
	return err.Error()
}

// NotReady is the error of a node that is not ready for the reason.
func NotReady(reason string) error { return &NotReadyError{Reason: reason} }

// LagTracker measures how long committed entries wait for the FSM. An
// episode starts when a reader sees applied < commit and remembers that
// commit index; it ends once applied reaches it. The age therefore belongs to
// one entry and does not depend on how often readers sample.
type LagTracker struct {
	mu     sync.Mutex
	since  time.Time // start of the episode; zero when none
	target uint64    // commit index seen at the start of the episode
}

// Observe records one reading and returns commit - applied and the age of
// the episode in milliseconds.
func (l *LagTracker) Observe(commit, applied uint64, now time.Time) (lag uint64, ms int64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.since.IsZero() && applied >= l.target {
		l.since = time.Time{}
	}
	if applied >= commit {
		return 0, 0
	}
	if l.since.IsZero() {
		l.since, l.target = now, commit
	}
	return commit - applied, now.Sub(l.since).Milliseconds()
}

// LoadNodeID reads the node-id file of dir, and makes it with a new random ID when there is none.
func LoadNodeID(dir string) (string, error) {
	p := filepath.Join(dir, "node-id")
	if b, err := os.ReadFile(p); err == nil {
		id := strings.TrimSpace(string(b))
		if len(id) == 32 {
			return id, nil
		}
		return "", fmt.Errorf("pqlite: %s is corrupt", p)
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	id := RandHex(16)
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, []byte(id+"\n"), 0o600); err != nil {
		return "", err
	}
	f, err := os.Open(tmp)
	if err == nil {
		f.Sync()
		f.Close()
	}
	if err := os.Rename(tmp, p); err != nil {
		return "", err
	}
	return id, SyncDir(dir)
}

func SyncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

// RandHex is nbytes random bytes as hex.
func RandHex(nbytes int) string {
	b := make([]byte, nbytes)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

func ShortID(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}

func SleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// CopySQLite writes one snapshot of the main database of db, a file, to the new
// file dst while writes go on. It copies pages: VACUUM INTO builds the indexes
// again, which fails when one calls a function that only pqlite's own
// connections have, as an index on lower(x) does. The copy has a rollback
// journal, so it is whole without a WAL.
func CopySQLite(ctx context.Context, db *sql.DB, dst string) error {
	var src string
	if err := db.QueryRowContext(ctx, `SELECT file FROM pragma_database_list WHERE name = 'main'`).Scan(&src); err != nil {
		return err
	}
	if src == "" {
		return errors.New("the database has no file")
	}
	out, err := sql.Open("sqlite", SQLiteDSN(dst))
	if err != nil {
		return err
	}
	defer out.Close()
	conn, err := out.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	if err := conn.Raw(func(dc any) error {
		c, err := raw.FromDriverConn(dc)
		if err != nil {
			return err
		}
		return c.Restore(src)
	}); err != nil {
		return err
	}
	var mode string
	if err := conn.QueryRowContext(ctx, `PRAGMA journal_mode=DELETE`).Scan(&mode); err != nil {
		return err
	}
	if mode != "delete" {
		return fmt.Errorf("the copy keeps journal mode %s", mode)
	}
	return nil
}

// SQLiteDSN is the file: URI of the database at p with the query parameters.
func SQLiteDSN(p string, params ...string) string {
	u := url.URL{Path: filepath.ToSlash(p)}
	return "file:" + u.EscapedPath() + "?" + strings.Join(params, "&")
}

func WriteJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}
