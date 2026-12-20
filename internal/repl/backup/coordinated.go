package backup

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"strings"

	"github.com/minio/minio-go/v7"
)

type coordinatedS3 struct {
	t      *s3Target
	prefix string
}

// NewCoordinatedTarget creates an exact-attempt target. URL must be s3://bucket/prefix/attempt.
func NewCoordinatedTarget(o Options) (CoordinatedTarget, error) {
	if _, _, err := parseS3URL(o.URL); err != nil {
		return nil, err
	}
	if o.Endpoint == "" || o.AccessKey == "" || o.SecretKey == "" {
		return nil, errors.New("backup: coordinated s3 credentials and endpoint are required")
	}
	base, err := S3(o)
	if err != nil {
		return nil, err
	}
	// The attempt prefix is the resolved key prefix, which keeps the target
	// bucket segment when the endpoint names the bucket in its host.
	t := base.(*s3Target)
	return &coordinatedS3{t: t, prefix: strings.Trim(t.prefix, "/")}, nil
}
func (c *coordinatedS3) key(name string) string {
	if c.prefix == "" {
		return name
	}
	return c.prefix + "/" + name
}
func (c *coordinatedS3) PutFile(ctx context.Context, name string, r io.Reader, size int64) (Object, error) {
	if err := validPutName(name); err != nil {
		return Object{}, err
	}
	h := sha256.New()
	rc := io.TeeReader(r, h)
	opts := minio.PutObjectOptions{ServerSideEncryption: c.t.sse}
	info, err := c.t.c.PutObject(ctx, c.t.bucket, c.key(name), rc, size, opts)
	if err != nil {
		return Object{}, c.t.fail("put "+name, err)
	}
	return Object{Name: name, Key: c.key(name), Size: info.Size, SHA256: hex.EncodeToString(h.Sum(nil)), VersionID: info.VersionID}, nil
}
func (c *coordinatedS3) OpenFile(ctx context.Context, name, version string) (io.ReadCloser, error) {
	if err := validName(name); err != nil {
		return nil, err
	}
	o := minio.GetObjectOptions{}
	if version != "" {
		o.VersionID = version
	}
	x, err := c.t.c.GetObject(ctx, c.t.bucket, c.key(name), o)
	if err != nil {
		return nil, c.t.fail("get "+name, err)
	}
	if _, err = x.Stat(); err != nil {
		x.Close()
		return nil, c.t.fail("get "+name, err)
	}
	return x, nil
}

// Publish writes the manifest only if none exists. It asks the store for a
// conditional write (If-None-Match: *). Stores that reject that header as not
// implemented, such as Alibaba OSS, get a read-then-write instead: an existing
// manifest is never replaced, and the leader's term fence plus the replicated,
// immutable manifest bytes make a concurrent writer of different bytes
// impossible; the caller re-reads and compares the stored manifest either way.
func (c *coordinatedS3) Publish(ctx context.Context, raw []byte) (Object, error) {
	o := minio.PutObjectOptions{ContentType: "application/json", ServerSideEncryption: c.t.sse}
	o.SetMatchETagExcept("*")
	info, err := c.t.c.PutObject(ctx, c.t.bucket, c.key(ManifestName), bytes.NewReader(raw), int64(len(raw)), o)
	if err != nil && unsupportedConditionalWrite(err) {
		existing, obj, e := c.ReadManifest(ctx)
		switch {
		case e == nil && bytes.Equal(existing, raw):
			return obj, nil
		case e == nil:
			return Object{}, errors.New("backup: publish manifest: a different manifest already exists")
		case !errors.Is(e, fs.ErrNotExist):
			return Object{}, e
		}
		o = minio.PutObjectOptions{ContentType: "application/json", ServerSideEncryption: c.t.sse}
		info, err = c.t.c.PutObject(ctx, c.t.bucket, c.key(ManifestName), bytes.NewReader(raw), int64(len(raw)), o)
	}
	if err != nil {
		if existing, obj, e := c.ReadManifest(ctx); e == nil && bytes.Equal(existing, raw) {
			return obj, nil
		}
		return Object{}, c.t.fail("publish manifest", err)
	}
	return Object{Name: ManifestName, Key: c.key(ManifestName), Size: info.Size, SHA256: sumBytes(raw), VersionID: info.VersionID}, nil
}
func (c *coordinatedS3) ReadManifest(ctx context.Context) ([]byte, Object, error) {
	o, err := c.t.c.GetObject(ctx, c.t.bucket, c.key(ManifestName), minio.GetObjectOptions{})
	if err != nil {
		return nil, Object{}, c.t.fail("get manifest", err)
	}
	defer o.Close()
	st, err := o.Stat()
	if err != nil {
		return nil, Object{}, c.t.fail("stat manifest", err)
	}
	if st.Size > maxManifestSize {
		return nil, Object{}, errors.New("backup: manifest is too large")
	}
	b, err := io.ReadAll(io.LimitReader(o, maxManifestSize+1))
	if err != nil {
		return nil, Object{}, c.t.fail("read manifest", err)
	}
	if len(b) > maxManifestSize {
		return nil, Object{}, errors.New("backup: manifest is too large")
	}
	return b, Object{Name: ManifestName, Key: c.key(ManifestName), Size: int64(len(b)), SHA256: sumBytes(b), VersionID: st.VersionID}, nil
}
func (c *coordinatedS3) ListObjects(ctx context.Context) ([]Object, error) {
	return c.listObjects(ctx, true)
}
func (c *coordinatedS3) listObjects(ctx context.Context, versions bool) ([]Object, error) {
	var out []Object
	for x := range c.t.c.ListObjects(ctx, c.t.bucket, minio.ListObjectsOptions{Prefix: c.prefix + "/", Recursive: true, WithVersions: versions}) {
		if x.Err != nil {
			if versions && unsupportedVersions(x.Err) {
				return c.listObjects(ctx, false)
			}
			return nil, c.t.fail("list", x.Err)
		}
		n := strings.TrimPrefix(x.Key, c.prefix+"/")
		out = append(out, Object{Name: n, Key: x.Key, Size: x.Size, VersionID: x.VersionID})
	}
	return out, nil
}

