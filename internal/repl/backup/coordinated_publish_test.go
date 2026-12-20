package backup

import (
	"bytes"
	"context"
	"net/http"
	"strings"
	"testing"
)

// notImplementedConditionalPut makes the fake store answer like Alibaba OSS,
// which rejects If-None-Match on PUT with NotImplemented.
func notImplementedConditionalPut(r *http.Request) (int, string) {
	if r.Method == http.MethodPut && r.Header.Get("If-None-Match") != "" {
		return http.StatusNotImplemented, `<?xml version="1.0" encoding="UTF-8"?><Error><Code>NotImplemented</Code><Message>A header you provided implies functionality that is not implemented.</Message></Error>`
	}
	return 0, ""
}

func TestCoordinatedPublishWithoutConditionalWriteSupport(t *testing.T) {
	ctx := context.Background()
	store := newFakeS3(t, "bkt", testAccess)
	store.setHook(notImplementedConditionalPut)
	target, err := NewCoordinatedTarget(s3Options(store, "cluster/job/1"))
	if err != nil {
		t.Fatal(err)
	}
	first := []byte(`{"format_version":2,"job_id":"job"}`)
	if _, err := target.Publish(ctx, first); err != nil {
		t.Fatalf("publish on a store without conditional writes: %v", err)
	}
	stored, _, err := target.ReadManifest(ctx)
	if err != nil || !bytes.Equal(stored, first) {
		t.Fatalf("stored manifest = %q, %v; want %q", stored, err, first)
	}
	if _, err := target.Publish(ctx, first); err != nil {
		t.Fatalf("republishing identical bytes must succeed: %v", err)
	}
	other := []byte(`{"format_version":2,"job_id":"other"}`)
	if _, err := target.Publish(ctx, other); err == nil || !strings.Contains(err.Error(), "different manifest already exists") {
		t.Fatalf("different manifest was not refused: %v", err)
	}
	if stored, _, err = target.ReadManifest(ctx); err != nil || !bytes.Equal(stored, first) {
		t.Fatalf("existing manifest was replaced: %q, %v", stored, err)
	}
}

func TestCoordinatedPublishOtherErrorsAreNotRetriedUnconditionally(t *testing.T) {
	ctx := context.Background()
	store := newFakeS3(t, "bkt", testAccess)
	puts := 0
	store.setHook(func(r *http.Request) (int, string) {
		if r.Method == http.MethodPut {
			puts++
			return http.StatusForbidden, `<?xml version="1.0" encoding="UTF-8"?><Error><Code>AccessDenied</Code><Message>Access Denied.</Message></Error>`
		}
		return 0, ""
	})
	target, err := NewCoordinatedTarget(s3Options(store, "cluster/job/1"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := target.Publish(ctx, []byte(`{}`)); err == nil || !strings.Contains(err.Error(), "publish manifest") {
		t.Fatalf("access error not reported: %v", err)
	}
	if puts != 1 {
		t.Fatalf("PUT attempts = %d, want 1", puts)
	}
}
