package backups

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// standaloneName is a valid StandaloneBackupConfig.Name.
var standaloneName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// standaloneJobLimit bounds the retained jobs. Reservations that have not
// expired are never dropped to make room: admission is bounded instead.
const standaloneJobLimit = 1024

// The state document keeps the literals the embedded backend of the config
// service wrote, so that an existing state loads unchanged.
const (
	standaloneStateVersion  = 1
	standalonePolicyID      = "embedded"
	standaloneWorkerNodeID  = "embedded"
	standaloneClusterPrefix = "embedded-"
	standaloneJobPrefix     = "bk-"
)

type standaloneJob struct {
	Job BackupJob `json:"job"`
	Key string    `json:"idempotency_key,omitempty"`
}

type standaloneState struct {
	Version   int             `json:"version"`
	ClusterID string          `json:"cluster_id"`
	Policy    BackupPolicy    `json:"policy"`
	Jobs      []standaloneJob `json:"jobs"`
}

// StandaloneBackupConfig configures OpenStandaloneBackups.
type StandaloneBackupConfig struct {
	// Name is the application's name: each backup holds the database as
	// <Name>.db. Letters, digits, '.', '_' and '-', at most 64, starting with
	// a letter or digit. Empty means "backup", so the file is backup.db.
	Name string
	// Capture writes a consistent copy of the database to dst, which does not
	// exist yet. SQLiteCapture is the usual implementation. Required.
	Capture func(ctx context.Context, dst string) error
	// CapturedIndex reads the stream index that the copy at path holds, which the backup records as the manifest's
	// AppliedIndex: a restore applies the segments of the S3 stream after it. Nil records 0.
	CapturedIndex func(ctx context.Context, path string) (uint64, error)
	// CapturedHistory reads the change log history that the copy at path belongs to, which the backup records as the
	// manifest's History: the segments of that history, and no other, follow the base. Nil records none.
	CapturedHistory func(ctx context.Context, path string) (string, error)
	// PruneSegments turns on the retention of a database that streams its change log to S3: the prune pass keeps every
	// base inside Config.MaxDays, the newest base before them and the newest base of each of the last
	// Config.MonthsKept months (Config.Retain does not apply), and calls PruneSegments with, for each history of the
	// bases in the window or the newest one before it, the index of the oldest of them, so that it deletes the segments
	// of that history that end at or before it, and those of histories that have no such base. Nil keeps the retention
	// by count.
	PruneSegments func(ctx context.Context, keep map[string]uint64) error
	// State keeps the jobs and the schedule across restarts. Required.
	State BackupStateStore
	// StagingDir holds the workspaces of running jobs. It must be persistent
	// and must not be the directory of the live database. ConfigureBackup
	// overrides BackupConfig.StagingDir with it. Required.
	StagingDir string
	// OpenArchive opens the archive of a backup configuration; nil means
	// NewBackupArchive. NewDirArchive gives an archive in a local directory.
	OpenArchive func(BackupConfig) (*BackupArchive, error)
	// Logger receives the lifecycle messages; nil means slog.Default().
	Logger *slog.Logger
}

// StandaloneBackups runs the backup lifecycle of an application that owns a
// plain SQLite database and no Raft cluster: durable jobs, idempotent
// admission, cancellation, publication fencing, a UTC schedule, retention and
// deletion. It implements Backups.
//
// Secrets exist only in the configuration and the running job, never in the
// state. mu may cover a short state save, but never capture or network I/O.
type StandaloneBackups struct {
	capture         func(ctx context.Context, dst string) error
	capturedIndex   func(ctx context.Context, path string) (uint64, error)
	capturedHistory func(ctx context.Context, path string) (string, error)
	pruneSegments   func(ctx context.Context, keep map[string]uint64) error
	file            string // the database's file name in a backup: <Name>.db
	store           BackupStateStore
	stagingDir      string
	log             *slog.Logger
	// openArchive opens the archive of a configuration: StandaloneBackupConfig.OpenArchive.
	openArchive func(BackupConfig) (*BackupArchive, error)

	mu         sync.Mutex
	st         standaloneState
	cfg        BackupConfig
	archive    *BackupArchive
	configured bool
	closed     bool
	activeID   string
	cancel     context.CancelFunc
	// deleteCancel stops the deletion the scheduler is running. Deleting files
	// does not occupy activeID, so a backup can start meanwhile.
	deleteCancel context.CancelFunc
	lastError    string
	wake         chan struct{}
	stop         chan struct{}
	wg           sync.WaitGroup
}

var _ Backups = (*StandaloneBackups)(nil)