// unsupportedConditionalWrite reports a store that refuses If-None-Match on PUT.
func unsupportedConditionalWrite(err error) bool {
	r := minio.ToErrorResponse(err)
	return r.Code == "NotImplemented" || r.StatusCode == http.StatusNotImplemented
}
func unsupportedVersions(err error) bool {
	r := minio.ToErrorResponse(err)
	return r.Code == "NotImplemented" || r.Code == "InvalidRequest" || r.Code == "MethodNotAllowed"
}
func (c *coordinatedS3) DeleteObjects(osctx context.Context, os []Object) error {
	for _, x := range os {
		if err := validName(x.Name); err != nil {
			return err
		}
		if x.Key != "" && x.Key != c.key(x.Name) {
			return errors.New("backup: object key outside target prefix")
		}
		o := minio.RemoveObjectOptions{VersionID: x.VersionID}
		if e := c.t.c.RemoveObject(osctx, c.t.bucket, c.key(x.Name), o); e != nil && !errors.Is(c.t.fail("delete", e), fs.ErrNotExist) {
			return c.t.fail("delete", e)
		}
	}
	return nil
}
func (c *coordinatedS3) AbortMultipart(ctx context.Context) error {
	prefix := c.prefix + "/"
	for x := range c.t.c.ListIncompleteUploads(ctx, c.t.bucket, prefix, true) {
		if x.Err != nil {
			return c.t.fail("list multipart", x.Err)
		}
		if !strings.HasPrefix(x.Key, prefix) {
			continue
		}
		if err := c.t.c.RemoveIncompleteUpload(ctx, c.t.bucket, x.Key); err != nil && !errors.Is(c.t.fail("abort multipart", err), fs.ErrNotExist) {
			return c.t.fail("abort multipart", err)
		}
	}
	return nil
}
func sumBytes(b []byte) string { return fmt.Sprintf("%x", sha256.Sum256(b)) }
func VerifyObjects(ctx context.Context, t CoordinatedTarget, m Manifest) error {
	for _, f := range m.Files {
		r, e := t.OpenFile(ctx, f.Name, f.VersionID)
		if e != nil {
			return e
		}
		h := sha256.New()
		n, e := io.Copy(h, r)
		r.Close()
		if e != nil {
			return e
		}
		if f.Size > 0 && n != f.Size {
			return fmt.Errorf("backup: size mismatch %s", f.Name)
		}
		if f.SHA256 != "" && hex.EncodeToString(h.Sum(nil)) != strings.ToLower(f.SHA256) {
			return fmt.Errorf("%w: %s", ErrChecksum, f.Name)
		}
	}
	return nil
}
