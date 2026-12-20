package backup

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"
)

// Policy is the immutable, non-secret execution policy saved with a job.
type Policy struct {
	PolicyID     string    `json:"policy_id"`
	Revision     uint64    `json:"revision"`
	Enabled      bool      `json:"enabled"`
	Schedule     string    `json:"schedule"`
	Target       string    `json:"target"`
	Endpoint     string    `json:"endpoint"`
	Region       string    `json:"region"`
	Encryption   string    `json:"encryption,omitempty"`
	KMSKeyID     string    `json:"kms_key_id,omitempty"`
	Hash         string    `json:"hash"`
	Cursor       time.Time `json:"slot_cursor"`
	SkippedSlots uint64    `json:"skipped_slots,omitempty"`
	Retain       int       `json:"retain"`
	MaxDays      int       `json:"max_days"`
	Months       int       `json:"months,omitempty"` // monthly backups kept beyond MaxDays; 0 keeps none
	Limits       Limits    `json:"limits"`
}

// Limits bounds every phase and the total durable job lifetime.
type Limits struct {
	MaxAttempts   int           `json:"max_attempts"`
	Job           time.Duration `json:"job"`
	Catchup       time.Duration `json:"catchup"`
	Copy          time.Duration `json:"copy"`
	Verify        time.Duration `json:"verify"`
	Upload        time.Duration `json:"upload"`
	Readback      time.Duration `json:"readback"`
	Lease         time.Duration `json:"lease"`
	Heartbeat     time.Duration `json:"heartbeat"`
	CleanupGrace  time.Duration `json:"cleanup_grace"`
	ScratchBytes  int64         `json:"scratch_bytes"`
	ControlBytes  int           `json:"control_bytes"`
	ManifestBytes int           `json:"manifest_bytes"`
}

// Job is a replicated execution record. Idempotency keys remain reserved
// for MaxDays after enqueue; publication approval cannot be cancelled.
type Job struct {
	JobID               string          `json:"job_id"`
	ClusterID           string          `json:"cluster_id"`
	PolicyID            string          `json:"policy_id"`
	Slot                time.Time       `json:"slot,omitempty"`
	Kind                string          `json:"kind"`
	State               string          `json:"state"`
	Generation          uint64          `json:"generation"`
	AttemptGeneration   uint64          `json:"attempt_generation,omitempty"`
	WorkerNodeID        string          `json:"worker_node_id,omitempty"`
	MinimumIndex        uint64          `json:"minimum_index,omitempty"`
	AssignmentIndex     uint64          `json:"assignment_index,omitempty"`
	CapturedIndex       uint64          `json:"captured_index,omitempty"`
	CapturedAt          time.Time       `json:"captured_at,omitempty"`
	ExpiresAt           time.Time       `json:"expires_at,omitempty"`
	EnqueuedAt          time.Time       `json:"enqueued_at"`
	Deadline            time.Time       `json:"deadline"`
	LeaseDeadline       time.Time       `json:"lease_deadline,omitempty"`
	PhaseDeadline       time.Time       `json:"phase_deadline,omitempty"`
	LocalVerifiedAt     time.Time       `json:"local_verified_at,omitempty"`
	RemoteVerifiedAt    time.Time       `json:"remote_verified_at,omitempty"`
	RemoteVerifiedTerm  uint64          `json:"remote_verified_term,omitempty"`
	CompletedAt         time.Time       `json:"completed_at,omitempty"`
	RetryAt             time.Time       `json:"retry_at,omitempty"`
	ErrorClass          string          `json:"error_class,omitempty"`
	Error               string          `json:"error,omitempty"`
	StatusURL           string          `json:"status_url"`
	Policy              Policy          `json:"policy"`
	IdempotencyKey      string          `json:"-"`
	RequestHash         string          `json:"request_hash,omitempty"`
	Manifest            json.RawMessage `json:"manifest,omitempty"`
	ManifestDigest      string          `json:"manifest_digest,omitempty"`
	ManifestVersion     string          `json:"manifest_version,omitempty"`
	VerifyWorker        string          `json:"verify_worker,omitempty"`
	PublicationResolved bool            `json:"publication_resolved,omitempty"`
	Quarantined         bool            `json:"quarantined,omitempty"`
	CaptureReleased     bool            `json:"capture_released"`
	StagedBytes         int64           `json:"staged_bytes,omitempty"`
	ReadbackBytes       int64           `json:"readback_bytes,omitempty"`
	Deletion            string          `json:"deletion,omitempty"`
	DeletionChecks      uint64          `json:"deletion_checks,omitempty"`
	CleanupWorker       string          `json:"cleanup_worker,omitempty"`
	DeleteAfter         time.Time       `json:"delete_after,omitempty"`
	DeletedAt           time.Time       `json:"deleted_at,omitempty"`
	SkippedSlots        uint64          `json:"skipped_slots,omitempty"`
	// Retention cleanup progress. CleanupFailures counts failed attempts since
	// the last success, CleanupError is the latest failure, and CleanupRetryAt
	// is when the leader tries again. A job failing for a day gets Deletion
	// "failed" and is not retried.
	CleanupFailures     uint64    `json:"cleanup_failures,omitempty"`
	CleanupError        string    `json:"cleanup_error,omitempty"`
	CleanupFailingSince time.Time `json:"cleanup_failing_since,omitempty"`
	CleanupRetryAt      time.Time `json:"cleanup_retry_at,omitempty"`
	// Purge is set by DeleteBackup: the record is removed once the files are
	// deleted, or as soon as deleting them fails.
	Purge bool `json:"purge,omitempty"`
}

