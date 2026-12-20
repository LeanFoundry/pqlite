package backup

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

var ctx = context.Background()

func sumHex(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// testFiles is the content of every test backup. extra/ files are not in the manifest.
func testFiles(seed string) map[string][]byte {
	return map[string][]byte{
		"app.db":        []byte("main database " + seed),
		"audit.db":      bytes.Repeat([]byte(seed+"-audit"), 1000),
		"extra/keyring": []byte("sealed keyring " + seed),
	}
}

// makeBackup writes one complete backup into t and returns its manifest.
func makeBackup(tb testing.TB, t Target, id string, created time.Time, files map[string][]byte) Manifest {
	tb.Helper()
	w, err := t.Create(ctx, id)
	if err != nil {
		tb.Fatalf("Create(%s): %v", id, err)
	}
	m := Manifest{BackupID: id, ClusterID: "c-test", AppliedIndex: 42, CreatedAt: created}
	names := make([]string, 0, len(files))
	for n := range files {
		names = append(names, n)
	}
	slices.Sort(names)
	for _, n := range names {
		sum, err := w.Put(ctx, n, bytes.NewReader(files[n]))
		if err != nil {
			tb.Fatalf("Put(%s): %v", n, err)
		}
		if sum != sumHex(files[n]) {
			tb.Fatalf("Put(%s) hash = %s", n, sum)
		}
		if !strings.HasPrefix(n, ExtraPrefix) {
			m.Files = append(m.Files, ManifestFile{Database: strings.TrimSuffix(n, ".db"), Engine: "sqlite", Name: n, SHA256: sum})
		}
	}
	if err := w.Commit(ctx, m); err != nil {
		tb.Fatalf("Commit(%s): %v", id, err)
	}
	return m
}

func ids(ms []Manifest) []string {
	var out []string
	for _, m := range ms {
		out = append(out, m.BackupID)
	}
	return out
}

func TestDirLayoutAndRoundTrip(t *testing.T) {
	root := t.TempDir()
	tgt := Dir(filepath.Join(root, "backups"))
	created := utc(2026, 10, 16, 6, 0)
	m := makeBackup(t, tgt, "bk-20261016T060000Z", created, testFiles("a"))

	dir := filepath.Join(root, "backups", "bk-20261016T060000Z")
	var got []string
	filepath.WalkDir(dir, func(p string, e fs.DirEntry, err error) error {
		if err == nil && !e.IsDir() {
			rel, _ := filepath.Rel(dir, p)
			got = append(got, filepath.ToSlash(rel))
		}
		return nil
	})
	slices.Sort(got)
	if want := []string{"app.db", "audit.db", "extra/keyring", "manifest.json"}; !slices.Equal(got, want) {
		t.Fatalf("layout = %v, want %v", got, want)
	}

	list, err := tgt.List(ctx)
	if err != nil || len(list) != 1 {
		t.Fatalf("List = %v, %v", list, err)
	}
	if list[0].BackupID != m.BackupID || list[0].ClusterID != "c-test" || list[0].AppliedIndex != 42 ||
		!list[0].CreatedAt.Equal(created) || len(list[0].Files) != 2 || list[0].Files[0].SHA256 != sumHex(testFiles("a")["app.db"]) {
		t.Fatalf("manifest = %+v", list[0])
	}
	if string(list[0].App) != "{}" {
		t.Fatalf("app = %s, want {}", list[0].App)
	}
	for name, want := range testFiles("a") {
		rc, err := tgt.Open(ctx, m.BackupID, name)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(rc)
		rc.Close()
		if !bytes.Equal(b, want) {
			t.Fatalf("Open(%s) content differs", name)
		}
	}
	if _, err := tgt.Open(ctx, m.BackupID, "nope.db"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("Open missing = %v", err)
	}
	if err := Verify(ctx, tgt, list[0]); err != nil {
		t.Fatalf("Verify: %v", err)
	}
	lister := tgt.(FileLister)
	names, err := lister.Files(ctx, m.BackupID)
	slices.Sort(names)
	if err != nil || !slices.Equal(names, []string{"app.db", "audit.db", "extra/keyring"}) {
		t.Fatalf("Files = %v, %v", names, err)
	}
	if err := tgt.Delete(ctx, m.BackupID); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("backup directory remains: %v", err)
	}
	if err := tgt.Delete(ctx, m.BackupID); err != nil {
		t.Fatalf("second Delete: %v", err)
	}
}

