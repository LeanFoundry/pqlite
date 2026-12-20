package backup

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path"
	"strconv"
	"strings"
	"sync"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
	"github.com/minio/minio-go/v7/pkg/encrypt"
)

// Options configures an S3 target.
type Options struct {
	URL          string
	Endpoint     string
	Region       string
	AccessKey    string
	SecretKey    string
	SessionToken string
	CAFile       string
	Encryption   string
	KMSKeyID     string
}

const defaultRegion = "us-east-1"

// s3PartSize is the part size of a file of unknown length: minio-go keeps one part in memory while it uploads, and
// 10,000 parts of it cap a file at 160 GiB.
const s3PartSize = 16 << 20

// S3 returns a target on an S3 compatible store. It signs with the static key
// pair only, never reads AWS_* variables, shared config or instance metadata,
// and addresses the bucket as resolveS3Address explains. Objects live under
// <prefix>/bk-<id>/<name>. S3 has no rename, so files are put directly under
// their final key and stay invisible until the manifest, which is put last,
// exists. List reads manifests only.
func S3(o Options) (Target, error) {
	if _, _, err := parseS3URL(o.URL); err != nil {
		return nil, err
	}
	if o.Endpoint == "" {
		return nil, errors.New("backup: s3 endpoint is required")
	}
	if o.AccessKey == "" || o.SecretKey == "" {
		return nil, errors.New("backup: s3 access key and secret key are required")
	}
	a, err := resolveS3Address(o.Endpoint, o.URL)
	if err != nil {
		return nil, err
	}
	region := o.Region
	if region == "" {
		region = defaultRegion
	}
	transport, err := s3Transport(o.CAFile)
	if err != nil {
		return nil, err
	}
	sse, err := serverSide(o.Encryption, o.KMSKeyID)
	if err != nil {
		return nil, err
	}
	c, err := minio.New(a.host, &minio.Options{Creds: credentials.NewStaticV4(o.AccessKey, o.SecretKey, o.SessionToken), Secure: a.secure, Region: region, BucketLookup: a.lookup(), Transport: transport})
	if err != nil {
		return nil, redactedError("connect", err, o.SecretKey)
	}
	return &s3Target{c: c, bucket: a.bucket, prefix: a.prefix, secret: o.SecretKey, sse: sse}, nil
}

func s3Transport(caFile string) (http.RoundTripper, error) {
	if caFile == "" {
		return http.DefaultTransport, nil
	}
	pem, err := os.ReadFile(caFile)
	if err != nil {
		return nil, fmt.Errorf("backup: read s3 CA file: %w", err)
	}
	pool, err := x509.SystemCertPool()
	if err != nil {
		pool = x509.NewCertPool()
	}
	if !pool.AppendCertsFromPEM(pem) {
		return nil, fmt.Errorf("backup: s3 CA file contains no certificates")
	}
	base, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		return nil, errors.New("backup: unexpected default HTTP transport")
	}
	t := base.Clone()
	t.TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
	return t, nil
}

func serverSide(kind, keyID string) (encrypt.ServerSide, error) {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "", "none":
		return nil, nil
	case "sse-s3", "aes256":
		return encrypt.NewSSE(), nil
	case "sse-kms", "aws:kms":
		if keyID == "" {
			return nil, errors.New("backup: KMS key ID is required for SSE-KMS")
		}
		return encrypt.NewSSEKMS(keyID, nil)
	default:
		return nil, fmt.Errorf("backup: unsupported s3 encryption %q", kind)
	}
}

func parseS3URL(raw string) (bucket, prefix string, err error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "s3" || u.Host == "" || u.RawQuery != "" || u.Fragment != "" {
		return "", "", fmt.Errorf("backup: %q is not an s3://bucket/prefix URL", raw)
	}
	prefix = strings.Trim(path.Clean("/"+u.Path), "/")
	return u.Host, prefix, nil
}

