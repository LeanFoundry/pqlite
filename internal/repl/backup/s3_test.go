package backup

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"log"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

const (
	testAccess = "AKTESTACCESS"
	testSecret = "S3cr3t/Value+with=chars-0123456789"
)

func s3Options(f *fakeS3, prefix string) Options {
	u := "s3://" + f.bucket
	if prefix != "" {
		u += "/" + prefix
	}
	return Options{URL: u, Endpoint: f.endpoint(), Region: "us-east-1", AccessKey: testAccess, SecretKey: testSecret}
}

func newS3Target(tb testing.TB, f *fakeS3, prefix string) Target {
	tb.Helper()
	f.access = testAccess
	t, err := S3(s3Options(f, prefix))
	if err != nil {
		tb.Fatal(err)
	}
	return t
}

func TestS3ObjectLayout(t *testing.T) {
	for _, prefix := range []string{"cluster/a", ""} {
		f := newFakeS3(t, "bkt", testAccess)
		tgt := newS3Target(t, f, prefix)
		m := makeBackup(t, tgt, "bk-20261016T060000Z", utc(2026, 10, 16, 6, 0), testFiles("a"))
		base := "bk-20261016T060000Z/"
		if prefix != "" {
			base = prefix + "/" + base
		}
		want := []string{base + "app.db", base + "audit.db", base + "extra/keyring", base + "manifest.json"}
		if got := f.keys(); !slices.Equal(got, want) {
			t.Fatalf("prefix %q: keys = %v, want %v", prefix, got, want)
		}
		list, err := tgt.List(ctx)
		if err != nil || !slices.Equal(ids(list), []string{m.BackupID}) {
			t.Fatalf("List = %v, %v", ids(list), err)
		}
		if list[0].ClusterID != "c-test" || list[0].AppliedIndex != 42 || !list[0].CreatedAt.Equal(m.CreatedAt) || len(list[0].Files) != 2 {
			t.Fatalf("manifest = %+v", list[0])
		}
		for name, want := range testFiles("a") {
			rc, err := tgt.Open(ctx, m.BackupID, name)
			if err != nil {
				t.Fatal(err)
			}
			b, err := io.ReadAll(rc)
			rc.Close()
			if err != nil || !bytes.Equal(b, want) {
				t.Fatalf("Open(%s): %v, equal=%v", name, err, bytes.Equal(b, want))
			}
		}
		if _, err := tgt.Open(ctx, m.BackupID, "missing.db"); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("Open missing = %v", err)
		}
		if err := Verify(ctx, tgt, list[0]); err != nil {
			t.Fatal(err)
		}
		names, err := tgt.(FileLister).Files(ctx, m.BackupID)
		slices.Sort(names)
		if err != nil || !slices.Equal(names, []string{"app.db", "audit.db", "extra/keyring"}) {
			t.Fatalf("Files = %v, %v", names, err)
		}
		if _, ok := tgt.Free(ctx); ok {
			t.Fatal("S3 reports free space")
		}
	}
}

