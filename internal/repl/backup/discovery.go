package backup

import (
	"context"
	"fmt"
	"path"
	"strings"

	"github.com/minio/minio-go/v7"
)

// HasPublished reports whether the configured target contains a manifest marker.
// Discovery must also block bootstrap for a damaged manifest: invalid backup
// contents are not evidence that a target is empty. Payload-only orphan attempts
// do not count as published backups.
func HasPublished(ctx context.Context, target Target) (bool, error) {
	s3, ok := target.(*s3Target)
	if !ok {
		manifests, err := target.List(ctx)
		return len(manifests) != 0, err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	prefix := s3.listPrefix()
	found := false
	for object := range s3.c.ListObjects(ctx, s3.bucket, minio.ListObjectsOptions{Prefix: prefix, Recursive: true}) {
		if object.Err != nil {
			return false, s3.fail("discover backup manifests", object.Err)
		}
		if !strings.HasPrefix(object.Key, prefix) {
			return false, fmt.Errorf("backup: discovery returned an object outside its configured prefix")
		}
		if path.Base(object.Key) == ManifestName {
			found = true
		}
	}
	return found, ctx.Err()
}
