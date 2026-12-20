// Package backup holds the backup targets, manifests, retention, schedule
// and dump format of sqlraft. A backup is a set of files plus a manifest.json
// that is written last, so a backup without a manifest is never listed.
package backup

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/LeanFoundry/pqlite/replication/engine"
)

const (
	// ManifestName is the manifest object of a backup, written last.
	ManifestName = "manifest.json"
	// ExtraPrefix is the directory of application files inside a backup or a dump.
	ExtraPrefix = "extra/"
	// IDPrefix starts every backup identifier and every backup directory name.
	IDPrefix = "bk-"

	tmpSuffix = ".tmp"
)

// ErrChecksum is wrapped by every hash mismatch.
var ErrChecksum = errors.New("backup: checksum mismatch")

// Manifest describes one backup. Its JSON form is manifest.json.
type Manifest struct {
	BackupID         string                         `json:"backup_id"`
	ClusterID        string                         `json:"cluster_id"`
	AppliedIndex     uint64                         `json:"applied_index"`
	History          string                         `json:"history,omitempty"` // the change log history of a stream base: its segments follow it
	Files            []ManifestFile                 `json:"files"`
	CreatedAt        time.Time                      `json:"created_at"`
	App              json.RawMessage                `json:"app"`
	Version          int                            `json:"format_version,omitempty"`
	JobID            string                         `json:"job_id,omitempty"`
	Generation       uint64                         `json:"generation,omitempty"`
	WorkerNodeID     string                         `json:"worker_node_id,omitempty"`
	CapturedAt       time.Time                      `json:"captured_at,omitempty"`
	ExpiresAt        time.Time                      `json:"expires_at,omitempty"`
	PolicyHash       string                         `json:"policy_hash,omitempty"`
	Databases        []DatabaseSpec                 `json:"databases,omitempty"`
	InternalDatabase string                         `json:"internal_database,omitempty"`
	Verification     map[string]engine.Verification `json:"verification,omitempty"`
}

type ManifestFile struct {
	Database  string `json:"database,omitempty"`
	Engine    string `json:"engine,omitempty"`
	Name      string `json:"name"`
	SHA256    string `json:"sha256"`
	Role      string `json:"role,omitempty"`
	Size      int64  `json:"size,omitempty"`
	ObjectKey string `json:"object_key,omitempty"`
	VersionID string `json:"version_id,omitempty"`
}

// DatabaseSpec identifies a database captured in a coordinated backup.
type DatabaseSpec struct {
	Name   string `json:"name"`
	Engine string `json:"engine"`
}

// Object describes one object at a coordinated target prefix.
type Object struct {
	Name      string
	Key       string
	Size      int64
	SHA256    string
	VersionID string
}

// CoordinatedTarget publishes an already captured attempt without coupling
// capture and publication to one process. URL in Options is the exact attempt
// prefix; implementations must not scan or write outside that prefix.
type CoordinatedTarget interface {
	PutFile(ctx context.Context, name string, r io.Reader, size int64) (Object, error)
	OpenFile(ctx context.Context, name, version string) (io.ReadCloser, error)
	Publish(ctx context.Context, raw []byte) (Object, error)
	ReadManifest(ctx context.Context) ([]byte, Object, error)
	ListObjects(ctx context.Context) ([]Object, error)
	DeleteObjects(ctx context.Context, objects []Object) error
	AbortMultipart(ctx context.Context) error
}

// Target is a place that holds backups.
type Target interface {
	// Create starts a backup. Files are invisible until Commit writes the manifest.
	Create(ctx context.Context, backupID string) (Writer, error)
	// List returns the complete backups, newest first.
	List(ctx context.Context) ([]Manifest, error)
	// Open reads one file of a backup; manifest.json is a valid name.
	Open(ctx context.Context, backupID, name string) (io.ReadCloser, error)
	// Delete removes a backup, its manifest first. A missing backup is not an error.
	Delete(ctx context.Context, backupID string) error
	// Free reports the free bytes of the volume; ok is false for targets
	// that have no volume.
	Free(ctx context.Context) (freeBytes uint64, ok bool)
}

