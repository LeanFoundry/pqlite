// Package streamserve runs a pqlite server without Raft: a stream.StreamNode (one node, a primary with replicas, or a
// replica) that serves PostgreSQL clients on one listener and its admin and health routes on another. With an S3
// target it also runs the standalone backups of a primary and feeds them to the S3 stream as bases. It does not
// link hashicorp/raft; package pgserve runs the same loop for the StreamNode of a Raft node's data directory.
package streamserve

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/LeanFoundry/pqlite/internal/repl/backup"
	"github.com/LeanFoundry/pqlite/replication/backups"
	"github.com/LeanFoundry/pqlite/replication/stream"
)

// Node is what Serve needs of a node: a *stream.StreamNode here, a Raft node in package pgserve.
type Node interface {
	Ready() error
	Failed() <-chan error
	ServePG(net.Listener) error
	NodeID() string
	AdminHandler() http.Handler
	HealthHandler() http.Handler
	Close() error
}

// Config configures Run.
type Config struct {
	// Stream configures the node that Run opens, when Open is nil.
	Stream stream.Config
	// Backup is the backup configuration of the standalone backups, which run when Backup.S3 is set: their schedule
	// and retention, and the S3 stream when Backup.StreamInterval is positive.
	Backup backups.BackupConfig
	// DataDir is the data directory of the node: the standalone backups keep their state and staging in
	// DataDir/backup-standalone. Empty means Stream.DataDir.
	DataDir string
	// Open opens the node instead of stream.Open(ctx, Stream), for a caller that prepares the data directory first
	// (package pgserve drains Raft state) and that opens the S3 stream itself.
	Open func(ctx context.Context) (*stream.StreamNode, error)
}

// Run opens the node, waits until it is ready, then serves PostgreSQL clients on pg and the admin and health routes
// on admin until ctx ends or the node fails. It closes both listeners and the node.
//
// With cfg.Backup.S3 it runs standalone backups once the node is a primary, at start or after POST
// /admin/v1/promote: the schedule, retention and backup routes of a cluster, a copy of pqlite.db as the backup, and
// state and staging in DataDir/backup-standalone. Until then the backup routes answer 503. If a primary fails to open
// them, it serves anyway and retries every second at first, then every minute, and shows the error in the status
// (backups_error) and the metric pqlite_backup_open_failed.
func Run(ctx context.Context, cfg Config, pg, admin net.Listener) error {
	open := cfg.Open
	if open == nil {
		open = func(ctx context.Context) (*stream.StreamNode, error) {
			sc := cfg.Stream
			if sc.S3Stream.Objects == nil && cfg.Backup.S3 != "" && cfg.Backup.StreamInterval > 0 {
				objects, err := backup.S3Objects(cfg.Backup.Options())
				if err != nil {
					return nil, err
				}
				sc.S3Stream = stream.S3Stream{Objects: objects, Interval: cfg.Backup.StreamInterval}
			}
			return stream.Open(ctx, sc)
		}
	}
	dataDir := cfg.DataDir
	if dataDir == "" {
		dataDir = cfg.Stream.DataDir
	}
	n, err := open(ctx)
	if err != nil {
		pg.Close()
		admin.Close()
		return err
	}
	mux := http.NewServeMux()
	closeNode := n.Close
	if cfg.Backup.S3 != "" {
		capture := backups.SQLiteCapture(n.DB())
		var backupHandler atomic.Pointer[http.Handler]
		h := http.StripPrefix("/admin/v1", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if p := backupHandler.Load(); p != nil {
				(*p).ServeHTTP(w, r)
				return
			}
			http.Error(w, `{"error": "backups run on the primary"}`, http.StatusServiceUnavailable)
		}))
		mux.Handle("/admin/v1/backups", h)
		mux.Handle("/admin/v1/backups/", h)
		// A primary opens its backups now, a replica when it is promoted. They close before the node: a capture
		// needs it.
		var standalone atomic.Pointer[backups.StandaloneBackups]
		tryOpen := func() error {
			b, err := openStandalone(ctx, capture, dataDir, cfg.Backup, segmentPruner(cfg.Backup, n))
			if err != nil {
				return err
			}
			standalone.Store(b)
			feedBases(ctx, n, b)
			bh := backups.NewHandler(b, nil, nil)
			backupHandler.Store(&bh)
			return nil
		}
		var opening sync.WaitGroup
		stop := make(chan struct{})
		opening.Add(1)
		go func() {
			defer opening.Done()
			select {
			case <-n.Promoted():
				openBackups(stop, n, tryOpen, time.Second, time.Minute)
			case <-stop:
			}
		}()
		closeNode = func() error {
			close(stop)
			opening.Wait()
			var err error
			if b := standalone.Load(); b != nil {
				err = b.Close()
			}
			return errors.Join(err, n.Close())
		}
	}
	return Serve(ctx, n, mux, closeNode, pg, admin)
}

