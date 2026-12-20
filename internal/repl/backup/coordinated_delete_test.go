package backup

import (
	"bytes"
	"context"
	"encoding/json"
	"testing"
)

func TestCoordinatedDeleteErasesPayloadAndManifest(t *testing.T) {
	ctx := context.Background()
	store := newFakeS3(t, "bkt", testAccess)
	store.access = testAccess
	target, err := NewCoordinatedTarget(s3Options(store, "cluster/job/1"))
	if err != nil {
		t.Fatal(err)
	}
	data := []byte("copied database bytes")
	payload, err := target.PutFile(ctx, "main.db", bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(Manifest{
		Version: 2, BackupID: "job", JobID: "job", CapturedAt: utc(2026, 11, 4, 0, 0),
		InternalDatabase: "main", Databases: []DatabaseSpec{{Name: "main", Engine: "sqlite"}},
		Files: []ManifestFile{{Name: payload.Name, Role: "database", Database: "main", Engine: "sqlite", Size: payload.Size, SHA256: payload.SHA256, ObjectKey: payload.Key, VersionID: payload.VersionID}},
	})
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := target.Publish(ctx, raw)
	if err != nil {
		t.Fatal(err)
	}
	if err := target.DeleteObjects(ctx, []Object{payload, manifest}); err != nil {
		t.Fatal(err)
	}
	if keys := store.keys(); len(keys) != 0 {
		t.Fatalf("retired attempt still contains remote objects: %v", keys)
	}
}
