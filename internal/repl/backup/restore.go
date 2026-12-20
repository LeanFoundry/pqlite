package backup

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	_ "github.com/LeanFoundry/pqlite/third_party/liustack-sqlite" // registers the "sqlite" database/sql driver that VerifyRestoreSQLite uses

	"github.com/LeanFoundry/pqlite/internal/repl/nodeutil"
)

// RestoreEntry is one file of a backup to restore: its manifest entry, where the fetch put it, where it goes
// relative to the destination, and whether it is an extra file rather than a database.
type RestoreEntry struct {
	File   ManifestFile
	Source string
	Target string
	Extra  bool
}

// ValidateRestoreInventory validates the manifest and the materialized files
// before any reset or placement. A file named like one of reserved is refused. Version zero is the historical unversioned
// format; it deliberately receives no synthetic verification metadata.
func ValidateRestoreInventory(m Manifest, stage string, reserved []string) (string, []RestoreEntry, error) {
	legacy := m.Version == 0 || m.Version == 1
	if !legacy && m.Version != 2 {
		return "", nil, fmt.Errorf("pqlite: restore: unsupported manifest version %d", m.Version)
	}
	if len(m.Files) == 0 {
		return "", nil, errors.New("pqlite: restore: the backup has no files")
	}
	ordered := make([]string, 0, len(m.Databases))
	declared := map[string]string{}
	if !legacy {
		if len(m.Databases) == 0 || m.InternalDatabase == "" {
			return "", nil, errors.New("pqlite: restore: v2 manifest has no ordered database identity")
		}
		for _, d := range m.Databases {
			if d.Name == "" || declared[d.Name] != "" {
				return "", nil, errors.New("pqlite: restore: v2 manifest has duplicate or empty database name")
			}
			if d.Engine != "sqlite" && d.Engine != "pqlite" {
				return "", nil, fmt.Errorf("pqlite: restore: unsupported database engine %q", d.Engine)
			}
			declared[d.Name] = d.Engine
			ordered = append(ordered, d.Name)
		}
		if declared[m.InternalDatabase] == "" {
			return "", nil, fmt.Errorf("pqlite: restore: internal database %q is not declared", m.InternalDatabase)
		}
	}
	seen := map[string]bool{}
	entries := make([]RestoreEntry, 0, len(m.Files))
	internal := m.InternalDatabase
	for _, f := range m.Files {
		role := f.Role
		if legacy {
			role = "database"
		} else if role != "database" && role != "extra" {
			return "", nil, fmt.Errorf("pqlite: restore: v2 file %q has unsupported role %q", f.Name, role)
		}
		if role == "database" {
			if f.Database == "" || (f.Engine != "sqlite" && f.Engine != "pqlite") || (!legacy && declared[f.Database] == "") {
				return "", nil, fmt.Errorf("pqlite: restore: unsupported database file %q", f.Name)
			}
			if legacy {
				internal = f.Database
			}
			if strings.HasPrefix(f.Name, ExtraPrefix) {
				return "", nil, fmt.Errorf("pqlite: restore: database file %q uses the extra prefix", f.Name)
			}
		} else {
			if f.Database != "" || f.Engine != "" {
				return "", nil, fmt.Errorf("pqlite: restore: extra file %q has database metadata", f.Name)
			}
		}
		name := f.Name
		if role == "extra" && !strings.HasPrefix(name, ExtraPrefix) {
			name = ExtraPrefix + name
		}
		if err := ValidRelName(name); err != nil || (role == "extra" && !strings.HasPrefix(name, ExtraPrefix)) {
			return "", nil, fmt.Errorf("pqlite: restore: unsafe file name %q", f.Name)
		}
		if seen[name] || name == ManifestName || slices.Contains(reserved, name) {
			return "", nil, fmt.Errorf("pqlite: restore: duplicate or reserved file name %q", name)
		}
		seen[name] = true
		p := filepath.Join(stage, filepath.FromSlash(name))
		st, err := os.Lstat(p)
		if err != nil {
			return "", nil, fmt.Errorf("pqlite: restore: file %q is missing: %w", name, err)
		}
		if st.Mode()&fs.ModeSymlink != 0 || !st.Mode().IsRegular() {
			return "", nil, fmt.Errorf("pqlite: restore: file %q is not regular", name)
		}
		if !legacy {
			if f.Size < 0 || st.Size() != f.Size || f.SHA256 == "" {
				return "", nil, fmt.Errorf("pqlite: restore: v2 file %q has invalid size or hash", name)
			}
		}
		if f.SHA256 != "" {
			got, err := restoreFileSHA256(p)
			if err != nil || !strings.EqualFold(got, f.SHA256) {
				if err == nil {
					err = ErrChecksum
				}
				return "", nil, fmt.Errorf("pqlite: restore: file %q hash mismatch: %w", name, err)
			}
		}
		target := name
		entries = append(entries, RestoreEntry{File: f, Source: p, Target: filepath.Join(filepath.FromSlash(target)), Extra: role == "extra"})
	}
	if legacy {
		// v1 has no explicit order; its final database file defines the old
		// internal store, exactly as the legacy reader historically did.
		if len(entries) == 0 || internal == "" {
			return "", nil, errors.New("pqlite: restore: v1 manifest has no database files")
		}
	}
	internalFiles := 0
	for _, e := range entries {
		if !e.Extra && e.File.Database == internal {
			internalFiles++
		}
	}
	if internalFiles != 1 {
		return "", nil, fmt.Errorf("pqlite: restore: internal database %q must have one SQLite file", internal)
	}
	if !legacy {
		for _, name := range ordered {
			found := false
			for _, e := range entries {
				if !e.Extra && e.File.Database == name {
					found = true
					break
				}
			}
			if !found {
				return "", nil, fmt.Errorf("pqlite: restore: database %q has no file", name)
			}
		}
	}
	return internal, entries, nil
}