// Serve serves the admin routes of n under /admin/v1/ and its health routes on admin, waits until n is ready, then
// serves PostgreSQL clients on pg, until ctx ends, n fails or pg fails. It closes both listeners and calls closeNode.
// mux holds the routes of the caller, which may be more specific than the two Serve adds; nil means none.
func Serve(ctx context.Context, n Node, mux *http.ServeMux, closeNode func() error, pg, admin net.Listener) error {
	if mux == nil {
		mux = http.NewServeMux()
	}
	mux.Handle("/admin/v1/", http.StripPrefix("/admin/v1", n.AdminHandler()))
	mux.Handle("/", n.HealthHandler())
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go srv.Serve(admin)

	var err error
	for n.Ready() != nil {
		select {
		case <-ctx.Done():
			err = nil
		case err = <-n.Failed():
		case <-time.After(100 * time.Millisecond):
			continue
		}
		srv.Close()
		pg.Close()
		return errors.Join(err, closeNode())
	}
	slog.Info("ready", "node_id", n.NodeID(), "pg", pg.Addr().String(), "admin", admin.Addr().String())

	served := make(chan error, 1)
	go func() { served <- n.ServePG(pg) }()
	select {
	case <-ctx.Done():
		err = nil
	case err = <-served:
	case err = <-n.Failed():
	}
	srv.Close()
	pg.Close()
	return errors.Join(err, closeNode())
}

// openBackups calls open until it succeeds or stop closes, waiting first and then twice as long after each failure, up
// to limit. Each failure is logged and goes to r, which shows it in the status and the metrics until an attempt succeeds.
func openBackups(stop <-chan struct{}, r interface{ SetBackupsError(error) }, open func() error, first, limit time.Duration) {
	for wait := first; ; wait = min(2*wait, limit) {
		err := open()
		r.SetBackupsError(err)
		if err == nil {
			return
		}
		slog.Error("opening the backups of the primary; trying again", "err", err, "in", wait)
		select {
		case <-stop:
			return
		case <-time.After(wait):
		}
	}
}

// baseWire is the part of the S3 stream (stream.StreamNode) that asks for bases.
type baseWire interface {
	OnNeedBase(func(reason, history string, index uint64))
	SetBaseIndex(func(ctx context.Context, history string) (uint64, bool, error))
}

// baseSource is the part of the standalone backups that the S3 stream uses.
type baseSource interface {
	StartBackup(ctx context.Context, key string) (backups.BackupJob, error)
	BackupCatalog(ctx context.Context) ([]backups.Manifest, error)
}

// feedBases lets the S3 stream of s start a base in b when it needs one, and read the index of the newest base of a
// history in b. The key of a start names the reason, the history and the index, so that the same need starts one
// backup, however often the stream says it; a key whose job failed or was cancelled gets an attempt number. A start that
// finds the queue full is not an error: a backup is running or waiting, and the stream asks again.
func feedBases(ctx context.Context, s baseWire, b baseSource) {
	s.SetBaseIndex(func(ctx context.Context, history string) (uint64, bool, error) {
		catalog, err := b.BackupCatalog(ctx)
		var newest uint64
		var found bool
		for _, m := range catalog {
			if m.History == history {
				newest, found = max(newest, m.AppliedIndex), true
			}
		}
		return newest, found, err
	})
	s.OnNeedBase(func(reason, history string, index uint64) {
		// The stream asks again each pass until a base covers the need. A job that failed or was cancelled keeps its
		// key, so the next attempt has a key of its own.
		key := fmt.Sprintf("s3-stream-%s-%.8s-%d", reason, history, index)
		for attempt := 1; ; attempt++ {
			j, err := b.StartBackup(ctx, key)
			if err == nil && (j.State == "failed" || j.State == "cancelled") {
				key = fmt.Sprintf("s3-stream-%s-%.8s-%d-%d", reason, history, index, attempt)
				continue
			}
			if err != nil && !errors.Is(err, backups.ErrBackupQueueFull) {
				slog.Warn("the S3 stream could not start a base", "reason", reason, "history", history, "index", index, "err", err)
			}
			return
		}
	})
}

// segmentPruner is what deletes the expired segments of the S3 stream of s, or nil when cfg has no stream: the
// retention of the standalone backups then counts bases, not days.
func segmentPruner(cfg backups.BackupConfig, s *stream.StreamNode) func(ctx context.Context, keep map[string]uint64) error {
	if cfg.S3 == "" || cfg.StreamInterval <= 0 {
		return nil
	}
	return s.PruneSegments
}

// standaloneConfig is the configuration of the standalone backups kept in dir; segments deletes the segments that
// the retention no longer keeps, nil without an S3 stream.
func standaloneConfig(capture func(ctx context.Context, dst string) error, dir string, segments func(ctx context.Context, keep map[string]uint64) error) backups.StandaloneBackupConfig {
	return backups.StandaloneBackupConfig{Capture: capture, CapturedIndex: stream.CopiedIndex, CapturedHistory: stream.CopiedHistory, PruneSegments: segments,
		State: backups.FileBackupState(filepath.Join(dir, "state.json")), StagingDir: filepath.Join(dir, "staging")}
}

// openStandalone opens the standalone backups of a one-node server in dataDir/backup-standalone and configures them
// with cfg; capture copies the database, and each backup records the stream index that its copy holds.
func openStandalone(ctx context.Context, capture func(ctx context.Context, dst string) error, dataDir string, cfg backups.BackupConfig, segments func(ctx context.Context, keep map[string]uint64) error) (*backups.StandaloneBackups, error) {
	dir := filepath.Join(dataDir, "backup-standalone")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	b, err := backups.OpenStandaloneBackups(ctx, standaloneConfig(capture, dir, segments))
	if err != nil {
		return nil, err
	}
	if err = b.ConfigureBackup(ctx, cfg); err != nil {
		b.Close()
		return nil, err
	}
	return b, nil
}