func TestS3UploadStoppedBeforeManifestIsNeverListed(t *testing.T) {
	f := newFakeS3(t, "bkt", testAccess)
	tgt := newS3Target(t, f, "p")
	good := makeBackup(t, tgt, "bk-1", utc(2026, 1, 1, 0, 0), testFiles("a"))

	// The writer puts every file and stops: no Commit, no Abort.
	w, err := tgt.Create(ctx, "bk-2")
	if err != nil {
		t.Fatal(err)
	}
	for n, b := range testFiles("b") {
		if _, err := w.Put(ctx, n, bytes.NewReader(b)); err != nil {
			t.Fatal(err)
		}
	}
	if !slices.Contains(f.keys(), "p/bk-2/app.db") {
		t.Fatalf("files were not uploaded: %v", f.keys())
	}
	list, err := tgt.List(ctx)
	if err != nil || !slices.Equal(ids(list), []string{good.BackupID}) {
		t.Fatalf("List with a half-uploaded backup = %v, %v", ids(list), err)
	}
	if _, err := Fetch(ctx, "s3://bkt/p", filepath.Join(t.TempDir(), "out"), s3Options(f, "p")); err != nil {
		t.Fatalf("Fetch must pick the complete backup: %v", err)
	}

	// The manifest upload fails: Commit reports it and the backup stays unlisted.
	f.setHook(func(r *http.Request) (int, string) {
		if r.Method == http.MethodPut && strings.HasSuffix(r.URL.Path, "/bk-2/manifest.json") {
			return http.StatusForbidden, `<Error><Code>AccessDenied</Code><Message>denied</Message></Error>`
		}
		return 0, ""
	})
	m := Manifest{CreatedAt: utc(2026, 2, 1, 0, 0), Files: []ManifestFile{{Name: "app.db", Engine: "sqlite", Database: "app"}}}
	if err := w.Commit(ctx, m); err == nil {
		t.Fatal("Commit succeeded although the manifest upload failed")
	}
	f.setHook(nil)
	list, _ = tgt.List(ctx)
	if !slices.Equal(ids(list), []string{good.BackupID}) {
		t.Fatalf("List after failed Commit = %v", ids(list))
	}

	// Abort removes what was uploaded.
	if err := w.Abort(ctx); err != nil {
		t.Fatal(err)
	}
	for _, k := range f.keys() {
		if strings.HasPrefix(k, "p/bk-2/") {
			t.Fatalf("Abort left %s", k)
		}
	}
	// The same id can be written again.
	makeBackup(t, tgt, "bk-2", utc(2026, 2, 1, 0, 0), testFiles("b"))
	if list, _ := tgt.List(ctx); !slices.Equal(ids(list), []string{"bk-2", "bk-1"}) {
		t.Fatalf("List = %v", ids(list))
	}
}

func TestS3ManifestIsPutLast(t *testing.T) {
	f := newFakeS3(t, "bkt", testAccess)
	tgt := newS3Target(t, f, "p")
	makeBackup(t, tgt, "bk-1", utc(2026, 1, 1, 0, 0), testFiles("a"))
	var puts []string
	f.mu.Lock()
	for _, r := range f.requests {
		if strings.HasPrefix(r, "PUT ") {
			puts = append(puts, r)
		}
	}
	f.mu.Unlock()
	if len(puts) != 4 || !strings.Contains(puts[3], "manifest.json") {
		t.Fatalf("PUT order = %v", puts)
	}
}

func TestS3PruneKeepsNewest(t *testing.T) {
	f := newFakeS3(t, "bkt", testAccess)
	f.pageSz = 2 // force listing pages
	tgt := newS3Target(t, f, "p")
	base := utc(2026, 10, 1, 0, 0)
	var all []string
	for i := range 6 {
		at := base.Add(time.Duration(i) * 6 * time.Hour)
		id := NewID(at)
		makeBackup(t, tgt, id, at, testFiles(id))
		all = append(all, id)
	}
	list, err := tgt.List(ctx)
	if err != nil || len(list) != 6 || list[0].BackupID != all[5] {
		t.Fatalf("List = %v, %v", ids(list), err)
	}
	f.mu.Lock()
	f.requests = nil
	f.mu.Unlock()
	if err := Prune(ctx, tgt, 3); err != nil {
		t.Fatal(err)
	}
	list, _ = tgt.List(ctx)
	if want := []string{all[5], all[4], all[3]}; !slices.Equal(ids(list), want) {
		t.Fatalf("after Prune: %v, want %v", ids(list), want)
	}
	for _, k := range f.keys() {
		keep := false
		for _, id := range all[3:] {
			keep = keep || strings.HasPrefix(k, "p/"+id+"/")
		}
		if !keep {
			t.Fatalf("pruned backup still has %s", k)
		}
	}
	if got := len(f.keys()); got != 3*4 {
		t.Fatalf("%d objects remain, want 12", got)
	}
}

