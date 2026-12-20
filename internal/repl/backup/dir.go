package backup

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

const (
	dirMode  = 0o750
	fileMode = 0o640
)

// Dir returns a target that keeps each backup in <path>/bk-<id>/. Files are
// written to a .tmp name and renamed, and manifest.json is renamed last. A
// backup directory without a manifest is never listed and is removed by the
// next Create or Prune.
func Dir(path string) Target {
	return &dirTarget{root: path, active: map[string]struct{}{}}
}

type dirTarget struct {
	root string

	mu     sync.Mutex
	active map[string]struct{} // directory names with a writer in this process
}

func (d *dirTarget) path(id string) (string, error) {
	if err := validID(id); err != nil {
		return "", err
	}
	return filepath.Join(d.root, dirName(id)), nil
}

func (d *dirTarget) Create(ctx context.Context, id string) (Writer, error) {
	dir, err := d.path(id)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(d.root, dirMode); err != nil {
		return nil, fmt.Errorf("backup: create target directory: %w", err)
	}
	name := dirName(id)
	d.mu.Lock()
	if _, busy := d.active[name]; busy {
		d.mu.Unlock()
		return nil, fmt.Errorf("backup: %s is being written", name)
	}
	d.active[name] = struct{}{}
	d.mu.Unlock()
	// Released once: a failed Commit releases the name, and a later Abort must
	// not release it again from a writer that Create has since handed out.
	var once sync.Once
	release := func() {
		once.Do(func() {
			d.mu.Lock()
			delete(d.active, name)
			d.mu.Unlock()
		})
	}

	if err := d.Clean(ctx); err != nil {
		release()
		return nil, err
	}
	if _, err := os.Stat(filepath.Join(dir, ManifestName)); err == nil {
		release()
		return nil, fmt.Errorf("backup: %s already exists", name)
	}
	if err := os.Mkdir(dir, dirMode); err != nil {
		release()
		return nil, fmt.Errorf("backup: create backup directory: %w", err)
	}
	return &dirWriter{t: d, id: id, dir: dir, release: release, sums: sumTracker{}, dirs: map[string]struct{}{}}, nil
}

// Clean removes backup directories that have no manifest and no writer here.
func (d *dirTarget) Clean(ctx context.Context) error {
	entries, err := os.ReadDir(d.root)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("backup: list target directory: %w", err)
	}
	var errs []error
	for _, e := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !e.IsDir() || !strings.HasPrefix(e.Name(), IDPrefix) {
			continue
		}
		d.mu.Lock()
		_, busy := d.active[e.Name()]
		d.mu.Unlock()
		if busy {
			continue
		}
		dir := filepath.Join(d.root, e.Name())
		if _, err := os.Stat(filepath.Join(dir, ManifestName)); err == nil {
			continue
		} else if !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, err)
			continue
		}
		if err := os.RemoveAll(dir); err != nil {
			errs = append(errs, fmt.Errorf("backup: remove incomplete backup: %w", err))
		}
	}
	return errors.Join(errs...)
}

func (d *dirTarget) List(ctx context.Context) ([]Manifest, error) {
	entries, err := os.ReadDir(d.root)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("backup: list target directory: %w", err)
	}
	var out []Manifest
	for _, e := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !e.IsDir() || !strings.HasPrefix(e.Name(), IDPrefix) {
			continue
		}
		b, err := os.ReadFile(filepath.Join(d.root, e.Name(), ManifestName))
		if err != nil {
			continue // incomplete: no manifest
		}
		m, err := DecodeManifest(b)
		if err != nil || dirName(m.BackupID) != e.Name() {
			continue
		}
		out = append(out, m)
	}
	sortNewestFirst(out)
	return out, nil
}

func (d *dirTarget) Open(ctx context.Context, id, name string) (io.ReadCloser, error) {
	dir, err := d.path(id)
	if err != nil {
		return nil, err
	}
	if err := validName(name); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return os.Open(filepath.Join(dir, filepath.FromSlash(name)))
}

// Files lists the files of a complete backup except the manifest.
func (d *dirTarget) Files(ctx context.Context, id string) ([]string, error) {
	dir, err := d.path(id)
	if err != nil {
		return nil, err
	}
	return dirFiles(ctx, dir)
}

