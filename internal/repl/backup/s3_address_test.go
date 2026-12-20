package backup

import (
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
)

func TestResolveS3Address(t *testing.T) {
	for _, c := range []struct {
		endpoint, target     string
		host, bucket, prefix string
		virtual              bool
	}{
		// Plain service endpoints keep the target's bucket and prefix.
		{"https://oss-ap-southeast-5-internal.aliyuncs.com", "s3://pam/config", "oss-ap-southeast-5-internal.aliyuncs.com", "pam", "config", false},
		{"https://s3.example.test:9000", "s3://b/p", "s3.example.test:9000", "b", "p", false},
		{"http://127.0.0.1:9000", "s3://b", "127.0.0.1:9000", "b", "", false},
		// An OSS bucket host: the target's bucket is the first key segment, as
		// path-style requests to that host made it.
		{"https://pam.oss-ap-southeast-5-internal.aliyuncs.com", "s3://config-backup-ui", "oss-ap-southeast-5-internal.aliyuncs.com", "pam", "config-backup-ui", true},
		{"https://PAM.oss-ap-southeast-5-internal.aliyuncs.com/", "s3://config-backup-ui/x", "oss-ap-southeast-5-internal.aliyuncs.com", "pam", "config-backup-ui/x", true},
		{"https://pam.oss-ap-southeast-5-internal.aliyuncs.com", "s3://pam/config", "oss-ap-southeast-5-internal.aliyuncs.com", "pam", "pam/config", true},
		// Amazon S3 bucket hosts.
		{"https://b.s3.us-east-1.amazonaws.com", "s3://other/p", "s3.us-east-1.amazonaws.com", "b", "other/p", true},
		{"https://b.s3-us-west-2.amazonaws.com", "s3://other", "s3-us-west-2.amazonaws.com", "b", "other", true},
		{"https://s3.us-east-1.amazonaws.com", "s3://b/p", "s3.us-east-1.amazonaws.com", "b", "p", false},
		// Any other host: only a label that equals the target bucket is one.
		{"https://b.s3.example.test", "s3://b/p", "s3.example.test", "b", "b/p", true},
		{"https://minio.example.test", "s3://b/p", "minio.example.test", "b", "p", false},
	} {
		a, err := resolveS3Address(c.endpoint, c.target)
		if err != nil {
			t.Fatalf("%s %s: %v", c.endpoint, c.target, err)
		}
		if a.host != c.host || a.bucket != c.bucket || a.prefix != c.prefix || a.virtual != c.virtual {
			t.Errorf("%s %s = host %q bucket %q prefix %q virtual %v, want %q %q %q %v", c.endpoint, c.target, a.host, a.bucket, a.prefix, a.virtual, c.host, c.bucket, c.prefix, c.virtual)
		}
	}
}

