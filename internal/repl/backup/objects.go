package backup

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/minio/minio-go/v7"
)

// ObjectInfo is one object of an Objects store.
type ObjectInfo struct {
	Key  string // relative to the root of the store
	Size int64
}

// Objects is a store of immutable objects by key under the root of a target, next to its backups (bk-*/): the S3
// stream puts its segments under log/. A key is a slash path with no "." or ".." element.
type Objects interface {
	// PutIfAbsent stores the r of size bytes at key unless the key exists, and says whether it did. r is read from
	// its start and may be read again.
	PutIfAbsent(ctx context.Context, key string, r io.ReadSeeker, size int64) (created bool, err error)
	// List returns the objects whose key starts with prefix, in key order.
	List(ctx context.Context, prefix string) ([]ObjectInfo, error)
	// Open reads an object; a missing one is an error that matches fs.ErrNotExist.
	Open(ctx context.Context, key string) (io.ReadCloser, error)
	// Delete removes an object; a missing one is not an error.
	Delete(ctx context.Context, key string) error
}

func validObjectKey(key string) error {
	if err := validName(key); err != nil || strings.HasSuffix(key, "/") {
		return fmt.Errorf("backup: invalid object key %q", key)
	}
	return nil
}

// S3Objects returns the Objects store at the s3:// root of o, which signs and addresses as S3 does.
func S3Objects(o Options) (Objects, error) {
	t, err := S3(o)
	if err != nil {
		return nil, err
	}
	return s3Objects{t.(*s3Target)}, nil
}

// s3Objects is the Objects of an s3Target, whose own List, Open and Delete are for backups.
type s3Objects struct{ t *s3Target }

func (t *s3Target) objectKey(key string) string {
	if t.prefix == "" {
		return key
	}
	return t.prefix + "/" + key
}

// PutIfAbsent asks the store for a conditional write (If-None-Match: *), as the coordinated Publish does, and takes
// a 412 as "the key exists". A store that refuses the header as not implemented gets a HEAD and then a plain PUT.
func (so s3Objects) PutIfAbsent(ctx context.Context, key string, r io.ReadSeeker, size int64) (bool, error) {
	t := so.t
	if err := validObjectKey(key); err != nil {
		return false, err
	}
	full := t.objectKey(key)
	o := minio.PutObjectOptions{ServerSideEncryption: t.sse}
	o.SetMatchETagExcept("*")
	_, err := t.c.PutObject(ctx, t.bucket, full, r, size, o)
	switch {
	case err == nil:
		return true, nil
	case minio.ToErrorResponse(err).StatusCode == http.StatusPreconditionFailed:
		return false, nil
	case !unsupportedConditionalWrite(err):
		return false, t.fail("put "+key, err)
	}
	if _, err := t.c.StatObject(ctx, t.bucket, full, minio.StatObjectOptions{}); err == nil {
		return false, nil
	} else if !errors.Is(t.fail("stat", err), fs.ErrNotExist) {
		return false, t.fail("stat "+key, err)
	}
	if _, err := r.Seek(0, io.SeekStart); err != nil {
		return false, err
	}
	if _, err := t.c.PutObject(ctx, t.bucket, full, r, size, minio.PutObjectOptions{ServerSideEncryption: t.sse}); err != nil {
		return false, t.fail("put "+key, err)
	}
	return true, nil
}

func (so s3Objects) List(ctx context.Context, prefix string) ([]ObjectInfo, error) {
	t := so.t
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var out []ObjectInfo
	root := t.objectKey("")
	for o := range t.c.ListObjects(ctx, t.bucket, minio.ListObjectsOptions{Prefix: t.objectKey(prefix), Recursive: true}) {
		if o.Err != nil {
			return nil, t.fail("list", o.Err)
		}
		out = append(out, ObjectInfo{Key: strings.TrimPrefix(o.Key, root), Size: o.Size})
	}
	return out, nil
}