func TestS3DeleteRemovesManifestFirst(t *testing.T) {
	f := newFakeS3(t, "bkt", testAccess)
	tgt := newS3Target(t, f, "p")
	makeBackup(t, tgt, "bk-1", utc(2026, 1, 1, 0, 0), testFiles("a"))
	makeBackup(t, tgt, "bk-2", utc(2026, 2, 1, 0, 0), testFiles("b"))
	f.mu.Lock()
	f.requests = nil
	f.mu.Unlock()
	if err := tgt.Delete(ctx, "bk-1"); err != nil {
		t.Fatal(err)
	}
	var dels []string
	f.mu.Lock()
	for _, r := range f.requests {
		if strings.HasPrefix(r, "DELETE ") {
			dels = append(dels, r)
		}
	}
	f.mu.Unlock()
	if len(dels) != 4 || !strings.Contains(dels[0], "bk-1/manifest.json") {
		t.Fatalf("DELETE order = %v", dels)
	}
	for _, k := range f.keys() {
		if strings.HasPrefix(k, "p/bk-1/") {
			t.Fatalf("Delete left %s", k)
		}
	}
	if list, _ := tgt.List(ctx); !slices.Equal(ids(list), []string{"bk-2"}) {
		t.Fatalf("List = %v", ids(list))
	}
	if err := tgt.Delete(ctx, "bk-1"); err != nil {
		t.Fatalf("Delete of a missing backup: %v", err)
	}
}

func TestS3LargeFileUsesMultipart(t *testing.T) {
	f := newFakeS3(t, "bkt", testAccess)
	tgt := newS3Target(t, f, "p")
	data := make([]byte, 17<<20+123)
	rng := rand.New(rand.NewPCG(1, 2))
	for i := range data {
		data[i] = byte(rng.Uint32())
	}
	m := makeBackup(t, tgt, "bk-1", utc(2026, 1, 1, 0, 0), map[string][]byte{"big.db": data})
	f.mu.Lock()
	multipart := false
	for _, r := range f.requests {
		multipart = multipart || strings.Contains(r, "uploadId=")
	}
	f.mu.Unlock()
	if !multipart {
		t.Fatal("a 17 MiB object did not use multipart upload")
	}
	if err := Verify(ctx, tgt, m); err != nil {
		t.Fatal(err)
	}
}

func TestS3SecretNeverInErrorsOrLogs(t *testing.T) {
	var logs bytes.Buffer
	oldW, oldFlags := log.Writer(), log.Flags()
	oldSlog := slog.Default()
	log.SetOutput(&logs)
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { log.SetOutput(oldW); log.SetFlags(oldFlags); slog.SetDefault(oldSlog) })

	f := newFakeS3(t, "bkt", testAccess)
	tgt := newS3Target(t, f, "p")
	makeBackup(t, tgt, "bk-1", utc(2026, 1, 1, 0, 0), testFiles("a"))

	// A server that echoes the secret in every error, in raw and in escaped form.
	f.setHook(func(r *http.Request) (int, string) {
		return http.StatusBadRequest, `<Error><Code>InvalidArgument</Code><Message>bad key ` + testSecret +
			` and ` + strings.NewReplacer("/", "%2F", "+", "%2B", "=", "%3D").Replace(testSecret) + `</Message></Error>`
	})
	var errs []error
	record := func(err error) {
		if err == nil {
			t.Error("operation succeeded against a failing server")
			return
		}
		errs = append(errs, err)
	}
	_, err := tgt.Create(ctx, "bk-9")
	record(err)
	_, err = tgt.List(ctx)
	record(err)
	_, err = tgt.Open(ctx, "bk-1", "app.db")
	record(err)
	record(tgt.Delete(ctx, "bk-1"))
	record(Prune(ctx, tgt, 1))
	record(Verify(ctx, tgt, Manifest{BackupID: "bk-1", Files: []ManifestFile{{Name: "app.db"}}}))
	_, err = Fetch(ctx, "s3://bkt/p", filepath.Join(t.TempDir(), "out"), s3Options(f, "p"))
	record(err)

	// A writer whose uploads fail.
	f.setHook(nil)
	w, err := tgt.Create(ctx, "bk-9")
	if err != nil {
		t.Fatal(err)
	}
	f.setHook(func(r *http.Request) (int, string) {
		return http.StatusBadRequest, `<Error><Code>InvalidArgument</Code><Message>key ` + testSecret + `</Message></Error>`
	})
	_, err = w.Put(ctx, "app.db", strings.NewReader("x"))
	record(err)
	record(w.Commit(ctx, Manifest{}))
	f.setHook(nil)

	// A wrong access key and an endpoint that does not answer.
	bad := s3Options(f, "p")
	bad.AccessKey = "SOMEOTHERKEY"
	other, err := S3(bad)
	if err != nil {
		t.Fatal(err)
	}
	_, err = other.List(ctx)
	record(err)
	dead := s3Options(f, "p")
	dead.Endpoint = "http://127.0.0.1:1"
	deadT, err := S3(dead)
	if err != nil {
		t.Fatal(err)
	}
	cctx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer cancel()
	_, err = deadT.List(cctx)
	record(err)

	// Construction errors.
	for _, o := range []Options{
		{URL: "http://x/y", Endpoint: f.endpoint(), AccessKey: testAccess, SecretKey: testSecret},
		{URL: "s3://bkt/p", Endpoint: "ftp://x", AccessKey: testAccess, SecretKey: testSecret},
		{URL: "s3://bkt/p", AccessKey: testAccess, SecretKey: testSecret},
		{URL: "s3://bkt/p", Endpoint: f.endpoint(), AccessKey: testAccess},
	} {
		_, err := S3(o)
		record(err)
	}

	if len(errs) < 15 {
		t.Fatalf("only %d errors collected", len(errs))
	}
	for _, e := range errs {
		for _, form := range []string{testSecret, "S3cr3t", strings.ReplaceAll(testSecret, "/", "%2F")} {
			if strings.Contains(e.Error(), form) {
				t.Errorf("error contains the secret: %v", e)
			}
		}
	}
	if strings.Contains(logs.String(), "S3cr3t") {
		t.Errorf("log output contains the secret: %s", logs.String())
	}
	if !slices.ContainsFunc(errs, func(e error) bool { return strings.Contains(e.Error(), "***") }) {
		t.Errorf("no error shows the redaction marker: %v", errs)
	}
}