// OpenStandaloneBackups loads the state, or creates it when none was saved,
// and starts the scheduler. A job that a previous process left running is
// marked failed and its workspace is removed. Backups stay disabled until
// ConfigureBackup names a target. The caller closes the result.
func OpenStandaloneBackups(ctx context.Context, cfg StandaloneBackupConfig) (*StandaloneBackups, error) {
	if cfg.Capture == nil || cfg.State == nil || cfg.StagingDir == "" {
		return nil, errors.New("pqlite: standalone backups need Capture, State and StagingDir")
	}
	name := cfg.Name
	if name == "" {
		name = "backup"
	}
	if !standaloneName.MatchString(name) {
		return nil, fmt.Errorf("pqlite: standalone backup name %q: use letters, digits, '.', '_' and '-', at most 64", cfg.Name)
	}
	b := &StandaloneBackups{
		capture: cfg.Capture, capturedIndex: cfg.CapturedIndex, capturedHistory: cfg.CapturedHistory, pruneSegments: cfg.PruneSegments, file: name + ".db", store: cfg.State, stagingDir: cfg.StagingDir, log: cfg.Logger,
		openArchive: cfg.OpenArchive, wake: make(chan struct{}, 1), stop: make(chan struct{}),
	}
	if b.openArchive == nil {
		b.openArchive = NewBackupArchive
	}
	if b.log == nil {
		b.log = slog.Default()
	}
	raw, err := cfg.State.Load(ctx)
	switch {
	case err == nil:
		if err = json.Unmarshal(raw, &b.st); err != nil {
			return nil, fmt.Errorf("pqlite: invalid standalone backup state: %w", err)
		}
		if b.st.Version != standaloneStateVersion || b.st.ClusterID == "" {
			return nil, errors.New("pqlite: unsupported standalone backup state")
		}
	case errors.Is(err, fs.ErrNotExist):
		b.st = standaloneState{Version: standaloneStateVersion, ClusterID: standaloneClusterPrefix + randHex(16)}
	default:
		return nil, err
	}
	next := b.st
	next.Jobs = append([]standaloneJob(nil), b.st.Jobs...)
	now := time.Now().UTC()
	for i := range next.Jobs {
		j := &next.Jobs[i].Job
		if !terminalBackup(j.State) && j.State != "publishing" {
			j.State, j.ErrorClass, j.Error = "failed", "process_restarted", "backup execution interrupted by process restart"
			j.CompletedAt, j.CaptureReleased = now, true
		}
	}
	if err := b.saveLocked(ctx, next); err != nil {
		return nil, err
	}
	for _, entry := range b.st.Jobs {
		if terminalBackup(entry.Job.State) {
			b.cleanupWorkspace(entry.Job.JobID)
		}
	}
	b.wg.Add(1)
	go b.loop()
	return b, nil
}

// standalonePolicy is the policy of cfg. It keeps the fields of the embedded
// backend of the config service, including a zero Limits.CleanupGrace: that is
// why endPublication schedules the deletion of a publication that ended at
// once.
func standalonePolicy(cfg BackupConfig) BackupPolicy {
	p := BackupPolicy{PolicyID: standalonePolicyID, Enabled: cfg.S3 != "" && cfg.Schedule != "", Target: cfg.S3, Endpoint: cfg.Endpoint, Region: cfg.Region, Schedule: cfg.Schedule, Retain: cfg.Retain, MaxDays: cfg.MaxDays, Months: cfg.MonthsKept(), Encryption: cfg.Encryption, KMSKeyID: cfg.KMSKeyID, Limits: BackupLimits{Job: cfg.JobTimeout, Copy: cfg.CopyTimeout, Verify: cfg.VerifyTimeout, Upload: cfg.UploadTimeout, Readback: cfg.ReadbackTimeout}}
	raw, _ := json.Marshal(p)
	p.Hash = digestBytes(raw)
	return p
}

func standaloneSameTarget(p, q BackupPolicy) bool {
	return p.Target == q.Target && p.Endpoint == q.Endpoint && p.Region == q.Region && p.Encryption == q.Encryption && p.KMSKeyID == q.KMSKeyID
}

// saveLocked persists next and, only when that succeeded, makes it the state.
func (b *StandaloneBackups) saveLocked(ctx context.Context, next standaloneState) error {
	raw, err := json.Marshal(next)
	if err != nil {
		return err
	}
	if err = b.store.Save(ctx, raw); err == nil {
		b.st = next
	}
	return err
}

func (b *StandaloneBackups) signal() {
	select {
	case b.wake <- struct{}{}:
	default:
	}
}

