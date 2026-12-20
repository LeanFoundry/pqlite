package backups

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/LeanFoundry/pqlite/internal/repl/backup"
)

func TestBackupArchivePruneMonthly(t *testing.T) {
	day := 24 * time.Hour
	ctx := context.Background()
	now := time.Now().UTC()
	if now.Month() != now.Add(-time.Hour).Month() {
		t.Skip("within an hour of a month boundary")
	}
	first := time.Date(now.Year(), now.Month(), 1, 12, 0, 0, 0, time.UTC)
	prev := first.AddDate(0, -1, 0)
	// The first two are in the window and in this month; the others are 1, 1,
	// 2 and 4 months back, all older than the window.
	ages := map[string]time.Time{
		"bk-now":    now,
		"bk-window": now.Add(-time.Minute),
		"bk-m1-new": prev.Add(10 * day),
		"bk-m1-old": prev,
		"bk-m2":     first.AddDate(0, -2, 0),
		"bk-m4":     first.AddDate(0, -4, 0),
	}
	for _, tc := range []struct {
		name            string
		retain, maxDays int
		months          int
		want            []string
	}{
		{"none", 28, 14, 0, []string{"bk-now", "bk-window"}},
		{"three months", 28, 14, 3, []string{"bk-now", "bk-window", "bk-m1-new", "bk-m2"}},
		{"retain does not apply to monthly", 1, 14, 3, []string{"bk-now", "bk-m1-new", "bk-m2"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := &BackupArchive{target: backup.Dir(t.TempDir())}
			source := archiveSQLite(t)
			for id, created := range ages {
				if _, err := a.PublishSQLite(ctx, source, archiveManifest(id, created), nil); err != nil {
					t.Fatal(err)
				}
			}
			if err := a.Prune(ctx, tc.retain, tc.maxDays, tc.months); err != nil {
				t.Fatal(err)
			}
			ms, err := a.Catalog(ctx)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, m := range ms {
				got = append(got, m.BackupID)
			}
			if !slices.Equal(got, tc.want) {
				t.Fatalf("kept %v, want %v", got, tc.want)
			}
		})
	}
	a := &BackupArchive{target: backup.Dir(t.TempDir())}
	if err := a.Prune(ctx, 1, 1, -1); err == nil {
		t.Fatal("negative months accepted")
	}
}

func TestStandaloneBackupExpiresAtCapture(t *testing.T) {
	ctx := context.Background()
	for name, months := range map[string]int{"monthly": 12, "none": -1} {
		t.Run(name, func(t *testing.T) {
			s := newStandaloneTest(t, backup.Dir(t.TempDir()), false)
			cfg := runtimeBackupConfig()
			cfg.Months = months
			if err := s.ConfigureBackup(ctx, cfg); err != nil {
				t.Fatal(err)
			}
			j, err := s.StartBackup(ctx, "expiry")
			if err != nil {
				t.Fatal(err)
			}
			got := s.waitJob(t, j.JobID, isState("complete"))
			want := backupExpiry(got.CapturedAt, 14, max(months, 0))
			if got.CapturedAt.IsZero() || !got.ExpiresAt.Equal(want) {
				t.Fatalf("job expires %s, want %s", got.ExpiresAt, want)
			}
			catalog, err := s.BackupCatalog(ctx)
			if err != nil || len(catalog) != 1 || !catalog[0].ExpiresAt.Equal(want) {
				t.Fatalf("manifest expiry = %+v, %v, want %s", catalog, err, want)
			}
			if months > 0 && got.ExpiresAt.Before(got.CapturedAt.AddDate(0, 11, 0)) {
				t.Fatalf("monthly backup expires after only %s", got.ExpiresAt.Sub(got.CapturedAt))
			}
		})
	}
}