func parseEndpoint(e string) (host string, secure bool, err error) {
	if !strings.Contains(e, "://") {
		return e, true, nil
	}
	u, err := url.Parse(e)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") ||
		(u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.User != nil {
		return "", false, fmt.Errorf("backup: %q is not a valid s3 endpoint", e)
	}
	return u.Host, u.Scheme == "https", nil
}

type s3Target struct {
	c      *minio.Client
	bucket string
	prefix string
	secret string
	sse    encrypt.ServerSide
}

// s3Error carries a message with the secret key removed. Unwrap gives the
// original error for errors.Is and errors.As.
type s3Error struct {
	msg      string
	err      error
	notFound bool
}

func (e *s3Error) Error() string { return e.msg }
func (e *s3Error) Unwrap() error { return e.err }
func (e *s3Error) Is(target error) bool {
	return e.notFound && target == fs.ErrNotExist
}

func redactedError(op string, err error, secret string) error {
	if err == nil {
		return nil
	}
	msg := err.Error()
	if secret != "" {
		msg = strings.ReplaceAll(msg, secret, "***")
		msg = strings.ReplaceAll(msg, url.QueryEscape(secret), "***")
		msg = strings.ReplaceAll(msg, url.PathEscape(secret), "***")
	}
	resp := minio.ToErrorResponse(err)
	// Name the store's verdict, such as NoSuchBucket or AccessDenied, so an
	// operator can tell a missing bucket from missing permissions.
	var detail []string
	if resp.Code != "" {
		detail = append(detail, resp.Code)
	}
	if resp.StatusCode != 0 {
		detail = append(detail, "HTTP "+strconv.Itoa(resp.StatusCode))
	}
	if resp.BucketName != "" {
		detail = append(detail, "bucket "+resp.BucketName)
	}
	if len(detail) > 0 {
		msg += " (" + strings.Join(detail, ", ") + ")"
	}
	return &s3Error{
		msg:      "backup: s3 " + op + ": " + msg,
		err:      err,
		notFound: resp.Code == "NoSuchKey" || resp.Code == "NotFound",
	}
}

func (t *s3Target) fail(op string, err error) error { return redactedError(op, err, t.secret) }

// key returns the object key of name in backup id; name may be empty.
func (t *s3Target) key(id, name string) string {
	k := dirName(id)
	if name != "" {
		k += "/" + name
	}
	if t.prefix != "" {
		k = t.prefix + "/" + k
	}
	return k
}

// listPrefix is the key prefix that holds all backups.
func (t *s3Target) listPrefix() string {
	if t.prefix == "" {
		return ""
	}
	return t.prefix + "/"
}

func (t *s3Target) Create(ctx context.Context, id string) (Writer, error) {
	if err := validID(id); err != nil {
		return nil, err
	}
	_, err := t.c.StatObject(ctx, t.bucket, t.key(id, ManifestName), minio.StatObjectOptions{})
	if err == nil {
		return nil, fmt.Errorf("backup: %s already exists", dirName(id))
	}
	if !errors.Is(t.fail("stat", err), fs.ErrNotExist) {
		return nil, t.fail("create", err)
	}
	return &s3Writer{t: t, id: id, sums: sumTracker{}}, nil
}

func (t *s3Target) List(ctx context.Context) ([]Manifest, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var ids []string
	for o := range t.c.ListObjects(ctx, t.bucket, minio.ListObjectsOptions{Prefix: t.listPrefix(), Recursive: false}) {
		if o.Err != nil {
			return nil, t.fail("list", o.Err)
		}
		if !strings.HasSuffix(o.Key, "/") {
			continue
		}
		seg := path.Base(strings.TrimSuffix(o.Key, "/"))
		if strings.HasPrefix(seg, IDPrefix) {
			ids = append(ids, seg)
		}
	}
	var out []Manifest
	for _, id := range ids {
		b, err := t.readAll(ctx, id, ManifestName)
		if errors.Is(err, fs.ErrNotExist) {
			continue // incomplete: no manifest
		}
		if err != nil {
			return nil, err
		}
		m, err := DecodeManifest(b)
		if err != nil || dirName(m.BackupID) != id {
			continue
		}
		out = append(out, m)
	}
	sortNewestFirst(out)
	return out, nil
}

func (t *s3Target) readAll(ctx context.Context, id, name string) ([]byte, error) {
	rc, err := t.Open(ctx, id, name)
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	b, err := io.ReadAll(rc)
	if err != nil {
		return nil, t.fail("read "+name, err)
	}
	return b, nil
}

func (t *s3Target) Open(ctx context.Context, id, name string) (io.ReadCloser, error) {
	if err := validID(id); err != nil {
		return nil, err
	}
	if err := validName(name); err != nil {
		return nil, err
	}
	obj, err := t.c.GetObject(ctx, t.bucket, t.key(id, name), minio.GetObjectOptions{})
	if err != nil {
		return nil, t.fail("get "+name, err)
	}
	if _, err := obj.Stat(); err != nil {
		obj.Close()
		return nil, t.fail("get "+name, err)
	}
	return s3Reader{obj: obj, t: t, name: name}, nil
}

// s3Reader redacts read errors.
type s3Reader struct {
	obj  *minio.Object
	t    *s3Target
	name string
}

func (r s3Reader) Read(p []byte) (int, error) {
	n, err := r.obj.Read(p)
	if err != nil && err != io.EOF {
		err = r.t.fail("read "+r.name, err)
	}
	return n, err
}

func (r s3Reader) Close() error { return r.obj.Close() }

// objects lists every key of backup id.
func (t *s3Target) objects(ctx context.Context, id string) ([]string, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var keys []string
	for o := range t.c.ListObjects(ctx, t.bucket, minio.ListObjectsOptions{Prefix: t.key(id, "") + "/", Recursive: true}) {
		if o.Err != nil {
			return nil, t.fail("list", o.Err)
		}
		keys = append(keys, o.Key)
	}
	return keys, nil
}

// Files lists the files of a backup except the manifest.
func (t *s3Target) Files(ctx context.Context, id string) ([]string, error) {
	if err := validID(id); err != nil {
		return nil, err
	}
	keys, err := t.objects(ctx, id)
	if err != nil {
		return nil, err
	}
	base := t.key(id, "") + "/"
	var out []string
	for _, k := range keys {
		name := strings.TrimPrefix(k, base)
		if name == ManifestName || validName(name) != nil {
			continue
		}
		out = append(out, name)
	}
	return out, nil
}

// Delete removes every object of the backup, the manifest first.
func (t *s3Target) Delete(ctx context.Context, id string) error {
	if err := validID(id); err != nil {
		return err
	}
	keys, err := t.objects(ctx, id)
	if err != nil {
		return err
	}
	manifest := t.key(id, ManifestName)
	ordered := make([]string, 0, len(keys))
	for _, k := range keys {
		if k == manifest {
			ordered = append([]string{k}, ordered...)
		} else {
			ordered = append(ordered, k)
		}
	}
	return t.removeAll(ctx, ordered)
}

func (t *s3Target) removeAll(ctx context.Context, keys []string) error {
	for _, k := range keys {
		if err := t.c.RemoveObject(ctx, t.bucket, k, minio.RemoveObjectOptions{}); err != nil {
			if errors.Is(t.fail("delete", err), fs.ErrNotExist) {
				continue
			}
			return t.fail("delete", err)
		}
	}
	return nil
}

func (t *s3Target) Free(context.Context) (uint64, bool) { return 0, false }

type s3Writer struct {
	t  *s3Target
	id string

	mu     sync.Mutex
	sums   sumTracker
	keys   []string
	closed bool
}

func (w *s3Writer) Put(ctx context.Context, name string, r io.Reader) (string, error) {
	if err := validPutName(name); err != nil {
		return "", err
	}
	w.mu.Lock()
	closed := w.closed
	w.mu.Unlock()
	if closed {
		return "", errors.New("backup: writer is closed")
	}
	key := w.t.key(w.id, name)
	h := newHashing(ctx, r)
	w.mu.Lock()
	w.keys = append(w.keys, key) // recorded first so Abort removes a partly written object
	w.mu.Unlock()
	opts := minio.PutObjectOptions{ServerSideEncryption: w.t.sse, PartSize: s3PartSize}
	if _, err := w.t.c.PutObject(ctx, w.t.bucket, key, h, -1, opts); err != nil {
		return "", w.t.fail("put "+name, err)
	}
	sum := h.sum()
	w.mu.Lock()
	w.sums[name] = sum
	w.mu.Unlock()
	return sum, nil
}

func (w *s3Writer) Commit(ctx context.Context, m Manifest) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return errors.New("backup: writer is closed")
	}
	if m.BackupID == "" {
		m.BackupID = w.id
	} else if dirName(m.BackupID) != dirName(w.id) {
		return fmt.Errorf("backup: manifest id %q differs from backup %q", m.BackupID, w.id)
	}
	m, err := w.sums.seal(m)
	if err != nil {
		return err
	}
	b, err := EncodeManifest(m)
	if err != nil {
		return err
	}
	key := w.t.key(w.id, ManifestName)
	w.keys = append(w.keys, key)
	opts := minio.PutObjectOptions{ContentType: "application/json", ServerSideEncryption: w.t.sse}
	if _, err := w.t.c.PutObject(ctx, w.t.bucket, key, bytes.NewReader(b), int64(len(b)), opts); err != nil {
		return w.t.fail("put manifest", err)
	}
	w.closed = true
	return nil
}

func (w *s3Writer) Abort(ctx context.Context) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return nil
	}
	w.closed = true
	return w.t.removeAll(ctx, w.keys)
}