// Writer writes one backup.
type Writer interface {
	// Put stores one file and returns the hex SHA-256 of its content.
	Put(ctx context.Context, name string, r io.Reader) (sha256hex string, err error)
	// Commit writes the manifest, after every file. Manifest files whose
	// hash is empty take the hash computed by Put; a file that was never
	// put or whose hash differs makes Commit fail.
	Commit(ctx context.Context, m Manifest) error
	// Abort discards everything written so far.
	Abort(ctx context.Context) error
}

// FileLister is implemented by targets that can list the files of a backup,
// including the extra files that the manifest does not name. The manifest is
// not part of the result.
type FileLister interface {
	Files(ctx context.Context, backupID string) ([]string, error)
}

// Cleaner is implemented by targets that keep incomplete backups around.
type Cleaner interface {
	// Clean removes backups that have no manifest and no writer in this process.
	Clean(ctx context.Context) error
}

// NewID returns the backup identifier for t, such as bk-20261016T060000Z.
func NewID(t time.Time) string {
	return IDPrefix + t.UTC().Format("20060102T150405Z")
}

// EncodeManifest returns the bytes written as manifest.json.
func EncodeManifest(m Manifest) ([]byte, error) {
	if len(bytes.TrimSpace(m.App)) == 0 {
		m.App = json.RawMessage("{}")
	}
	if m.Files == nil {
		m.Files = []ManifestFile{}
	}
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("backup: encode manifest: %w", err)
	}
	return append(b, '\n'), nil
}

// DecodeManifest parses and validates a manifest.json.
func DecodeManifest(b []byte) (Manifest, error) {
	var m Manifest
	if err := json.Unmarshal(b, &m); err != nil {
		return Manifest{}, fmt.Errorf("backup: decode manifest: %w", err)
	}
	if m.BackupID == "" {
		return Manifest{}, errors.New("backup: manifest has no backup_id")
	}
	if m.Version != 0 && m.Version != 1 && m.Version != 2 {
		return Manifest{}, fmt.Errorf("backup: unsupported manifest format_version %d", m.Version)
	}
	seen := make(map[string]struct{}, len(m.Files))
	for _, f := range m.Files {
		if err := validPutName(f.Name); err != nil {
			return Manifest{}, err
		}
		if _, ok := seen[f.Name]; ok {
			return Manifest{}, fmt.Errorf("backup: duplicate file %q", f.Name)
		}
		seen[f.Name] = struct{}{}
		if m.Version == 2 {
			if f.SHA256 == "" || len(f.SHA256) != sha256.Size*2 {
				return Manifest{}, fmt.Errorf("backup: invalid hash for %q", f.Name)
			}
			if _, err := hex.DecodeString(f.SHA256); err != nil {
				return Manifest{}, fmt.Errorf("backup: invalid hash for %q: %w", f.Name, err)
			}
			if f.Size < 0 {
				return Manifest{}, fmt.Errorf("backup: negative size for %q", f.Name)
			}
			if f.Role != "database" && f.Role != "extra" {
				return Manifest{}, fmt.Errorf("backup: invalid role %q", f.Role)
			}
			if f.Role == "database" && (f.Database == "" || f.Engine == "") {
				return Manifest{}, fmt.Errorf("backup: database file %q lacks identity", f.Name)
			}
		}
		if f.ObjectKey != "" && validName(f.ObjectKey) != nil {
			return Manifest{}, fmt.Errorf("backup: invalid object key %q", f.ObjectKey)
		}
	}
	if m.Version == 2 {
		if m.JobID == "" {
			return Manifest{}, errors.New("backup: v2 manifest has no job_id")
		}
		if m.CapturedAt.IsZero() {
			return Manifest{}, errors.New("backup: v2 manifest has no captured_at")
		}
		if len(m.Databases) == 0 {
			return Manifest{}, errors.New("backup: v2 manifest has no databases")
		}
		if m.InternalDatabase == "" {
			return Manifest{}, errors.New("backup: v2 manifest has no internal_database")
		}
	}
	return m, nil
}

// dirName is the directory (or key segment) that holds backup id.
func dirName(id string) string {
	if strings.HasPrefix(id, IDPrefix) {
		return id
	}
	return IDPrefix + id
}