// ConfigureBackup sets the target, schedule and retention. The staging
// directory of cfg is ignored in favour of StandaloneBackupConfig.StagingDir.
// A different target while a job is active returns ErrBackupConflict.
func (b *StandaloneBackups) ConfigureBackup(ctx context.Context, cfg BackupConfig) error {
	cfg.StagingDir = b.stagingDir
	cfg, err := NormalizeBackupConfig(cfg)
	if err != nil {
		return err
	}
	// A policy is public. Reject URL forms that could accidentally persist
	// embedded credentials even if a target implementation would accept them.
	for _, raw := range []string{cfg.S3, cfg.Endpoint} {
		u, e := url.Parse(raw)
		if e != nil || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return errors.New("pqlite: backup target must not contain URL credentials, query or fragment")
		}
	}
	var archive *BackupArchive
	if cfg.S3 != "" {
		if archive, err = b.openArchive(cfg); err != nil {
			return fmt.Errorf("pqlite: open backup archive: %w", err)
		}
	}
	p := standalonePolicy(cfg)
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return errClosed
	}
	for _, entry := range b.st.Jobs {
		if !terminalBackup(entry.Job.State) && !standaloneSameTarget(entry.Job.Policy, p) {
			return ErrBackupConflict
		}
	}
	next := b.st
	if next.Policy.Hash != p.Hash {
		p.Revision = next.Policy.Revision + 1
		p.Cursor = next.Policy.Cursor
		p.SkippedSlots = next.Policy.SkippedSlots
		if p.Cursor.IsZero() || next.Policy.Schedule != p.Schedule {
			p.Cursor = time.Now().UTC()
		}
		next.Policy = p
		if err = b.saveLocked(ctx, next); err != nil {
			return err
		}
	}
	b.cfg, b.archive, b.configured = cfg, archive, cfg.S3 != ""
	b.signal()
	return nil
}

// BackupStatus reports the active job, the next scheduled slot, the jobs whose
// deletion is overdue or gave up, and the last error of the scheduler.
func (b *StandaloneBackups) BackupStatus() BackupStatus {
	b.mu.Lock()
	defer b.mu.Unlock()
	s := BackupStatus{LastError: b.lastError}
	now := time.Now()
	for _, entry := range b.st.Jobs {
		switch {
		case entry.Job.Deletion == "deleting" && !now.Before(entry.Job.DeleteAfter):
			s.RetentionOverdue++
		case entry.Job.Deletion == "failed":
			s.CleanupFailed++
		}
		if s.CurrentJob == nil && !terminalBackup(entry.Job.State) {
			j := standaloneCloneJob(entry.Job)
			s.CurrentJob = &j
		}
	}
	if b.configured && b.st.Policy.Enabled {
		s.NextSlot, _ = NextBackupSlot(b.cfg.Schedule, b.st.Policy.Cursor)
	}
	return s
}

func standaloneCloneJob(j BackupJob) BackupJob {
	j.Manifest = append(json.RawMessage(nil), j.Manifest...)
	j.IdempotencyKey = ""
	return j
}

