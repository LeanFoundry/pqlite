package backup

import (
	"bytes"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"slices"
	"strings"
	"testing"
)

func newS3Objects(t *testing.T, f *fakeS3, prefix string) Objects {
	t.Helper()
	f.access = testAccess
	o, err := S3Objects(s3Options(f, prefix))
	if err != nil {
		t.Fatal(err)
	}
	return o
}

func readObject(t *testing.T, o Objects, key string) string {
	t.Helper()
	rc, err := o.Open(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	b, err := io.ReadAll(rc)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func put(t *testing.T, o Objects, key, data string) bool {
	t.Helper()
	created, err := o.PutIfAbsent(ctx, key, strings.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatalf("PutIfAbsent(%s): %v", key, err)
	}
	return created
}

// PutIfAbsent sends If-None-Match: * and stores the object under the target's prefix; a second put of the key is
// answered 412, which it reports as created=false and leaves the first object. List, Open and Delete work on the keys
// under the prefix, and do not show the backups next to them.
func TestPutIfAbsentS3(t *testing.T) {
	f := newFakeS3(t, "bkt", testAccess)
	o := newS3Objects(t, f, "cluster/a")
	if !put(t, o, "log/pg/b.seg", "first") {
		t.Fatal("the first put did not create the key")
	}
	if !slices.Equal(f.keys(), []string{"cluster/a/log/pg/b.seg"}) {
		t.Fatalf("keys %v", f.keys())
	}
	if put(t, o, "log/pg/b.seg", "second") {
		t.Fatal("a put of an existing key reported created")
	}
	if got := readObject(t, o, "log/pg/b.seg"); got != "first" {
		t.Fatalf("the object holds %q after the second put, want first", got)
	}
	put(t, o, "log/pg/a.seg", "x")
	put(t, o, "log/other/c.seg", "y")
	tgt := newS3Target(t, f, "cluster/a")
	makeBackup(t, tgt, "bk-20261016T060000Z", utc(2026, 10, 16, 6, 0), testFiles("a"))
	list, err := o.List(ctx, "log/pg/")
	if err != nil || len(list) != 2 || list[0] != (ObjectInfo{"log/pg/a.seg", 1}) || list[1] != (ObjectInfo{"log/pg/b.seg", 5}) {
		t.Fatalf("List(log/pg/) = %v, %v", list, err)
	}
	if err := o.Delete(ctx, "log/pg/a.seg"); err != nil {
		t.Fatal(err)
	}
	if err := o.Delete(ctx, "log/pg/a.seg"); err != nil {
		t.Fatalf("Delete of a missing key: %v", err)
	}
	if _, err := o.Open(ctx, "log/pg/a.seg"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("Open of a deleted key: %v", err)
	}
	if _, err := o.PutIfAbsent(ctx, "../x", strings.NewReader("x"), 1); err == nil {
		t.Fatal("a key outside the root was accepted")
	}
	var conditional int
	f.mu.Lock()
	for _, r := range f.requests {
		if strings.HasPrefix(r, "PUT /bkt/cluster/a/log/") {
			conditional++
		}
	}
	f.mu.Unlock()
	if conditional != 4 {
		t.Fatalf("%d puts under log/, want 4", conditional)
	}
}

// A store that answers a conditional PUT with 501 (Alibaba OSS) gets a HEAD, and then a plain PUT only when the key is
// absent: an existing object is kept, and the whole body is stored.
func TestPutIfAbsentS3Fallback(t *testing.T) {
	f := newFakeS3(t, "bkt", testAccess)
	f.setHook(func(r *http.Request) (int, string) {
		if r.Method == http.MethodPut && r.Header.Get("If-None-Match") == "*" {
			return http.StatusNotImplemented, `<Error><Code>NotImplemented</Code></Error>`
		}
		return 0, ""
	})
	o := newS3Objects(t, f, "p")
	body := bytes.Repeat([]byte("segment "), 1000)
	if created, err := o.PutIfAbsent(ctx, "log/pg/a.seg", bytes.NewReader(body), int64(len(body))); err != nil || !created {
		t.Fatalf("PutIfAbsent = %v, %v; want created", created, err)
	}
	if got := readObject(t, o, "log/pg/a.seg"); got != string(body) {
		t.Fatalf("the object holds %d bytes, want %d", len(got), len(body))
	}
	if created, err := o.PutIfAbsent(ctx, "log/pg/a.seg", bytes.NewReader([]byte("other")), 5); err != nil || created {
		t.Fatalf("PutIfAbsent of an existing key = %v, %v; want not created", created, err)
	}
	if got := readObject(t, o, "log/pg/a.seg"); got != string(body) {
		t.Fatal("the fallback replaced an existing object")
	}
}

// DirObjects puts through a temporary file and a link: the key is created once, a second put reports it exists and
// keeps the first, a temporary file is never listed, and List filters by prefix at any depth.
func TestDirObjectsPutIfAbsent(t *testing.T) {
	root := t.TempDir()
	o := DirObjects(root)
	if !put(t, o, "log/pg/b.seg", "first") {
		t.Fatal("the first put did not create the key")
	}
	if put(t, o, "log/pg/b.seg", "second") {
		t.Fatal("a put of an existing key reported created")
	}
	if got := readObject(t, o, "log/pg/b.seg"); got != "first" {
		t.Fatalf("the object holds %q, want first", got)
	}
	if _, err := o.PutIfAbsent(ctx, "log/pg/short", strings.NewReader("abc"), 9); err == nil {
		t.Fatal("a body shorter than its size was accepted")
	}
	put(t, o, "log/pg/a.seg", "x")
	put(t, o, "log/zz/c.seg", "y")
	list, err := o.List(ctx, "log/pg/")
	if err != nil || len(list) != 2 || list[0].Key != "log/pg/a.seg" || list[1] != (ObjectInfo{"log/pg/b.seg", 5}) {
		t.Fatalf("List(log/pg/) = %v, %v (a failed put must leave no file)", list, err)
	}
	if list, _ := o.List(ctx, "log/pg/b"); len(list) != 1 || list[0].Key != "log/pg/b.seg" {
		t.Fatalf("List(log/pg/b) = %v", list)
	}
	if list, err := o.List(ctx, "nothing/"); err != nil || len(list) != 0 {
		t.Fatalf("List of a missing directory = %v, %v", list, err)
	}
	if err := o.Delete(ctx, "log/pg/a.seg"); err != nil {
		t.Fatal(err)
	}
	if err := o.Delete(ctx, "log/pg/a.seg"); err != nil {
		t.Fatalf("Delete of a missing key: %v", err)
	}
	if _, err := o.Open(ctx, "log/pg/a.seg"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("Open of a deleted key: %v", err)
	}
	for _, k := range []string{"../x", "/abs", "a//b", ""} {
		if _, err := o.PutIfAbsent(ctx, k, strings.NewReader("x"), 1); err == nil {
			t.Errorf("key %q accepted", k)
		}
	}
}