func validID(id string) error {
	if id == "" || id == "." || id == ".." || strings.ContainsAny(id, "/\\\x00") {
		return fmt.Errorf("backup: invalid backup id %q", id)
	}
	return nil
}

// validName checks a relative slash path inside a backup.
func validName(name string) error {
	if name == "" || strings.ContainsAny(name, "\\\x00") || path.Clean(name) != name ||
		strings.HasPrefix(name, "/") || name == "." || name == ".." || strings.HasPrefix(name, "../") {
		return fmt.Errorf("backup: invalid file name %q", name)
	}
	if strings.HasSuffix(name, tmpSuffix) {
		return fmt.Errorf("backup: file name %q uses the reserved %s suffix", name, tmpSuffix)
	}
	return nil
}

// validPutName additionally reserves the manifest.
func validPutName(name string) error {
	if err := validName(name); err != nil {
		return err
	}
	if name == ManifestName {
		return fmt.Errorf("backup: %s is written by Commit", ManifestName)
	}
	return nil
}

// ctxReader fails reads once ctx is done.
type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}

// hashing reads r through a SHA-256.
type hashing struct {
	r io.Reader
	h hash.Hash
}

func newHashing(ctx context.Context, r io.Reader) *hashing {
	return &hashing{r: ctxReader{ctx, r}, h: sha256.New()}
}

func (h *hashing) Read(p []byte) (int, error) {
	n, err := h.r.Read(p)
	h.h.Write(p[:n])
	return n, err
}

func (h *hashing) sum() string { return hex.EncodeToString(h.h.Sum(nil)) }

// sumTracker records the hash of each put file and checks a manifest against them.
type sumTracker map[string]string

// seal fills empty hashes of m and verifies the others.
func (s sumTracker) seal(m Manifest) (Manifest, error) {
	files := make([]ManifestFile, len(m.Files))
	copy(files, m.Files)
	for i, f := range files {
		if err := validPutName(f.Name); err != nil {
			return m, err
		}
		got, ok := s[f.Name]
		if !ok {
			return m, fmt.Errorf("backup: manifest names %q, which was never put", f.Name)
		}
		if f.SHA256 == "" {
			files[i].SHA256 = got
		} else if f.SHA256 != got {
			return m, fmt.Errorf("%w: manifest hash of %q differs from the stored content", ErrChecksum, f.Name)
		}
	}
	m.Files = files
	return m, nil
}

// Verify reads every file of m from t and compares its SHA-256.
func Verify(ctx context.Context, t Target, m Manifest) error {
	for _, f := range m.Files {
		if err := validName(f.Name); err != nil {
			return err
		}
		rc, err := t.Open(ctx, m.BackupID, f.Name)
		if err != nil {
			return fmt.Errorf("backup: verify %s: %w", f.Name, err)
		}
		h := newHashing(ctx, rc)
		_, err = io.Copy(io.Discard, h)
		rc.Close()
		if err != nil {
			return fmt.Errorf("backup: verify %s: %w", f.Name, err)
		}
		if h.sum() != strings.ToLower(f.SHA256) {
			return fmt.Errorf("%w: %s in %s", ErrChecksum, f.Name, m.BackupID)
		}
	}
	return nil
}

// Prune deletes all but the newest retain complete backups and lets the
// target drop incomplete ones. A retain below one is an error, so a bad
// setting cannot delete every backup. Failures on single backups do not stop
// the pass and are returned joined.
func Prune(ctx context.Context, t Target, retain int) error {
	if retain < 1 {
		return fmt.Errorf("backup: retain must be at least 1, got %d", retain)
	}
	all, err := t.List(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for i := retain; i < len(all); i++ {
		if err := t.Delete(ctx, all[i].BackupID); err != nil {
			errs = append(errs, err)
		}
	}
	if c, ok := t.(Cleaner); ok {
		if err := c.Clean(ctx); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// sortNewestFirst orders manifests by creation time, then identifier.
func sortNewestFirst(ms []Manifest) {
	slices.SortFunc(ms, func(a, b Manifest) int {
		if c := b.CreatedAt.Compare(a.CreatedAt); c != 0 {
			return c
		}
		return strings.Compare(b.BackupID, a.BackupID)
	})
}