func TestS3IgnoresAWSEnvironment(t *testing.T) {
	t.Setenv("AWS_ACCESS_KEY_ID", "AKIAFROMENVIRONMENT")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "env-secret-must-not-be-used")
	t.Setenv("AWS_SESSION_TOKEN", "env-token")
	t.Setenv("AWS_PROFILE", "env-profile")
	t.Setenv("AWS_REGION", "eu-west-9")
	t.Setenv("AWS_DEFAULT_REGION", "eu-west-9")
	cfg := filepath.Join(t.TempDir(), "credentials")
	os.WriteFile(cfg, []byte("[default]\naws_access_key_id = AKIAFROMFILE\naws_secret_access_key = file-secret\n"), 0o600)
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", cfg)
	t.Setenv("AWS_CONTAINER_CREDENTIALS_FULL_URI", "http://127.0.0.1:1/creds")

	f := newFakeS3(t, "bkt", testAccess)
	tgt := newS3Target(t, f, "p")
	m := makeBackup(t, tgt, "bk-1", utc(2026, 1, 1, 0, 0), testFiles("a"))
	if err := Verify(ctx, tgt, m); err != nil {
		t.Fatal(err)
	}
	if _, err := tgt.List(ctx); err != nil {
		t.Fatal(err)
	}
	seen := f.seenAccessKeys()
	if len(seen) != 1 || seen[testAccess] == 0 {
		t.Fatalf("requests were signed with %v, want only %s", seen, testAccess)
	}

	// Without configured keys the target refuses to start; the environment is no fallback.
	o := s3Options(f, "p")
	o.AccessKey, o.SecretKey = "", ""
	if _, err := S3(o); err == nil {
		t.Fatal("S3 accepted empty keys while AWS_* variables are set")
	}
}

func TestS3RejectsWrongKeyAndBucket(t *testing.T) {
	f := newFakeS3(t, "bkt", testAccess)
	o := s3Options(f, "p")
	o.AccessKey = "WRONG"
	tgt, err := S3(o)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tgt.List(ctx); err == nil {
		t.Fatal("List with a wrong access key succeeded")
	}
	o = s3Options(f, "p")
	o.URL = "s3://other/p"
	tgt, _ = S3(o)
	if _, err := tgt.List(ctx); err == nil || !strings.Contains(err.Error(), "NoSuchBucket") && !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("List in a missing bucket = %v", err)
	}
}

