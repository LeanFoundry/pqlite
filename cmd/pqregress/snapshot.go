package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// snapshotDir holds the database after test_setup.
func snapshotDir(root string) string { return filepath.Join(root, "tests", "results", "snapshots") }

// snapshotName is the first 16 hex digits of SHA-256 over the server binary and test_setup.sql.
func snapshotName(bin, setupSQL string) (string, error) {
	h := sha256.New()
	for _, p := range []string{bin, setupSQL} {
		f, err := os.Open(p)
		if err != nil {
			return "", err
		}
		_, err = io.Copy(h, f)
		f.Close()
		if err != nil {
			return "", err
		}
	}
	return hex.EncodeToString(h.Sum(nil))[:16], nil
}

// copyFile copies src to dst through dst+".tmp" and a rename.
func copyFile(dst, src string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst+".tmp", os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	return os.Rename(dst+".tmp", dst)
}

// copyDB copies the database file srcDir/src and its WAL, if any, to dstDir/dst.
func copyDB(dstDir, dst, srcDir, src string) error {
	for _, suffix := range []string{"", "-wal"} {
		err := copyFile(filepath.Join(dstDir, dst+suffix), filepath.Join(srcDir, src+suffix))
		if err != nil && !(suffix != "" && os.IsNotExist(err)) {
			return err
		}
	}
	return nil
}

// writeSnapshot copies the stopped database in dataDir to <name>.db (and its
// WAL, if any) and deletes the other snapshots.
func writeSnapshot(root, dataDir, name string) error {
	dir := snapshotDir(root)
	if err := os.RemoveAll(dir); err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	return copyDB(dir, name+".db", dataDir, dbFile)
}

// restoreSnapshot copies the snapshot name into the empty data directory dataDir.
func restoreSnapshot(root, dataDir, name string) error {
	dir := snapshotDir(root)
	if _, err := os.Stat(filepath.Join(dir, name+".db")); err != nil {
		return fmt.Errorf("no snapshot for this binary and test_setup.sql: run `go run ./cmd/pqregress --run snap --group 1`")
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return err
	}
	return copyDB(dataDir, dbFile, dir, name+".db")
}
