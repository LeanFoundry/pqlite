package backup

import (
	"strings"
	"testing"
	"time"
)

func TestDefaultsAndValidate(t *testing.T) {
	var c Config
	if err := c.DefaultsAndValidate(); err != nil {
		t.Fatal(err)
	}
	if c.Retain != DefaultRetain || c.Region != DefaultS3Region || c.MaxDays != 14 || c.Months != 12 || c.MaxAttempts != 5 || c.JobTimeout != time.Hour || c.CleanupGrace != time.Hour {
		t.Fatalf("defaults: %+v", c)
	}
	if got := (Config{Months: -1}).MonthsKept(); got != 0 {
		t.Errorf("MonthsKept of -1 = %d, want 0", got)
	}
	if got := (Config{Months: 7}).MonthsKept(); got != 7 {
		t.Errorf("MonthsKept of 7 = %d", got)
	}
	for name, mut := range map[string]func(*Config){
		"dir and s3":        func(c *Config) { c.Dir, c.S3 = "/d", "s3://b/p" },
		"negative deadline": func(c *Config) { c.CopyTimeout = -time.Second },
		"too many months":   func(c *Config) { c.Months = 1201 },
		"bad schedule":      func(c *Config) { c.Schedule = "every day" },
		"kms without key":   func(c *Config) { c.Encryption = "sse-kms" },
		"s3 without keys":   func(c *Config) { c.S3, c.Endpoint = "s3://b/p", "https://s3.example" },
		"s3 with a query": func(c *Config) {
			c.S3, c.Endpoint, c.AccessKey, c.SecretKey = "s3://b/p?x=1", "https://s3.example", "a", "s"
		},
		"lease too short": func(c *Config) { c.Lease = 45 * time.Second },
	} {
		var c Config
		mut(&c)
		if err := c.DefaultsAndValidate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	ok := Config{S3: "s3://b/p", Endpoint: "https://s3.example", AccessKey: "a", SecretKey: "s", Schedule: "0 0 * * *"}
	if err := ok.DefaultsAndValidate(); err != nil {
		t.Errorf("a valid S3 target: %v", err)
	}
}

// A publication gets the job time limit again from remote verification, and never ends before the job's deadline.
func TestPublicationDeadlineAndEnd(t *testing.T) {
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	j := Job{State: "publishing", EnqueuedAt: t0, Deadline: t0.Add(time.Hour), Policy: Policy{Limits: Limits{Job: 30 * time.Minute, CleanupGrace: time.Hour}}}
	if got := PublicationDeadline(j); !got.Equal(t0.Add(time.Hour)) {
		t.Errorf("deadline before verification = %s, want the job deadline", got)
	}
	j.RemoteVerifiedAt = t0.Add(50 * time.Minute)
	if got := PublicationDeadline(j); !got.Equal(t0.Add(80 * time.Minute)) {
		t.Errorf("deadline after verification = %s, want verification plus the job limit", got)
	}
	now := t0.Add(2 * time.Hour)
	e := EndPublication(j, "failed", "publication_deadline", "late", now)
	if e.State != "failed" || e.ErrorClass != "publication_deadline" || e.Error != "late" || !e.PublicationResolved || !e.CaptureReleased ||
		e.Deletion != "deleting" || !e.DeleteAfter.Equal(now.Add(time.Hour)) || !e.CompletedAt.Equal(now) {
		t.Errorf("ended job: %+v", e)
	}
	if j.State != "publishing" {
		t.Error("EndPublication changed its argument")
	}
	for state, want := range map[string]bool{"complete": true, "failed": true, "cancelled": true, "publishing": false, "queued": false} {
		if Terminal(state) != want {
			t.Errorf("Terminal(%q) = %v", state, !want)
		}
	}
	if got := StoreName("https://s3.example.com", "s3://bucket/p", "us-east-1"); !strings.Contains(got, "bucket") {
		t.Errorf("StoreName = %q", got)
	}
	if got := StoreName("http://[bad", "s3://bucket/p", ""); !strings.Contains(got, "endpoint") {
		t.Errorf("StoreName of an unaddressable store = %q", got)
	}
}