func TestDirIDWithoutPrefixMapsToBkDirectory(t *testing.T) {
	root := t.TempDir()
	tgt := Dir(root)
	makeBackup(t, tgt, "20261016T060000Z", utc(2026, 10, 16, 6, 0), testFiles("a"))
	if _, err := os.Stat(filepath.Join(root, "bk-20261016T060000Z", ManifestName)); err != nil {
		t.Fatal(err)
	}
}

func TestDirRejectsBadNames(t *testing.T) {
	tgt := Dir(t.TempDir())
	for _, id := range []string{"", ".", "..", "a/b", "../x"} {
		if _, err := tgt.Create(ctx, id); err == nil {
			t.Errorf("Create(%q) succeeded", id)
		}
	}
	w, err := tgt.Create(ctx, "bk-1")
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"", "../x", "/abs", "a/../b", "manifest.json", "x.tmp", "a//b", `a\b`} {
		if _, err := w.Put(ctx, n, strings.NewReader("x")); err == nil {
			t.Errorf("Put(%q) succeeded", n)
		}
	}
}

func TestDirIncompleteBackupNeverListedAndRemoved(t *testing.T) {
	root := t.TempDir()
	tgt := Dir(root)
	good := makeBackup(t, tgt, "bk-1", utc(2026, 1, 1, 0, 0), testFiles("a"))

	// A crashed writer: files, no manifest, in another process (no active entry here).
	crashed := filepath.Join(root, "bk-2")
	if err := os.MkdirAll(filepath.Join(crashed, "extra"), 0o750); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(crashed, "app.db"), []byte("partial"), 0o640)
	os.WriteFile(filepath.Join(crashed, "app.db.tmp"), []byte("partial"), 0o640)

	// A writer in this process that stopped before Commit.
	w, err := tgt.Create(ctx, "bk-3") // Create removes bk-2
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(crashed); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("incomplete directory survived Create: %v", err)
	}
	if _, err := w.Put(ctx, "app.db", strings.NewReader("half")); err != nil {
		t.Fatal(err)
	}
	list, err := tgt.List(ctx)
	if err != nil || !slices.Equal(ids(list), []string{good.BackupID}) {
		t.Fatalf("List = %v, %v", ids(list), err)
	}

	// The next Create must not remove the directory of a live writer.
	w2, err := tgt.Create(ctx, "bk-4")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "bk-3", "app.db")); err != nil {
		t.Fatalf("live writer's directory was cleaned: %v", err)
	}
	if err := w2.Abort(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "bk-4")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("Abort left bk-4: %v", err)
	}

	// A fresh target object (a restarted process) sees bk-3 as abandoned; Prune removes it.
	if err := Prune(ctx, Dir(root), 5); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "bk-3")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("Prune kept the incomplete directory: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "bk-1", ManifestName)); err != nil {
		t.Fatalf("Prune removed the complete backup: %v", err)
	}
}

func TestDirManifestIsWrittenLast(t *testing.T) {
	root := t.TempDir()
	tgt := Dir(root)
	w, err := tgt.Create(ctx, "bk-1")
	if err != nil {
		t.Fatal(err)
	}
	sum, err := w.Put(ctx, "app.db", strings.NewReader("data"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "bk-1", "app.db")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "bk-1", ManifestName)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("manifest exists before Commit: %v", err)
	}
	if err := w.Commit(ctx, Manifest{CreatedAt: utc(2026, 1, 1, 0, 0), Files: []ManifestFile{{Name: "app.db", Engine: "sqlite", Database: "app"}}}); err != nil {
		t.Fatal(err)
	}
	list, _ := tgt.List(ctx)
	if len(list) != 1 || list[0].BackupID != "bk-1" || list[0].Files[0].SHA256 != sum {
		t.Fatalf("empty manifest id and hash should be filled: %+v", list)
	}
	if err := w.Commit(ctx, Manifest{}); err == nil {
		t.Fatal("second Commit succeeded")
	}
	if _, err := tgt.Create(ctx, "bk-1"); err == nil {
		t.Fatal("Create over a complete backup succeeded")
	}
}