// dirFiles walks dir and returns slash names, skipping the manifest and .tmp files.
func dirFiles(ctx context.Context, dir string) ([]string, error) {
	var out []string
	err := filepath.WalkDir(dir, func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if !e.Type().IsRegular() {
			return nil
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		name := filepath.ToSlash(rel)
		if name == ManifestName || strings.HasSuffix(name, tmpSuffix) {
			return nil
		}
		out = append(out, name)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("backup: list backup files: %w", err)
	}
	return out, nil
}

func (d *dirTarget) Delete(ctx context.Context, id string) error {
	dir, err := d.path(id)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	d.mu.Lock()
	_, busy := d.active[dirName(id)]
	d.mu.Unlock()
	if busy {
		return fmt.Errorf("backup: %s is being written", dirName(id))
	}
	// The manifest goes first so the backup disappears from List at once.
	if err := os.Remove(filepath.Join(dir, ManifestName)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("backup: delete manifest: %w", err)
	}
	if err := os.RemoveAll(dir); err != nil {
		return fmt.Errorf("backup: delete backup: %w", err)
	}
	return syncDir(d.root)
}

func (d *dirTarget) Free(context.Context) (uint64, bool) {
	root := d.root
	for {
		if _, err := os.Stat(root); err == nil {
			break
		}
		parent := filepath.Dir(root)
		if parent == root {
			return 0, false
		}
		root = parent
	}
	return freeBytes(root)
}

type dirWriter struct {
	t       *dirTarget
	id      string
	dir     string
	release func()

	mu     sync.Mutex
	sums   sumTracker
	dirs   map[string]struct{} // directories holding written files
	closed bool
}

func (w *dirWriter) Put(ctx context.Context, name string, r io.Reader) (string, error) {
	if err := validPutName(name); err != nil {
		return "", err
	}
	w.mu.Lock()
	closed := w.closed
	w.mu.Unlock()
	if closed {
		return "", errors.New("backup: writer is closed")
	}
	p := filepath.Join(w.dir, filepath.FromSlash(name))
	parent := filepath.Dir(p)
	if err := os.MkdirAll(parent, dirMode); err != nil {
		return "", fmt.Errorf("backup: create %s: %w", name, err)
	}
	sum, err := writeFileAtomic(ctx, p, r)
	if err != nil {
		return "", fmt.Errorf("backup: put %s: %w", name, err)
	}
	w.mu.Lock()
	w.sums[name] = sum
	w.dirs[parent] = struct{}{}
	w.mu.Unlock()
	return sum, nil
}

// writeFileAtomic writes r to p through p.tmp and returns the content hash.
func writeFileAtomic(ctx context.Context, p string, r io.Reader) (string, error) {
	tmp := p + tmpSuffix
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, fileMode)
	if err != nil {
		return "", err
	}
	h := newHashing(ctx, r)
	_, err = io.Copy(f, h)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, p)
	}
	if err != nil {
		os.Remove(tmp)
		return "", err
	}
	return h.sum(), nil
}

// Commit releases the backup's name even when it fails, so Delete can remove
// what it left; Abort still discards the files.
func (w *dirWriter) Commit(ctx context.Context, m Manifest) (err error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return errors.New("backup: writer is closed")
	}
	defer func() {
		if err != nil {
			w.release()
		}
	}()
	if m.BackupID == "" {
		m.BackupID = w.id
	} else if dirName(m.BackupID) != dirName(w.id) {
		return fmt.Errorf("backup: manifest id %q differs from backup %q", m.BackupID, w.id)
	}
	m, err = w.sums.seal(m)
	if err != nil {
		return err
	}
	b, err := EncodeManifest(m)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	for d := range w.dirs {
		if err := syncDir(d); err != nil {
			return fmt.Errorf("backup: sync directory: %w", err)
		}
	}
	if _, err := writeFileAtomic(ctx, filepath.Join(w.dir, ManifestName), bytes.NewReader(b)); err != nil {
		return fmt.Errorf("backup: write manifest: %w", err)
	}
	if err := syncDir(w.dir); err != nil {
		return fmt.Errorf("backup: sync directory: %w", err)
	}
	if err := syncDir(w.t.root); err != nil {
		return fmt.Errorf("backup: sync directory: %w", err)
	}
	w.closed = true
	w.release()
	return nil
}

func (w *dirWriter) Abort(context.Context) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return nil
	}
	w.closed = true
	defer w.release()
	if err := os.RemoveAll(w.dir); err != nil {
		return fmt.Errorf("backup: abort: %w", err)
	}
	return nil
}

func syncDir(p string) error {
	d, err := os.Open(p)
	if err != nil {
		return err
	}
	err = d.Sync()
	if cerr := d.Close(); err == nil {
		err = cerr
	}
	return err
}