// Deletion answers DeleteBackup.
type Deletion struct {
	JobID string `json:"job_id"`
	// Cancelled is set when the job was still active and was cancelled
	// instead; its record stays and its files are deleted after the grace.
	Cancelled bool `json:"cancelled,omitempty"`
	// Removed is set when the record is gone. FilesDeleted says whether the
	// job's files were deleted from the store first; when not, Error says
	// why and Store names the bucket and prefix that may still hold them.
	Removed      bool   `json:"removed,omitempty"`
	FilesDeleted bool   `json:"files_deleted,omitempty"`
	Store        string `json:"store,omitempty"`
	Error        string `json:"error,omitempty"`
	// Pending is set when the files are still being deleted; the record is
	// removed when that ends.
	Pending bool `json:"pending,omitempty"`
}

// Status distinguishes staged bytes, remote verification and catalog completion.
type Status struct {
	CurrentJob       *Job      `json:"current_job,omitempty"`
	NextSlot         time.Time `json:"next_slot,omitempty"`
	RetentionOverdue int       `json:"retention_overdue"`
	// CleanupFailed counts jobs whose files could not be deleted for a day;
	// they are no longer retried and wait for an operator to delete them.
	CleanupFailed int    `json:"cleanup_failed"`
	LastError     string `json:"last_error,omitempty"`
}

// Errors of the backup lifecycle.
var (
	ErrDisabled    = errors.New("pqlite: coordinated backup disabled")
	ErrNotFound    = errors.New("pqlite: backup job not found")
	ErrIdempotency = errors.New("pqlite: idempotency key conflicts with another request")
	ErrQueueFull   = errors.New("pqlite: backup queue full")
	ErrConflict    = errors.New("pqlite: backup generation or state conflict")
	ErrPublication = errors.New("pqlite: backup publication already approved")
	ErrTooLarge    = errors.New("pqlite: backup metadata exceeds admission limit")
	// ErrNoTarget is returned by Backup and the backup admin routes when neither Backup.Dir nor Backup.S3 is set.
	ErrNoTarget = errors.New("pqlite: no backup target configured")
)

// DeleteWait bounds how long DeleteBackup waits for the outcome.
const DeleteWait = 30 * time.Second

// Terminal reports whether a job state is an end state.
func Terminal(s string) bool { return s == "complete" || s == "failed" || s == "cancelled" }

// DigestBytes is the SHA-256 of b as hex.
func DigestBytes(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }

// PublicationDeadline bounds a job whose files are uploaded and verified: it
// gets the job time limit again from remote verification, and never less than
// its total deadline. Without a bound a publication that can never finish, for
// example after losing access to its bucket, would block every new backup until
// the manifest expiry, at least MaxDays later.
func PublicationDeadline(j Job) time.Time {
	start := j.RemoteVerifiedAt
	if start.IsZero() {
		start = j.EnqueuedAt
	}
	d := start.Add(j.Policy.Limits.Job)
	if j.Deadline.After(d) {
		d = j.Deadline
	}
	return d
}

// EndPublication ends a publishing job and schedules deletion of every object
// under its attempt prefix, including a manifest that may already have been
// written. The catalog lists only completed job records, so no catalog entry
// can point at the deleted files, and the periodic deletion recheck removes a
// manifest that a deposed leader writes late.
func EndPublication(j Job, state, class, msg string, now time.Time) Job {
	next := j
	next.State = state
	next.PublicationResolved = true
	next.CaptureReleased = true
	next.CompletedAt = now
	next.ErrorClass = class
	next.Error = msg
	next.Deletion = "deleting"
	next.DeleteAfter = now.Add(j.Policy.Limits.CleanupGrace)
	return next
}

// Retention cleanup retries a failing job after CleanupRetry, doubling
// up to CleanupRetryMax, and gives up after CleanupGiveUp.
const (
	CleanupRetry    = time.Minute
	CleanupRetryMax = time.Hour
	CleanupGiveUp   = 24 * time.Hour
)

// StoreName names the bucket that endpoint, target and region address.
func StoreName(endpoint, target, region string) string {
	b, err := S3BucketOf(endpoint, target, region)
	if err != nil {
		return "endpoint " + endpoint + " target " + target
	}
	return b.String()
}