func (so s3Objects) Open(ctx context.Context, key string) (io.ReadCloser, error) {
	t := so.t
	if err := validObjectKey(key); err != nil {
		return nil, err
	}
	obj, err := t.c.GetObject(ctx, t.bucket, t.objectKey(key), minio.GetObjectOptions{})
	if err != nil {
		return nil, t.fail("get "+key, err)
	}
	if _, err := obj.Stat(); err != nil {
		obj.Close()
		return nil, t.fail("get "+key, err)
	}
	return s3Reader{obj: obj, t: t, name: key}, nil
}

func (so s3Objects) Delete(ctx context.Context, key string) error {
	t := so.t
	if err := validObjectKey(key); err != nil {
		return err
	}
	return t.removeAll(ctx, []string{t.objectKey(key)})
}

// DirObjects returns the Objects store in the local directory dir, the root of a Dir target.
func DirObjects(dir string) Objects { return dirObjects{dir} }

type dirObjects struct{ root string }

// dirTempPrefix starts the name of a file that PutIfAbsent is still writing; List does not show it.
const dirTempPrefix = ".put-"

func (d dirObjects) path(key string) (string, error) {
	if err := validObjectKey(key); err != nil {
		return "", err
	}
	return filepath.Join(d.root, filepath.FromSlash(key)), nil
}

// PutIfAbsent writes r to a temporary file next to the key and links it to the key, which fails if the key exists,
// so a reader never sees part of an object.
func (d dirObjects) PutIfAbsent(ctx context.Context, key string, r io.ReadSeeker, size int64) (bool, error) {
	p, err := d.path(key)
	if err != nil {
		return false, err
	}
	if err := os.MkdirAll(filepath.Dir(p), dirMode); err != nil {
		return false, err
	}
	tmp, err := os.CreateTemp(filepath.Dir(p), dirTempPrefix+"*")
	if err != nil {
		return false, err
	}
	defer os.Remove(tmp.Name())
	n, err := io.Copy(tmp, ctxReader{ctx, r})
	if err == nil && n != size {
		err = fmt.Errorf("backup: object %s is %d bytes, want %d", key, n, size)
	}
	if err == nil {
		err = tmp.Sync()
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return false, err
	}
	if err := os.Chmod(tmp.Name(), fileMode); err != nil {
		return false, err
	}
	switch err := os.Link(tmp.Name(), p); {
	case err == nil:
		return true, nil
	case errors.Is(err, fs.ErrExist):
		return false, nil
	default:
		return false, err
	}
}

func (d dirObjects) List(ctx context.Context, prefix string) ([]ObjectInfo, error) {
	if prefix != "" {
		if err := validName(strings.TrimSuffix(prefix, "/")); err != nil {
			return nil, fmt.Errorf("backup: invalid object prefix %q", prefix)
		}
	}
	// The directories the prefix names are walked; the rest of it filters the names.
	from := filepath.Join(d.root, filepath.FromSlash(prefix[:strings.LastIndex(prefix, "/")+1]))
	var out []ObjectInfo
	err := filepath.WalkDir(from, func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if e.IsDir() || strings.HasPrefix(e.Name(), dirTempPrefix) {
			return nil
		}
		rel, err := filepath.Rel(d.root, p)
		if err != nil {
			return err
		}
		key := filepath.ToSlash(rel)
		if !strings.HasPrefix(key, prefix) {
			return nil
		}
		info, err := e.Info()
		if err != nil {
			return err
		}
		out = append(out, ObjectInfo{Key: key, Size: info.Size()})
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out, nil
}

func (d dirObjects) Open(ctx context.Context, key string) (io.ReadCloser, error) {
	p, err := d.path(key)
	if err != nil {
		return nil, err
	}
	return os.Open(p)
}

func (d dirObjects) Delete(ctx context.Context, key string) error {
	p, err := d.path(key)
	if err != nil {
		return err
	}
	if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}
