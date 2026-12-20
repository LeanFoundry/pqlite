package backup

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestDirFailedCommitReleasesTheWriter checks that a Commit that fails does
// not leave the backup marked as being written: Delete then removes it, and
// Abort after the failure still discards the files.
func TestDirFailedCommitReleasesTheWriter(t *testing.T) {
	for _, after := range []string{"delete", "abort"} {
		t.Run(after, func(t *testing.T) {
			root := t.TempDir()
			tgt := Dir(root)
			ctx := context.Background()
			w, err := tgt.Create(ctx, "b1")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := w.Put(ctx, "db", strings.NewReader("data")); err != nil {
				t.Fatal(err)
			}
			cancelled, cancel := context.WithCancel(ctx)
			cancel()
			if err := w.Commit(cancelled, Manifest{Files: []ManifestFile{{Name: "db"}}}); err == nil {
				t.Fatal("Commit with a cancelled context succeeded")
			}
			switch after {
			case "delete":
				if err := tgt.Delete(ctx, "b1"); err != nil {
					t.Fatalf("Delete after a failed Commit: %v", err)
				}
			case "abort":
				if err := w.Abort(ctx); err != nil {
					t.Fatalf("Abort after a failed Commit: %v", err)
				}
			}
			if _, err := os.Stat(filepath.Join(root, dirName("b1"))); !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("%s left the backup directory behind (stat: %v)", after, err)
			}
		})
	}
}