func TestS3BucketIgnoresEndpointSpelling(t *testing.T) {
	store := func(endpoint, target, region string) S3Bucket {
		s, err := S3BucketOf(endpoint, target, region)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	want := store("https://oss-ap-southeast-5-internal.aliyuncs.com", "s3://pam/config-backup-ui", "ap-southeast-5")
	for _, c := range [][2]string{
		{"https://pam.oss-ap-southeast-5-internal.aliyuncs.com", "s3://config-backup-ui"},
		{"https://pam.oss-ap-southeast-5-internal.aliyuncs.com", "s3://pam/config-backup-ui"},
		{"HTTPS://oss-ap-southeast-5-internal.aliyuncs.com/", "s3://pam/elsewhere"},
	} {
		if got := store(c[0], c[1], "ap-southeast-5"); got != want {
			t.Errorf("%s %s = %v, want %v", c[0], c[1], got, want)
		}
	}
	if want.String() != "bucket pam at oss-ap-southeast-5-internal.aliyuncs.com (ap-southeast-5)" {
		t.Errorf("String() = %q", want.String())
	}
	for _, c := range [][3]string{
		{"https://pama.oss-ap-southeast-5-internal.aliyuncs.com", "s3://config-backup-ui", "ap-southeast-5"},
		{"https://oss-ap-southeast-5-internal.aliyuncs.com", "s3://pam/config-backup-ui", "ap-southeast-1"},
		{"http://oss-ap-southeast-5-internal.aliyuncs.com", "s3://pam/config-backup-ui", "ap-southeast-5"},
	} {
		if got := store(c[0], c[1], c[2]); got == want {
			t.Errorf("%v names the same store", c)
		}
	}
}

// recordingTransport answers every request with an empty success and records
// its URL, so a test can see how the client addressed the bucket.
type recordingTransport struct {
	mu   sync.Mutex
	urls []string
}

func (r *recordingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	r.mu.Lock()
	r.urls = append(r.urls, req.Method+" "+req.URL.Host+req.URL.Path+"?"+req.URL.RawQuery)
	r.mu.Unlock()
	body := ""
	if req.Method == http.MethodGet && req.URL.Path == "/" {
		body = `<?xml version="1.0" encoding="UTF-8"?><ListVersionsResult><Name>pam</Name><IsTruncated>false</IsTruncated></ListVersionsResult>`
	}
	h := http.Header{"Etag": {`"d41d8cd98f00b204e9800998ecf8427e"`}, "Content-Type": {"application/xml"}}
	return &http.Response{StatusCode: 200, Header: h, Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
}

// TestS3BucketHostKeepsKeysAndListsTheBucket covers the stage settings
// https://pam.oss-...aliyuncs.com with s3://config-backup-ui: objects keep the
// key config-backup-ui/... they were written with, and a listing asks bucket
// pam for that prefix instead of reading an object named config-backup-ui/.
// It also covers https://oss-...aliyuncs.com with s3://pam/config-backup-ui,
// which OSS refused as path-style (SecondLevelDomainForbidden).
func TestS3BucketHostKeepsKeysAndListsTheBucket(t *testing.T) {
	rec := &recordingTransport{}
	saved := http.DefaultTransport
	http.DefaultTransport = rec
	defer func() { http.DefaultTransport = saved }()

	for _, o := range []Options{
		{URL: "s3://config-backup-ui/c-1/bj-1/1", Endpoint: "https://pam.oss-ap-southeast-5-internal.aliyuncs.com"},
		{URL: "s3://pam/config-backup-ui/c-1/bj-1/1", Endpoint: "https://oss-ap-southeast-5-internal.aliyuncs.com"},
	} {
		rec.urls = nil
		o.Region, o.AccessKey, o.SecretKey = "ap-southeast-5", testAccess, testSecret
		ct, err := NewCoordinatedTarget(o)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = ct.PutFile(ctx, "config.db", strings.NewReader(""), 0); err != nil {
			t.Fatalf("%s: put: %v", o.Endpoint, err)
		}
		if _, err = ct.ListObjects(ctx); err != nil {
			t.Fatalf("%s: list: %v", o.Endpoint, err)
		}
		if len(rec.urls) < 2 {
			t.Fatalf("%s: requests %v", o.Endpoint, rec.urls)
		}
		put, list := rec.urls[0], rec.urls[len(rec.urls)-1]
		if !strings.HasPrefix(put, "PUT pam.oss-ap-southeast-5-internal.aliyuncs.com/config-backup-ui/c-1/bj-1/1/config.db?") {
			t.Errorf("%s: put = %s", o.Endpoint, put)
		}
		if !strings.HasPrefix(list, "GET pam.oss-ap-southeast-5-internal.aliyuncs.com/?") || !strings.Contains(list, "prefix=config-backup-ui%2Fc-1%2Fbj-1%2F1%2F") || !strings.Contains(list, "versions") {
			t.Errorf("%s: list = %s", o.Endpoint, list)
		}
	}
}

// TestS3COSEndpointUsesBucketHost covers Tencent Cloud COS with the plain
// service endpoint and the bucket in the target, the spelling used for Alibaba
// OSS: COS refuses path-style requests (PathStyleDomainForbidden), so requests
// go to <bucket>.cos.<region>.myqcloud.com while keys and the listing prefix
// keep the target's prefix, as the manifest check expects. Other hosts keep
// their old addressing (see TestS3BucketHostKeepsKeysAndListsTheBucket).
func TestS3COSEndpointUsesBucketHost(t *testing.T) {
	rec := &recordingTransport{}
	saved := http.DefaultTransport
	http.DefaultTransport = rec
	defer func() { http.DefaultTransport = saved }()

	o := Options{URL: "s3://obs-b-1250000000/config-backup/c-1/bj-1/1", Endpoint: "https://cos.ap-jakarta.myqcloud.com",
		Region: "ap-jakarta", AccessKey: testAccess, SecretKey: testSecret}
	ct, err := NewCoordinatedTarget(o)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = ct.PutFile(ctx, "config.db", strings.NewReader(""), 0); err != nil {
		t.Fatalf("put: %v", err)
	}
	if _, err = ct.ListObjects(ctx); err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(rec.urls) < 2 {
		t.Fatalf("requests %v", rec.urls)
	}
	put, list := rec.urls[0], rec.urls[len(rec.urls)-1]
	if !strings.HasPrefix(put, "PUT obs-b-1250000000.cos.ap-jakarta.myqcloud.com/config-backup/c-1/bj-1/1/config.db?") {
		t.Errorf("put = %s", put)
	}
	if !strings.HasPrefix(list, "GET obs-b-1250000000.cos.ap-jakarta.myqcloud.com/?") || !strings.Contains(list, "prefix=config-backup%2Fc-1%2Fbj-1%2F1%2F") {
		t.Errorf("list = %s", list)
	}

	for host, want := range map[string]bool{
		"cos.ap-jakarta.myqcloud.com": true, "cos.ap-jakarta.myqcloud.com:443": true,
		"b.cos.ap-jakarta.myqcloud.com": false, "oss-ap-southeast-5-internal.aliyuncs.com": false,
		"minio.example.test": false, "cos.example.test": false,
	} {
		if got := virtualHostOnly(host); got != want {
			t.Errorf("virtualHostOnly(%q) = %v, want %v", host, got, want)
		}
	}
}
