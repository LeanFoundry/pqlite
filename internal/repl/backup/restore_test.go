package backup

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeStaged(t *testing.T, dir, name, content string) ManifestFile {
	t.Helper()
	p := filepath.Join(dir, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(content))
	return ManifestFile{Name: name, SHA256: hex.EncodeToString(sum[:]), Size: int64(len(content))}
}

func TestValidateRestoreInventory(t *testing.T) {
	stage := t.TempDir()
	db := writeStaged(t, stage, "app.db", "database bytes")
	db.Database, db.Engine, db.Role = "app", "sqlite", "database"
	extra := writeStaged(t, stage, "extra/note", "note")
	extra.Role = "extra"
	m := Manifest{Version: 2, Databases: []DatabaseSpec{{Name: "app", Engine: "sqlite"}}, InternalDatabase: "app", Files: []ManifestFile{db, extra}}

	internal, entries, err := ValidateRestoreInventory(m, stage, nil)
	if err != nil || internal != "app" || len(entries) != 2 || entries[0].Extra || !entries[1].Extra || entries[0].Target != "app.db" || entries[1].Target != filepath.Join("extra", "note") {
		t.Fatalf("valid inventory: %q, %+v, %v", internal, entries, err)
	}

	for name, tc := range map[string]struct {
		mut      func(*Manifest)
		reserved []string
		want     string
	}{
		"version":       {func(m *Manifest) { m.Version = 3 }, nil, "unsupported manifest version"},
		"no files":      {func(m *Manifest) { m.Files = nil }, nil, "no files"},
		"no internal":   {func(m *Manifest) { m.InternalDatabase = "" }, nil, "ordered database identity"},
		"reserved name": {func(m *Manifest) {}, []string{"app.db"}, "reserved file name"},
		"hash": {func(m *Manifest) {
			m.Files = []ManifestFile{{Name: db.Name, Database: "app", Engine: "sqlite", Role: "database", Size: db.Size, SHA256: strings.Repeat("0", 64)}, extra}
		}, nil, "hash mismatch"},
		"missing file": {func(m *Manifest) {
			m.Files = append([]ManifestFile{{Name: "gone.db", Database: "app", Engine: "sqlite", Role: "database", Size: 1, SHA256: "x"}}, m.Files...)
		}, nil, "is missing"},
		"unsafe name": {func(m *Manifest) {
			m.Files = []ManifestFile{{Name: "../app.db", Database: "app", Engine: "sqlite", Role: "database", Size: 1, SHA256: "x"}}
		}, nil, "unsafe file name"},
		"unknown engine": {func(m *Manifest) { m.Files[0].Engine = "mysql" }, nil, "unsupported database file"},
	} {
		c := m
		c.Files = append([]ManifestFile(nil), m.Files...)
		tc.mut(&c)
		if _, _, err := ValidateRestoreInventory(c, stage, tc.reserved); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want an error with %q", name, err, tc.want)
		}
	}
	if err := ValidRelName("a/../b"); err == nil {
		t.Error("an unclean name is valid")
	}
	if err := ValidRelName("a/b.db"); err != nil {
		t.Errorf("a clean name: %v", err)
	}
}

func TestVerifyRestoreSQLite(t *testing.T) {
	dir := t.TempDir()
	good := filepath.Join(dir, "good.db")
	d, err := sql.Open("sqlite", "file:"+good)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`CREATE TABLE p (id INTEGER PRIMARY KEY); CREATE TABLE c (p INTEGER REFERENCES p(id)); PRAGMA foreign_keys=OFF; INSERT INTO c VALUES (9)`); err != nil {
		t.Fatal(err)
	}
	d.Close()
	if err := VerifyRestoreSQLite(context.Background(), good); err == nil || !strings.Contains(err.Error(), "foreign_key_check") {
		t.Errorf("a database with an orphan row: %v, want a foreign_key_check error", err)
	}
	bad := filepath.Join(dir, "bad.db")
	os.WriteFile(bad, []byte(strings.Repeat("not a database", 100)), 0o600)
	if err := VerifyRestoreSQLite(context.Background(), bad); err == nil {
		t.Error("a file that is not a database verified")
	}
	if err := VerifyRestoreSQLite(context.Background(), filepath.Join(dir, "none.db")); err == nil {
		t.Error("a missing file verified")
	}
}

func TestRestoreFetchOptions(t *testing.T) {
	t.Setenv("SQLRAFT_BACKUP_S3_ENDPOINT", "https://s3.example")
	t.Setenv("SQLRAFT_BACKUP_S3_ACCESS_KEY_ID", "ak")
	t.Setenv("PQLITE_S3_ENDPOINT", "https://other.example")
	t.Setenv("PQLITE_S3_REGION", "eu")
	t.Setenv("PQLITE_S3_ACCESS_KEY_ID", "pak")
	t.Setenv("PQLITE_S3_SECRET_KEY", "psk")
	if got := RestoreFetchOptions("/some/dir", "SQLRAFT_BACKUP_S3_"); got != nil {
		t.Errorf("a directory source takes options: %+v", got)
	}
	got := RestoreFetchOptions("s3://bucket/p", "SQLRAFT_BACKUP_S3_")
	if len(got) != 1 || got[0].Endpoint != "https://s3.example" || got[0].AccessKey != "ak" || got[0].Region != "" {
		t.Errorf("s3 source options: %+v", got)
	}
	// The prefix is the caller's: another prefix reads other variables.
	got = RestoreFetchOptions("s3://bucket/p", "PQLITE_S3_")
	if len(got) != 1 || got[0].Endpoint != "https://other.example" || got[0].Region != "eu" || got[0].AccessKey != "pak" || got[0].SecretKey != "psk" {
		t.Errorf("s3 source options with the PQLITE_S3_ prefix: %+v", got)
	}
}