func TestS3OptionsParsing(t *testing.T) {
	f := newFakeS3(t, "bkt", testAccess)
	for _, c := range []struct {
		url, prefix string
	}{{"s3://bkt", ""}, {"s3://bkt/", ""}, {"s3://bkt/a//b/", "a/b"}} {
		tgt, err := S3(Options{URL: c.url, Endpoint: f.endpoint(), AccessKey: testAccess, SecretKey: testSecret})
		if err != nil {
			t.Fatalf("%s: %v", c.url, err)
		}
		if got := tgt.(*s3Target).prefix; got != c.prefix {
			t.Errorf("%s: prefix = %q, want %q", c.url, got, c.prefix)
		}
	}
	for _, u := range []string{"", "bkt/p", "http://bkt/p", "s3:///p", "s3://bkt/p?x=1"} {
		if _, err := S3(Options{URL: u, Endpoint: f.endpoint(), AccessKey: testAccess, SecretKey: testSecret}); err == nil {
			t.Errorf("S3(%q) succeeded", u)
		}
	}
	// An endpoint without scheme means https.
	tgt, err := S3(Options{URL: "s3://bkt/p", Endpoint: "s3.example.test:9000", AccessKey: testAccess, SecretKey: testSecret})
	if err != nil {
		t.Fatal(err)
	}
	if tgt.(*s3Target).c.EndpointURL().Scheme != "https" {
		t.Errorf("scheme = %s", tgt.(*s3Target).c.EndpointURL().Scheme)
	}
}

func TestFetchFromS3(t *testing.T) {
	f := newFakeS3(t, "bkt", testAccess)
	tgt := newS3Target(t, f, "site/a")
	makeBackup(t, tgt, "bk-1", utc(2026, 1, 1, 0, 0), testFiles("old"))
	makeBackup(t, tgt, "bk-2", utc(2026, 2, 1, 0, 0), testFiles("new"))
	opts := s3Options(f, "ignored")

	for name, c := range map[string]struct{ from, id, seed string }{
		"parent prefix": {"s3://bkt/site/a", "bk-2", "new"},
		"trailing /":    {"s3://bkt/site/a/", "bk-2", "new"},
		"one backup":    {"s3://bkt/site/a/bk-1", "bk-1", "old"},
	} {
		t.Run(name, func(t *testing.T) {
			dst := filepath.Join(t.TempDir(), "out")
			m, err := Fetch(ctx, c.from, dst, opts)
			if err != nil {
				t.Fatal(err)
			}
			if m.BackupID != c.id {
				t.Fatalf("fetched %s, want %s", m.BackupID, c.id)
			}
			got := tree(t, dst)
			for n, b := range testFiles(c.seed) {
				if !bytes.Equal(got[n], b) {
					t.Errorf("%s differs", n)
				}
			}
			if _, ok := got[ManifestName]; !ok || len(got) != 4 {
				t.Errorf("files = %v", slices.Collect(keys(got)))
			}
		})
	}
	t.Run("corrupt object", func(t *testing.T) {
		f.mu.Lock()
		o := f.objects["site/a/bk-2/audit.db"]
		o.data = bytes.Clone(o.data)
		o.data[10] ^= 0x01
		f.mu.Unlock()
		_, err := Fetch(ctx, "s3://bkt/site/a", filepath.Join(t.TempDir(), "out"), opts)
		if !errors.Is(err, ErrChecksum) {
			t.Fatalf("Fetch = %v", err)
		}
		m, _ := tgt.List(ctx)
		if err := Verify(ctx, tgt, m[0]); !errors.Is(err, ErrChecksum) {
			t.Fatalf("Verify = %v", err)
		}
	})
	t.Run("no backups", func(t *testing.T) {
		if _, err := Fetch(ctx, "s3://bkt/empty", filepath.Join(t.TempDir(), "out"), opts); err == nil {
			t.Fatal("Fetch from an empty prefix succeeded")
		}
	})
}