// StartBackup enqueues a manual backup. A key that an unexpired job already
// used returns that job. A job that is running, or a full job list, returns
// ErrBackupQueueFull; no target returns ErrBackupDisabled.
func (b *StandaloneBackups) StartBackup(ctx context.Context, key string) (BackupJob, error) {
	if len(key) > 256 || strings.TrimSpace(key) != key || key == "" {
		return BackupJob{}, ErrBackupIdempotency
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.enqueueLocked(ctx, key, "manual", time.Time{}, 0, time.Now().UTC())
}

// enqueueLocked admits a job and starts it. A scheduled job moves the cursor
// to its slot, in the same save, and counts the skipped slots it stands for.
func (b *StandaloneBackups) enqueueLocked(ctx context.Context, key, kind string, slot time.Time, skipped uint64, now time.Time) (BackupJob, error) {
	if b.closed {
		return BackupJob{}, errClosed
	}
	for _, entry := range b.st.Jobs {
		if key != "" && entry.Key == key && now.Before(entry.Job.EnqueuedAt.Add(time.Duration(entry.Job.Policy.MaxDays)*24*time.Hour)) {
			return standaloneCloneJob(entry.Job), nil
		}
	}
	if !b.configured {
		return BackupJob{}, ErrBackupDisabled
	}
	for _, entry := range b.st.Jobs {
		if !terminalBackup(entry.Job.State) {
			return BackupJob{}, ErrBackupQueueFull
		}
	}
	// Expired reservations can be compacted. Unexpired reservations are never
	// sacrificed to make room: admission is bounded instead.
	next := b.st
	next.Jobs = make([]standaloneJob, 0, len(b.st.Jobs)+1)
	for _, entry := range b.st.Jobs {
		if !terminalBackup(entry.Job.State) || entry.Job.Deletion == "deleting" || now.Before(entry.Job.EnqueuedAt.Add(time.Duration(entry.Job.Policy.MaxDays)*24*time.Hour)) {
			next.Jobs = append(next.Jobs, entry)
		}
	}
	if b.activeID != "" || len(next.Jobs) >= standaloneJobLimit {
		return BackupJob{}, ErrBackupQueueFull
	}
	id := standaloneJobPrefix + randHex(16)
	p := b.st.Policy
	timeout := b.cfg.JobTimeout
	if timeout <= 0 {
		timeout = 30 * time.Minute
	}
	j := BackupJob{JobID: id, ClusterID: b.st.ClusterID, PolicyID: p.PolicyID, Kind: kind, Slot: slot, State: "queued", Generation: 1, AttemptGeneration: 1, WorkerNodeID: standaloneWorkerNodeID, EnqueuedAt: now, Deadline: now.Add(timeout), Policy: p, StatusURL: "/backups/" + id, RequestHash: p.Hash, SkippedSlots: skipped}
	next.Jobs = append(next.Jobs, standaloneJob{Job: j, Key: key})
	if kind == "scheduled" {
		// The job carries the slots skipped before it, as in a cluster; the
		// policy counter starts over.
		next.Jobs[len(next.Jobs)-1].Job.SkippedSlots += p.SkippedSlots
		next.Policy.Cursor = slot
		next.Policy.SkippedSlots = 0
	}
	if err := b.saveLocked(ctx, next); err != nil {
		return BackupJob{}, err
	}
	b.startLocked(j, b.cfg, b.archive)
	return standaloneCloneJob(j), nil
}

// BackupJob reads one job.
func (b *StandaloneBackups) BackupJob(_ context.Context, id string) (BackupJob, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, entry := range b.st.Jobs {
		if entry.Job.JobID == id {
			return standaloneCloneJob(entry.Job), nil
		}
	}
	return BackupJob{}, ErrBackupNotFound
}

// BackupJobs lists every retained job newest first, without manifests.
func (b *StandaloneBackups) BackupJobs(context.Context) ([]BackupJob, error) {
	b.mu.Lock()
	out := make([]BackupJob, 0, len(b.st.Jobs))
	for _, entry := range b.st.Jobs {
		j := standaloneCloneJob(entry.Job)
		j.Manifest = nil
		out = append(out, j)
	}
	b.mu.Unlock()
	sort.SliceStable(out, func(i, k int) bool { return out[i].EnqueuedAt.After(out[k].EnqueuedAt) })
	return out, nil
}

// CancelBackup cancels a job that has not ended. A job that is publishing can
// no longer publish, and the scheduler deletes whatever it wrote. A complete
// job returns ErrBackupPublication.
func (b *StandaloneBackups) CancelBackup(ctx context.Context, id string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	for i, entry := range b.st.Jobs {
		if entry.Job.JobID != id {
			continue
		}
		if entry.Job.State == "complete" {
			return ErrBackupPublication
		}
		if terminalBackup(entry.Job.State) {
			return nil
		}
		next := b.st
		next.Jobs = append([]standaloneJob(nil), b.st.Jobs...)
		j := &next.Jobs[i].Job
		if j.State == "publishing" {
			// complete() needs a publishing record, so the manifest can no longer
			// be accepted; the scheduler deletes whatever was written.
			*j = endPublication(*j, "cancelled", "cancelled", "cancelled during publication; its files are deleted", time.Now().UTC())
		} else {
			j.State, j.ErrorClass, j.CompletedAt = "cancelled", "cancelled", time.Now().UTC()
			j.Generation++
		}
		if err := b.saveLocked(ctx, next); err != nil {
			return err
		}
		// Persist first, then interrupt external work. The publication callback
		// uses this same mutex, so an accepted cancellation cannot publish.
		if b.activeID == id && b.cancel != nil {
			b.cancel()
		}
		b.signal()
		return nil
	}
	return ErrBackupNotFound
}

// BackupCatalog lists the manifests in the archive, newest first.
func (b *StandaloneBackups) BackupCatalog(ctx context.Context) ([]Manifest, error) {
	b.mu.Lock()
	archive, closed := b.archive, b.closed
	b.mu.Unlock()
	if closed {
		return nil, errClosed
	}
	if archive == nil {
		return nil, ErrBackupDisabled
	}
	catalog, err := archive.Catalog(ctx)
	if err != nil {
		return nil, fmt.Errorf("pqlite: backup catalog unavailable: %w", err)
	}
	return catalog, nil
}

// Close stops the scheduler and the running job, and waits for them. It is
// safe to call more than once.
func (b *StandaloneBackups) Close() error {
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return nil
	}
	b.closed = true
	close(b.stop)
	if b.cancel != nil {
		b.cancel()
	}
	if b.deleteCancel != nil {
		b.deleteCancel()
	}
	b.mu.Unlock()
	b.wg.Wait()
	return nil
}