func TestCommitChecksManifestAgainstPuts(t *testing.T) {
	for name, build := range map[string]func(string) Target{
		"dir": func(root string) Target { return Dir(root) },
		"s3":  func(string) Target { return newS3Target(t, newFakeS3(t, "bkt", "AK"), "p") },
	} {
		t.Run(name, func(t *testing.T) {
			tgt := build(t.TempDir())
			w, err := tgt.Create(ctx, "bk-1")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := w.Put(ctx, "app.db", strings.NewReader("data")); err != nil {
				t.Fatal(err)
			}
			err = w.Commit(ctx, Manifest{Files: []ManifestFile{{Name: "other.db"}}})
			if err == nil || !strings.Contains(err.Error(), "never put") {
				t.Fatalf("missing file: %v", err)
			}
			err = w.Commit(ctx, Manifest{Files: []ManifestFile{{Name: "app.db", SHA256: strings.Repeat("0", 64)}}})
			if !errors.Is(err, ErrChecksum) {
				t.Fatalf("wrong hash: %v", err)
			}
			err = w.Commit(ctx, Manifest{BackupID: "bk-9"})
			if err == nil || !strings.Contains(err.Error(), "differs") {
				t.Fatalf("wrong id: %v", err)
			}
			if list, _ := tgt.List(ctx); len(list) != 0 {
				t.Fatalf("failed commits listed a backup: %v", ids(list))
			}
			if err := w.Abort(ctx); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestDirFree(t *testing.T) {
	free, ok := Dir(filepath.Join(t.TempDir(), "not", "created", "yet")).Free(ctx)
	if !ok || free == 0 {
		t.Fatalf("Free = %d, %v", free, ok)
	}
}

func TestPruneKeepsNewest(t *testing.T) {
	root := t.TempDir()
	tgt := Dir(root)
	base := utc(2026, 10, 1, 0, 0)
	var all []string
	for i := range 6 {
		id := NewID(base.Add(time.Duration(i) * 6 * time.Hour))
		makeBackup(t, tgt, id, base.Add(time.Duration(i)*6*time.Hour), testFiles(fmt.Sprint(i)))
		all = append(all, id)
	}
	if err := Prune(ctx, tgt, 0); err == nil {
		t.Fatal("Prune with retain 0 succeeded")
	}
	if list, _ := tgt.List(ctx); len(list) != 6 {
		t.Fatalf("a rejected Prune deleted backups: %v", ids(list))
	}
	if err := Prune(ctx, tgt, 2); err != nil {
		t.Fatal(err)
	}
	list, err := tgt.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{all[5], all[4]}; !slices.Equal(ids(list), want) {
		t.Fatalf("after Prune: %v, want %v", ids(list), want)
	}
	for _, id := range all[:4] {
		if _, err := os.Stat(filepath.Join(root, id)); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("%s remains: %v", id, err)
		}
	}
	if err := Prune(ctx, tgt, 2); err != nil {
		t.Fatalf("second Prune: %v", err)
	}
}

func TestListOrdersNewestFirstByCreatedAt(t *testing.T) {
	tgt := Dir(t.TempDir())
	makeBackup(t, tgt, "bk-b", utc(2026, 1, 1, 0, 0), testFiles("1"))
	makeBackup(t, tgt, "bk-a", utc(2026, 3, 1, 0, 0), testFiles("2"))
	makeBackup(t, tgt, "bk-c", utc(2026, 2, 1, 0, 0), testFiles("3"))
	list, _ := tgt.List(ctx)
	if want := []string{"bk-a", "bk-c", "bk-b"}; !slices.Equal(ids(list), want) {
		t.Fatalf("order = %v, want %v", ids(list), want)
	}
}

func TestVerifyRejectsFlippedByte(t *testing.T) {
	root := t.TempDir()
	tgt := Dir(root)
	m := makeBackup(t, tgt, "bk-1", utc(2026, 1, 1, 0, 0), testFiles("a"))
	if err := Verify(ctx, tgt, m); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(root, "bk-1", "audit.db")
	b, _ := os.ReadFile(p)
	b[len(b)/2] ^= 0x01
	os.WriteFile(p, b, 0o640)
	err := Verify(ctx, tgt, m)
	if !errors.Is(err, ErrChecksum) || !strings.Contains(err.Error(), "audit.db") {
		t.Fatalf("Verify = %v", err)
	}
	m.Files[0].Name = "../escape"
	if err := Verify(ctx, tgt, m); err == nil {
		t.Fatal("Verify accepted a path outside the backup")
	}
}

// tree returns slash name -> content for every file under dir.
func tree(t *testing.T, dir string) map[string][]byte {
	t.Helper()
	out := map[string][]byte{}
	err := filepath.WalkDir(dir, func(p string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		b, err := os.ReadFile(p)
		out[filepath.ToSlash(rel)] = b
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func dumpOf(t *testing.T, dir string, m Manifest) []byte {
	t.Helper()
	var files []DumpFile
	for name := range tree(t, dir) {
		if name == ManifestName {
			continue
		}
		f, err := PathFile(name, filepath.Join(dir, filepath.FromSlash(name)))
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, f)
	}
	var buf bytes.Buffer
	if err := WriteDump(ctx, &buf, m, files); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestDumpRoundTripEqualsDirectoryLayout(t *testing.T) {
	root := t.TempDir()
	m := makeBackup(t, Dir(root), "bk-1", utc(2026, 10, 16, 6, 0), testFiles("a"))
	src := filepath.Join(root, "bk-1")
	dump := dumpOf(t, src, m)

	// the manifest is the last tar entry
	tr := tar.NewReader(bytes.NewReader(dump))
	var order []string
	for {
		h, err := tr.Next()
		if err != nil {
			break
		}
		order = append(order, h.Name)
	}
	if len(order) != 4 || order[3] != ManifestName {
		t.Fatalf("tar order = %v", order)
	}

	dst := filepath.Join(t.TempDir(), "restored")
	got, err := ReadDump(ctx, bytes.NewReader(dump), dst)
	if err != nil {
		t.Fatal(err)
	}
	if got.BackupID != m.BackupID || len(got.Files) != 2 {
		t.Fatalf("manifest = %+v", got)
	}
	want, have := tree(t, src), tree(t, dst)
	if len(want) != len(have) {
		t.Fatalf("files differ: %v vs %v", slices.Collect(keys(want)), slices.Collect(keys(have)))
	}
	for name, b := range want {
		if !bytes.Equal(b, have[name]) {
			t.Errorf("%s differs after the dump round trip", name)
		}
	}
	if err := VerifyDir(ctx, dst, got); err != nil {
		t.Fatal(err)
	}
	for name := range have {
		if strings.HasSuffix(name, tmpSuffix) {
			t.Errorf("temporary file %s left", name)
		}
	}
}

func keys[V any](m map[string]V) func(func(string) bool) {
	return func(yield func(string) bool) {
		for k := range m {
			if !yield(k) {
				return
			}
		}
	}
}

func TestWriteDumpChecksInput(t *testing.T) {
	m := Manifest{BackupID: "bk-1", Files: []ManifestFile{{Name: "app.db"}}}
	var buf bytes.Buffer
	if err := WriteDump(ctx, &buf, m, nil); err == nil {
		t.Error("dump without a manifest file succeeded")
	}
	short := DumpFile{Name: "app.db", Size: 10, Open: BytesFile("app.db", []byte("abc")).Open}
	if err := WriteDump(ctx, &buf, m, []DumpFile{short}); err == nil {
		t.Error("dump with a wrong size succeeded")
	}
	if err := WriteDump(ctx, &buf, m, []DumpFile{BytesFile("app.db", nil), BytesFile("app.db", nil)}); err == nil {
		t.Error("dump with a duplicate name succeeded")
	}
	if err := WriteDump(ctx, &buf, m, []DumpFile{BytesFile("../app.db", nil)}); err == nil {
		t.Error("dump with an escaping name succeeded")
	}
}

func tarOf(t *testing.T, entries ...tar.Header) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, h := range entries {
		h := h
		if err := tw.WriteHeader(&h); err != nil {
			t.Fatal(err)
		}
		tw.Write(make([]byte, h.Size))
	}
	tw.Close()
	return buf.Bytes()
}

func TestReadDumpRejectsBadInput(t *testing.T) {
	cases := map[string][]byte{
		"escaping name": tarOf(t, tar.Header{Name: "../evil", Size: 1, Typeflag: tar.TypeReg, Mode: 0o600}),
		"absolute name": tarOf(t, tar.Header{Name: "/evil", Size: 1, Typeflag: tar.TypeReg, Mode: 0o600}),
		"symlink":       tarOf(t, tar.Header{Name: "link", Linkname: "/etc/passwd", Typeflag: tar.TypeSymlink, Mode: 0o600}),
		"no manifest":   tarOf(t, tar.Header{Name: "app.db", Size: 1, Typeflag: tar.TypeReg, Mode: 0o600}),
		"not a tar":     []byte("this is not a tar archive at all, but it is long enough to hold one block......................................................................................................................................................................................................................................................................................................................................................................................................................................................................"),
	}
	for name, dump := range cases {
		t.Run(name, func(t *testing.T) {
			dst := filepath.Join(t.TempDir(), "d")
			if _, err := ReadDump(ctx, bytes.NewReader(dump), dst); err == nil {
				t.Fatal("ReadDump succeeded")
			}
			if _, err := os.Stat(filepath.Join(dst, "..", "evil")); err == nil {
				t.Fatal("file escaped the destination")
			}
		})
	}
}

func TestFetchFromDirectory(t *testing.T) {
	root := t.TempDir()
	tgt := Dir(root)
	makeBackup(t, tgt, "bk-1", utc(2026, 1, 1, 0, 0), testFiles("old"))
	newest := makeBackup(t, tgt, "bk-2", utc(2026, 2, 1, 0, 0), testFiles("new"))
	makeBackup(t, tgt, "bk-0", utc(2025, 12, 1, 0, 0), testFiles("older"))
	os.MkdirAll(filepath.Join(root, "bk-9"), 0o750) // incomplete, newest by name
	os.WriteFile(filepath.Join(root, "bk-9", "app.db"), []byte("partial"), 0o640)

	for name, from := range map[string]string{
		"parent":     root,
		"backup dir": filepath.Join(root, "bk-2"),
	} {
		t.Run(name, func(t *testing.T) {
			dst := filepath.Join(t.TempDir(), "out")
			m, err := Fetch(ctx, from, dst)
			if err != nil {
				t.Fatal(err)
			}
			if m.BackupID != newest.BackupID {
				t.Fatalf("fetched %s, want %s", m.BackupID, newest.BackupID)
			}
			got := tree(t, dst)
			want := testFiles("new")
			for n, b := range want {
				if !bytes.Equal(got[n], b) {
					t.Errorf("%s differs", n)
				}
			}
			if _, ok := got[ManifestName]; !ok || len(got) != len(want)+1 {
				t.Errorf("files = %v", slices.Collect(keys(got)))
			}
		})
	}

	t.Run("older backup dir", func(t *testing.T) {
		m, err := Fetch(ctx, filepath.Join(root, "bk-1"), filepath.Join(t.TempDir(), "out"))
		if err != nil || m.BackupID != "bk-1" {
			t.Fatalf("Fetch = %v, %v", m.BackupID, err)
		}
	})
	t.Run("empty parent", func(t *testing.T) {
		if _, err := Fetch(ctx, t.TempDir(), filepath.Join(t.TempDir(), "out")); err == nil {
			t.Fatal("Fetch of a directory without backups succeeded")
		}
	})
	t.Run("missing", func(t *testing.T) {
		if _, err := Fetch(ctx, filepath.Join(root, "absent"), filepath.Join(t.TempDir(), "out")); err == nil {
			t.Fatal("Fetch of a missing path succeeded")
		}
	})
	t.Run("s3 without options", func(t *testing.T) {
		if _, err := Fetch(ctx, "s3://bkt/p", filepath.Join(t.TempDir(), "out")); err == nil {
			t.Fatal("Fetch from s3 without options succeeded")
		}
	})
	t.Run("corrupt file", func(t *testing.T) {
		p := filepath.Join(root, "bk-2", "app.db")
		b, _ := os.ReadFile(p)
		b[0] ^= 0xff
		os.WriteFile(p, b, 0o640)
		_, err := Fetch(ctx, filepath.Join(root, "bk-2"), filepath.Join(t.TempDir(), "out"))
		if !errors.Is(err, ErrChecksum) {
			t.Fatalf("Fetch of a corrupt backup = %v", err)
		}
	})
}

func TestFetchFromDumpFile(t *testing.T) {
	root := t.TempDir()
	m := makeBackup(t, Dir(root), "bk-1", utc(2026, 10, 16, 6, 0), testFiles("a"))
	dump := dumpOf(t, filepath.Join(root, "bk-1"), m)
	dumpPath := filepath.Join(t.TempDir(), "node.dump")
	os.WriteFile(dumpPath, dump, 0o600)

	dst := filepath.Join(t.TempDir(), "out")
	got, err := Fetch(ctx, dumpPath, dst)
	if err != nil {
		t.Fatal(err)
	}
	if got.BackupID != "bk-1" {
		t.Fatalf("manifest = %+v", got)
	}
	want, have := tree(t, filepath.Join(root, "bk-1")), tree(t, dst)
	for n, b := range want {
		if !bytes.Equal(have[n], b) {
			t.Errorf("%s differs", n)
		}
	}

	// A flipped byte in a database file is caught by Fetch.
	bad := bytes.Clone(dump)
	i := bytes.Index(bad, []byte("main database"))
	if i < 0 {
		t.Fatal("test content not found in the dump")
	}
	bad[i] ^= 0x01
	badPath := filepath.Join(t.TempDir(), "bad.dump")
	os.WriteFile(badPath, bad, 0o600)
	if _, err := Fetch(ctx, badPath, filepath.Join(t.TempDir(), "out")); !errors.Is(err, ErrChecksum) {
		t.Fatalf("Fetch of a corrupt dump = %v", err)
	}
}

func TestContextCancelStopsPut(t *testing.T) {
	tgt := Dir(t.TempDir())
	w, _ := tgt.Create(ctx, "bk-1")
	c, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := w.Put(c, "app.db", strings.NewReader("x")); !errors.Is(err, context.Canceled) {
		t.Fatalf("Put = %v", err)
	}
}

func TestDecodeManifestV2Validation(t *testing.T) {
	m := Manifest{Version: 2, BackupID: "bk-v2", JobID: "job", CapturedAt: time.Unix(1, 0), InternalDatabase: "internal", Databases: []DatabaseSpec{{Name: "internal", Engine: "sqlite"}}, Files: []ManifestFile{{Name: "app.db", Role: "database", Database: "app", Engine: "sqlite", SHA256: strings.Repeat("a", 64), Size: 3}}}
	raw, err := EncodeManifest(m)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := DecodeManifest(raw); err != nil || got.Version != 2 || got.Files[0].Size != 3 {
		t.Fatalf("DecodeManifest = %+v, %v", got, err)
	}
	for _, bad := range []Manifest{
		{Version: 3, BackupID: "bk-v3"},
		{Version: 2, BackupID: "bk-v2", JobID: "job", CapturedAt: time.Unix(1, 0), InternalDatabase: "internal", Databases: []DatabaseSpec{{Name: "internal", Engine: "sqlite"}}, Files: []ManifestFile{{Name: "../escape", Role: "extra", SHA256: strings.Repeat("a", 64)}}},
	} {
		b, e := EncodeManifest(bad)
		if e != nil {
			t.Fatal(e)
		}
		if _, e = DecodeManifest(b); e == nil {
			t.Errorf("DecodeManifest accepted %+v", bad)
		}
	}
}