func restoreFileSHA256(name string) (string, error) {
	f, err := os.Open(name)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// VerifyRestoreSQLite opens the SQLite file at p read-only and runs quick_check and foreign_key_check on it.
func VerifyRestoreSQLite(ctx context.Context, p string) error {
	db, err := sql.Open("sqlite", nodeutil.SQLiteDSN(p, "mode=ro", "_pragma=busy_timeout(5000)"))
	if err != nil {
		return err
	}
	defer db.Close()
	var result string
	if err := db.QueryRowContext(ctx, `PRAGMA quick_check`).Scan(&result); err != nil {
		return err
	}
	if result != "ok" {
		return fmt.Errorf("quick_check: %s", result)
	}
	rows, err := db.QueryContext(ctx, `PRAGMA foreign_key_check`)
	if err != nil {
		return err
	}
	defer rows.Close()
	if rows.Next() {
		return errors.New("foreign_key_check reported a violation")
	}
	return rows.Err()
}

// RestoreFetchOptions are the settings an s3:// source of Restore or
// RestoreFile needs, read from the environment: the variables whose names are envPrefix followed by ENDPOINT,
// REGION, ACCESS_KEY_ID and SECRET_KEY (sqlraft passes "SQLRAFT_BACKUP_S3_").
func RestoreFetchOptions(from, envPrefix string) []Options {
	if !strings.HasPrefix(from, "s3://") {
		return nil
	}
	return []Options{{
		Endpoint: os.Getenv(envPrefix + "ENDPOINT"), Region: os.Getenv(envPrefix + "REGION"),
		AccessKey: os.Getenv(envPrefix + "ACCESS_KEY_ID"), SecretKey: os.Getenv(envPrefix + "SECRET_KEY"),
	}}
}

// ValidRelName refuses a name that is empty, absolute, not clean or outside its directory.
func ValidRelName(name string) error {
	if name == "" || path.IsAbs(name) || path.Clean(name) != name || name == ".." || len(name) > 3 && name[:3] == "../" {
		return fmt.Errorf("pqlite: invalid file name %q", name)
	}
	return nil
}
