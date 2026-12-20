package backup

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

// VerifyDir checks the SHA-256 of every file of m inside dir.
func VerifyDir(ctx context.Context, dir string, m Manifest) error {
	for _, f := range m.Files {
		if err := validName(f.Name); err != nil {
			return err
		}
		fh, err := os.Open(filepath.Join(dir, filepath.FromSlash(f.Name)))
		if err != nil {
			return fmt.Errorf("backup: verify %s: %w", f.Name, err)
		}
		h := newHashing(ctx, fh)
		_, err = io.Copy(io.Discard, h)
		fh.Close()
		if err != nil {
			return fmt.Errorf("backup: verify %s: %w", f.Name, err)
		}
		if h.sum() != strings.ToLower(f.SHA256) {
			return fmt.Errorf("%w: %s", ErrChecksum, f.Name)
		}
	}
	return nil
}

// Fetch resolves from and materializes the backup in dst: manifest.json, the
// database files and any extra files. from is one of
//
//   - a backup directory (it holds manifest.json),
//   - a directory of backups, from which the newest is taken,
//   - a dump file written by WriteDump,
//   - an s3://bucket/prefix URL, or s3://bucket/prefix/bk-<id> for one backup.
//     The S3 form needs opts[0] for the endpoint and keys; its URL field is
//     ignored.
//
// Every file named in the manifest is checked against its hash. Files are
// written through .tmp names and the manifest is renamed last.
func Fetch(ctx context.Context, from, dst string, opts ...Options) (Manifest, error) {
	if strings.HasPrefix(from, "s3://") {
		return fetchS3(ctx, from, dst, opts)
	}
	st, err := os.Stat(from)
	if err != nil {
		return Manifest{}, fmt.Errorf("backup: fetch: %w", err)
	}
	if !st.IsDir() {
		return fetchDump(ctx, from, dst)
	}
	if _, err := os.Stat(filepath.Join(from, ManifestName)); err == nil {
		return fetchDir(ctx, from, dst)
	}
	ms, err := Dir(from).List(ctx)
	if err != nil {
		return Manifest{}, err
	}
	if len(ms) == 0 {
		return Manifest{}, fmt.Errorf("backup: fetch: no complete backup in %s", from)
	}
	return fetchDir(ctx, filepath.Join(from, dirName(ms[0].BackupID)), dst)
}

// FetchBackup materializes the backup id of t in dst, as Fetch does for a
// source it resolves itself. t must implement FileLister.
func FetchBackup(ctx context.Context, t Target, id, dst string) (Manifest, error) {
	lister, ok := t.(FileLister)
	if !ok {
		return Manifest{}, errors.New("backup: fetch: the target cannot list the files of a backup")
	}
	names, err := lister.Files(ctx, id)
	if err != nil {
		return Manifest{}, err
	}
	open := func(name string) (io.ReadCloser, error) { return t.Open(ctx, id, name) }
	return materialize(ctx, open, names, dst)
}

func fetchDump(ctx context.Context, from, dst string) (Manifest, error) {
	f, err := os.Open(from)
	if err != nil {
		return Manifest{}, fmt.Errorf("backup: fetch: %w", err)
	}
	defer f.Close()
	m, err := ReadDump(ctx, f, dst)
	if err != nil {
		return Manifest{}, err
	}
	if err := VerifyDir(ctx, dst, m); err != nil {
		return Manifest{}, err
	}
	return m, nil
}

func fetchDir(ctx context.Context, dir, dst string) (Manifest, error) {
	names, err := dirFiles(ctx, dir)
	if err != nil {
		return Manifest{}, err
	}
	open := func(name string) (io.ReadCloser, error) {
		return os.Open(filepath.Join(dir, filepath.FromSlash(name)))
	}
	return materialize(ctx, open, names, dst)
}

