package backup

import (
	"context"
	"encoding/xml"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestHasPublishedFindsNestedManifest(t *testing.T) {
	for _, tc := range []struct {
		name string
		keys []string
		want bool
	}{
		{name: "empty"},
		{name: "orphan payload", keys: []string{"tenant/cluster/job/1/config.db"}},
		{name: "legacy manifest", keys: []string{"tenant/bk-old/manifest.json"}, want: true},
		{name: "coordinated manifest", keys: []string{"tenant/cluster/job/1/manifest.json"}, want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/backups/" || r.URL.Query().Get("list-type") != "2" || r.URL.Query().Get("prefix") != "tenant/" {
					http.Error(w, "unexpected discovery request", http.StatusBadRequest)
					return
				}
				type object struct {
					Key  string `xml:"Key"`
					Size int64  `xml:"Size"`
				}
				listing := struct {
					XMLName     xml.Name `xml:"ListBucketResult"`
					Name        string   `xml:"Name"`
					Prefix      string   `xml:"Prefix"`
					IsTruncated bool     `xml:"IsTruncated"`
					Contents    []object `xml:"Contents"`
				}{Name: "backups", Prefix: "tenant/"}
				for _, key := range tc.keys {
					listing.Contents = append(listing.Contents, object{Key: key})
				}
				w.Header().Set("Content-Type", "application/xml")
				if err := xml.NewEncoder(w).Encode(listing); err != nil {
					t.Error(err)
				}
			}))
			defer server.Close()
			target, err := S3(Options{URL: "s3://backups/tenant", Endpoint: server.URL, Region: "us-east-1", AccessKey: "access", SecretKey: "secret"})
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			got, err := HasPublished(ctx, target)
			if err != nil || got != tc.want {
				t.Fatalf("published manifest = %v, %v; want %v", got, err, tc.want)
			}
		})
	}
}

func TestHasPublishedDoesNotTreatListingFailureAsEmpty(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/xml")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`<Error><Code>AccessDenied</Code><Message>denied</Message></Error>`))
	}))
	defer server.Close()
	target, err := S3(Options{URL: "s3://backups/tenant", Endpoint: server.URL, Region: "us-east-1", AccessKey: "access", SecretKey: "secret"})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if exists, err := HasPublished(ctx, target); err == nil || exists {
		t.Fatalf("failed discovery must block bootstrap, got exists=%v err=%v", exists, err)
	}
}

func TestHasPublishedPropagatesFailureAfterManifestPage(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/xml")
		if r.URL.Query().Get("continuation-token") != "" {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`<Error><Code>AccessDenied</Code><Message>later page denied</Message></Error>`))
			return
		}
		_, _ = w.Write([]byte(`<ListBucketResult><Name>backups</Name><Prefix>tenant/</Prefix><IsTruncated>true</IsTruncated><NextContinuationToken>page-2</NextContinuationToken><Contents><Key>tenant/cluster/job/1/manifest.json</Key><Size>0</Size></Contents></ListBucketResult>`))
	}))
	defer server.Close()
	target, err := S3(Options{URL: "s3://backups/tenant", Endpoint: server.URL, Region: "us-east-1", AccessKey: "access", SecretKey: "secret"})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if exists, err := HasPublished(ctx, target); err == nil || exists {
		t.Fatalf("late discovery failure must block bootstrap, got exists=%v err=%v", exists, err)
	}
}
