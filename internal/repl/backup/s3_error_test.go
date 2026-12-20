package backup

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// TestS3ErrorsNameTheStoreVerdict checks that an upload failure says why the
// store refused it, so a missing bucket and missing permissions read differently.
func TestS3ErrorsNameTheStoreVerdict(t *testing.T) {
	for _, tc := range []struct {
		status        int
		code, message string
		want          []string
	}{
		{http.StatusNotFound, "NoSuchBucket", "The specified bucket does not exist.", []string{"The specified bucket does not exist.", "NoSuchBucket", "HTTP 404", "bucket bkt"}},
		{http.StatusForbidden, "AccessDenied", "Access Denied.", []string{"Access Denied.", "AccessDenied", "HTTP 403", "bucket bkt"}},
	} {
		t.Run(tc.code, func(t *testing.T) {
			store := newFakeS3(t, "bkt", testAccess)
			store.setHook(func(r *http.Request) (int, string) {
				return tc.status, fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?><Error><Code>%s</Code><Message>%s</Message><BucketName>bkt</BucketName></Error>`, tc.code, tc.message)
			})
			target, err := NewCoordinatedTarget(s3Options(store, "cluster/job/1"))
			if err != nil {
				t.Fatal(err)
			}
			data := []byte("db")
			_, err = target.PutFile(context.Background(), "main.db", bytes.NewReader(data), int64(len(data)))
			if err == nil {
				t.Fatal("upload to a refusing store succeeded")
			}
			for _, w := range tc.want {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("error %q does not mention %q", err, w)
				}
			}
			if strings.Contains(err.Error(), testSecret) {
				t.Errorf("error leaks the secret: %q", err)
			}
		})
	}
}
