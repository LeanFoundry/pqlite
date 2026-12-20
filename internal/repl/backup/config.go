package backup

import (
	"fmt"
	"net/url"
	"strings"
	"time"
)

// The defaults of Config.
const (
	DefaultRetain = 28
	// DefaultStreamInterval is Config.StreamInterval that SQLRAFT_BACKUP_S3 gets from the environment.
	DefaultStreamInterval = time.Minute
	// DefaultS3Region is the region of an S3 target that names none.
	DefaultS3Region = defaultRegion
)

// Config is the SQLRAFT_BACKUP_* group.
type Config struct {
	Dir             string
	S3              string
	Endpoint        string
	Region          string
	AccessKey       string
	SecretKey       string
	SessionToken    string
	CAFile          string
	Encryption      string
	KMSKeyID        string
	Schedule        string // five-field cron in UTC; empty disables scheduled admission
	StagingDir      string // persistent node-local storage, never the live database directory
	Retain          int
	MaxDays         int
	Months          int // UTC calendar months, counting the current one, that keep their newest backup beyond MaxDays; 0 is the default 12, negative keeps none
	MaxAttempts     int
	JobTimeout      time.Duration
	CatchupTimeout  time.Duration
	CopyTimeout     time.Duration
	VerifyTimeout   time.Duration
	UploadTimeout   time.Duration
	ReadbackTimeout time.Duration
	Lease           time.Duration
	Heartbeat       time.Duration
	CleanupGrace    time.Duration
	ScratchBytes    int64
	ControlBytes    int
	ManifestBytes   int
	// StreamInterval is how often a one-node server puts its new changes to the S3 target as a segment
	// (SQLRAFT_S3_STREAM_INTERVAL); 0 does not stream. ConfigFromEnv sets DefaultStreamInterval when S3 is set.
	StreamInterval time.Duration
}

// DefaultsAndValidate fills the zero fields of b with the defaults and validates the result.
func (b *Config) DefaultsAndValidate() error {
	if b.Dir != "" && b.S3 != "" {
		return fmt.Errorf("pqlite: Backup.Dir and Backup.S3 are mutually exclusive")
	}
	if b.StreamInterval < 0 {
		return fmt.Errorf("pqlite: the S3 stream interval must not be negative")
	}
	if b.Retain == 0 {
		b.Retain = DefaultRetain
	}
	if b.Region == "" {
		b.Region = DefaultS3Region
	}
	if b.MaxDays == 0 {
		b.MaxDays = 14
	}
	if b.Months == 0 {
		b.Months = 12
	}
	if b.MaxAttempts == 0 {
		b.MaxAttempts = 5
	}
	defaults := []struct {
		p *time.Duration
		d time.Duration
	}{
		{&b.JobTimeout, time.Hour}, {&b.CatchupTimeout, time.Minute}, {&b.CopyTimeout, 30 * time.Second},
		{&b.VerifyTimeout, 2 * time.Minute}, {&b.UploadTimeout, 10 * time.Minute}, {&b.ReadbackTimeout, 10 * time.Minute},
		{&b.Lease, 2 * time.Minute}, {&b.Heartbeat, 10 * time.Second}, {&b.CleanupGrace, time.Hour},
	}
	for _, v := range defaults {
		if *v.p == 0 {
			*v.p = v.d
		}
		if *v.p <= 0 {
			return fmt.Errorf("pqlite: backup deadlines must be positive")
		}
	}
	if b.ScratchBytes == 0 {
		b.ScratchBytes = 64 << 30
	}
	if b.ControlBytes == 0 {
		b.ControlBytes = 1 << 20
	}
	if b.ManifestBytes == 0 {
		b.ManifestBytes = 512 << 10
	}
	if b.MaxDays < 1 || b.MaxDays > 36500 || b.Months > 1200 || b.Retain < 1 || b.MaxAttempts < 1 || b.MaxAttempts > 100 || b.ScratchBytes < 1 || b.ManifestBytes < 1024 || b.ManifestBytes > 512<<10 || b.ControlBytes < b.ManifestBytes+4096 || b.ControlBytes > 1<<20 {
		return fmt.Errorf("pqlite: invalid backup retention, attempt, scratch or metadata limits")
	}
	if b.Lease < b.CopyTimeout+30*time.Second || b.Heartbeat*3 >= b.Lease {
		return fmt.Errorf("pqlite: backup lease must cover copy plus 30s and three heartbeats")
	}
	if b.CleanupGrace <= b.UploadTimeout || b.CleanupGrace <= b.ReadbackTimeout || b.CleanupGrace <= b.Lease {
		return fmt.Errorf("pqlite: backup cleanup grace must exceed every outstanding request deadline")
	}
	switch strings.ToLower(strings.TrimSpace(b.Encryption)) {
	case "", "none", "sse-s3", "aes256":
	case "sse-kms", "aws:kms":
		if b.KMSKeyID == "" {
			return fmt.Errorf("pqlite: backup KMS encryption requires a key ID")
		}
	default:
		return fmt.Errorf("pqlite: unsupported backup encryption")
	}
	if b.Schedule != "" {
		if _, err := ParseSchedule(b.Schedule); err != nil {
			return fmt.Errorf("pqlite: backup schedule: %w", err)
		}
	}
	if b.S3 == "" {
		return nil
	}
	u, err := url.Parse(b.S3)
	if err != nil || u.Scheme != "s3" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || strings.Contains(u.Path, "..") {
		return fmt.Errorf("pqlite: invalid backup S3 target")
	}
	e, err := url.Parse(b.Endpoint)
	if err != nil || e.Host == "" || (e.Scheme != "https" && e.Scheme != "http") || e.User != nil || e.RawQuery != "" || e.Fragment != "" || e.Path != "" && e.Path != "/" {
		return fmt.Errorf("pqlite: invalid backup endpoint")
	}
	if b.AccessKey == "" || b.SecretKey == "" {
		return fmt.Errorf("pqlite: backup S3 requires credentials")
	}
	return nil
}

// MonthsKept is the number of monthly backups the config keeps: 0 for none.
func (b Config) MonthsKept() int { return max(b.Months, 0) }

// Options is the S3 target of the config, as backup.S3 takes it.
func (b Config) Options() Options {
	return Options{URL: b.S3, Endpoint: b.Endpoint, Region: b.Region, AccessKey: b.AccessKey, SecretKey: b.SecretKey,
		SessionToken: b.SessionToken, CAFile: b.CAFile, Encryption: b.Encryption, KMSKeyID: b.KMSKeyID}
}