func fetchS3(ctx context.Context, from, dst string, opts []Options) (Manifest, error) {
	if len(opts) == 0 {
		return Manifest{}, errors.New("backup: fetch from s3 needs the endpoint and keys")
	}
	o := opts[0]
	o.URL = from
	bucket, prefix, err := parseS3URL(from)
	if err != nil {
		return Manifest{}, err
	}
	id := ""
	if base := path.Base(prefix); prefix != "" && strings.HasPrefix(base, IDPrefix) {
		id = base
		o.URL = "s3://" + bucket + "/" + strings.TrimSuffix(strings.TrimSuffix(prefix, base), "/")
	}
	t, err := S3(o)
	if err != nil {
		return Manifest{}, err
	}
	if id == "" {
		if ct, e := NewCoordinatedTarget(o); e == nil {
			if raw, _, e := ct.ReadManifest(ctx); e == nil {
				m, e := DecodeManifest(raw)
				if e != nil {
					return Manifest{}, e
				}
				if e := VerifyObjects(ctx, ct, m); e != nil {
					return Manifest{}, e
				}
				objects, e := ct.ListObjects(ctx)
				if e != nil {
					return Manifest{}, e
				}
				want := make(map[string]bool, len(m.Files))
				for _, f := range m.Files {
					want[f.Name] = true
				}
				seen := make(map[string]bool, len(objects))
				for _, obj := range objects {
					if obj.Name == ManifestName {
						continue
					}
					if !want[obj.Name] {
						return Manifest{}, fmt.Errorf("backup: unexpected object %q", obj.Name)
					}
					seen[obj.Name] = true
				}
				for name := range want {
					if !seen[name] {
						return Manifest{}, fmt.Errorf("backup: manifest file %q is missing", name)
					}
				}
				names := make([]string, 0, len(m.Files))
				versions := make(map[string]string, len(m.Files))
				for _, f := range m.Files {
					names = append(names, f.Name)
					versions[f.Name] = f.VersionID
				}
				open := func(name string) (io.ReadCloser, error) { return ct.OpenFile(ctx, name, versions[name]) }
				return materialize(ctx, open, names, dst)
			}
		}
		ms, err := t.List(ctx)
		if err != nil {
			return Manifest{}, err
		}
		if len(ms) == 0 {
			return Manifest{}, fmt.Errorf("backup: fetch: no complete backup at %s", from)
		}
		id = ms[0].BackupID
	}
	names, err := t.(FileLister).Files(ctx, id)
	if err != nil {
		return Manifest{}, err
	}
	open := func(name string) (io.ReadCloser, error) { return t.Open(ctx, id, name) }
	return materialize(ctx, open, names, dst)
}

// materialize copies the backup that open serves into dst. names lists the
// files besides the manifest.
func materialize(ctx context.Context, open func(string) (io.ReadCloser, error), names []string, dst string) (Manifest, error) {
	mrc, err := open(ManifestName)
	if err != nil {
		return Manifest{}, fmt.Errorf("backup: fetch manifest: %w", err)
	}
	raw, err := io.ReadAll(io.LimitReader(mrc, maxManifestSize+1))
	mrc.Close()
	if err != nil {
		return Manifest{}, fmt.Errorf("backup: fetch manifest: %w", err)
	}
	if len(raw) > maxManifestSize {
		return Manifest{}, errors.New("backup: manifest is too large")
	}
	m, err := DecodeManifest(raw)
	if err != nil {
		return Manifest{}, err
	}
	if err := os.MkdirAll(dst, dirMode); err != nil {
		return Manifest{}, fmt.Errorf("backup: fetch: %w", err)
	}
	want := map[string]string{}
	for _, f := range m.Files {
		if err := validPutName(f.Name); err != nil {
			return Manifest{}, err
		}
		want[f.Name] = strings.ToLower(f.SHA256)
	}
	all := slices.Clone(names)
	for name := range want {
		if !slices.Contains(all, name) {
			all = append(all, name)
		}
	}
	slices.Sort(all)
	for _, name := range all {
		if err := validPutName(name); err != nil {
			return Manifest{}, err
		}
		if err := fetchFile(ctx, open, name, want[name], dst); err != nil {
			return Manifest{}, err
		}
	}
	p := filepath.Join(dst, ManifestName)
	if _, err := writeFileAtomic(ctx, p, bytes.NewReader(raw)); err != nil {
		return Manifest{}, fmt.Errorf("backup: write manifest: %w", err)
	}
	return m, nil
}

// fetchFile copies one file; with a non-empty sum it also checks the hash.
func fetchFile(ctx context.Context, open func(string) (io.ReadCloser, error), name, sum, dst string) error {
	rc, err := open(name)
	if err != nil {
		return fmt.Errorf("backup: fetch %s: %w", name, err)
	}
	defer rc.Close()
	p := filepath.Join(dst, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(p), dirMode); err != nil {
		return fmt.Errorf("backup: fetch %s: %w", name, err)
	}
	got, err := writeFileAtomic(ctx, p, rc)
	if err != nil {
		return fmt.Errorf("backup: fetch %s: %w", name, err)
	}
	if sum != "" && got != sum {
		os.Remove(p)
		return fmt.Errorf("%w: %s", ErrChecksum, name)
	}
	return nil
}