func TestFakeS3KeyEncodingAndRanges(t *testing.T) {
	// The fake itself must handle keys that need URL encoding.
	f := newFakeS3(t, "bkt", testAccess)
	tgt := newS3Target(t, f, "my prefix")
	m := makeBackup(t, tgt, "bk-1", utc(2026, 1, 1, 0, 0), map[string][]byte{"my db+1.db": []byte("hello")})
	list, err := tgt.List(ctx)
	if err != nil || len(list) != 1 {
		t.Fatalf("List = %v, %v", ids(list), err)
	}
	if err := Verify(ctx, tgt, m); err != nil {
		t.Fatal(err)
	}
}

func TestCoordinatedPublishConditionalRetryAndCorruption(t *testing.T) {
	f := newFakeS3(t, "bkt", testAccess)
	f.access = testAccess
	o := s3Options(f, "cluster/job/1")
	ct, err := NewCoordinatedTarget(o)
	if err != nil {
		t.Fatal(err)
	}
	f.setHook(func(r *http.Request) (int, string) {
		if r.Method == http.MethodPut && strings.HasSuffix(r.URL.Path, "/manifest.json") && r.Header.Get("If-None-Match") == "*" {
			for _, k := range f.keys() {
				if strings.HasSuffix(k, "/manifest.json") {
					return http.StatusPreconditionFailed, `<Error><Code>PreconditionFailed</Code></Error>`
				}
			}
		}
		return 0, ""
	})
	raw := []byte(`{"format_version":2,"backup_id":"bk-v2","job_id":"job","captured_at":"2026-01-01T00:00:00Z","internal_database":"internal","databases":[{"name":"internal","engine":"sqlite"}],"files":[]}`)
	if _, err := ct.Publish(ctx, raw); err != nil {
		t.Fatal(err)
	}
	if _, err := ct.Publish(ctx, raw); err != nil {
		t.Fatalf("identical retry: %v", err)
	}
	if _, err := ct.Publish(ctx, []byte("different")); err == nil {
		t.Fatal("different manifest retry succeeded")
	}
	f.setHook(nil)
	obj, err := ct.PutFile(ctx, "extra/x", bytes.NewReader([]byte("good")), 4)
	if err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.objects[obj.Key].data = []byte("bad!")
	f.mu.Unlock()
	m := Manifest{Version: 2, BackupID: "bk-v2", JobID: "job", CapturedAt: time.Unix(1, 0), InternalDatabase: "internal", Databases: []DatabaseSpec{{Name: "internal", Engine: "sqlite"}}, Files: []ManifestFile{{Name: "extra/x", Role: "extra", SHA256: sumHex([]byte("good")), Size: 4, VersionID: obj.VersionID}}}
	if err := VerifyObjects(ctx, ct, m); !errors.Is(err, ErrChecksum) {
		t.Fatalf("corrupt readback = %v", err)
	}
}

// TestS3PutUnknownLengthPartSize: a file of unknown length goes up in parts of s3PartSize. Without a part size,
// minio-go sizes the part for a 5 TiB object and allocates that buffer (about 528 MB) for every file.
func TestS3PutUnknownLengthPartSize(t *testing.T) {
	f := newFakeS3(t, "bkt", testAccess)
	tgt := newS3Target(t, f, "")
	w, err := tgt.Create(ctx, "bk-20261220T000000Z")
	if err != nil {
		t.Fatal(err)
	}
	data := bytes.Repeat([]byte{7}, s3PartSize+1)
	if _, err := w.Put(ctx, "app.db", io.MultiReader(bytes.NewReader(data))); err != nil {
		t.Fatal(err)
	}
	parts := 0
	for _, r := range f.requests {
		if strings.HasPrefix(r, "PUT ") && strings.Contains(r, "partNumber=") {
			parts++
		}
	}
	if parts != 2 {
		t.Fatalf("%d parts for %d bytes, want 2 of %d bytes: %v", parts, len(data), s3PartSize, f.requests)
	}
}
