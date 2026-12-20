package backup

import (
	"bufio"
	"bytes"
	"crypto/md5"
	"encoding/hex"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeS3 is a small in-process S3 server for one bucket with path-style
// addressing. It supports object PUT (including the aws-chunked streaming
// payload that minio-go uses over plain HTTP), GET with ranges, HEAD, DELETE,
// multipart upload, If-None-Match: * on PUT (412 when the key exists), and ListObjectsV2 with prefix, delimiter, paging and URL
// encoding.
type fakeS3 struct {
	t      *testing.T
	srv    *httptest.Server
	bucket string
	access string
	pageSz int // max keys per listing page; 0 means 1000

	mu       sync.Mutex
	objects  map[string]*fakeObject
	uploads  map[string]map[int][]byte // upload id -> part number -> data
	uploadKy map[string]string
	nextID   int
	accesses []string                                        // access key id of every request
	hook     func(r *http.Request) (status int, body string) // fault injection; status 0 passes through
	requests []string
}

type fakeObject struct {
	data    []byte
	etag    string
	modTime time.Time
}

func newFakeS3(t *testing.T, bucket, access string) *fakeS3 {
	f := &fakeS3{
		t: t, bucket: bucket, access: access,
		objects:  map[string]*fakeObject{},
		uploads:  map[string]map[int][]byte{},
		uploadKy: map[string]string{},
	}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeS3) endpoint() string { return f.srv.URL }

// keys returns the stored keys in order.
func (f *fakeS3) keys() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for k := range f.objects {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func (f *fakeS3) seenAccessKeys() map[string]int {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := map[string]int{}
	for _, a := range f.accesses {
		out[a]++
	}
	return out
}

func (f *fakeS3) setHook(h func(r *http.Request) (int, string)) {
	f.mu.Lock()
	f.hook = h
	f.mu.Unlock()
}

type s3ErrorXML struct {
	XMLName   xml.Name `xml:"Error"`
	Code      string
	Message   string
	Resource  string
	RequestID string `xml:"RequestId"`
}

func (f *fakeS3) writeError(w http.ResponseWriter, r *http.Request, status int, code, msg string) {
	if r.Method == http.MethodHead {
		w.WriteHeader(status)
		return
	}
	w.Header().Set("Content-Type", "application/xml")
	w.WriteHeader(status)
	b, _ := xml.Marshal(s3ErrorXML{Code: code, Message: msg, Resource: r.URL.Path, RequestID: "fake"})
	w.Write([]byte(xml.Header))
	w.Write(b)
}

var credRe = regexp.MustCompile(`Credential=([^/]+)/`)

func (f *fakeS3) serve(w http.ResponseWriter, r *http.Request) {
	access := ""
	if m := credRe.FindStringSubmatch(r.Header.Get("Authorization")); m != nil {
		access = m[1]
	}
	f.mu.Lock()
	f.accesses = append(f.accesses, access)
	f.requests = append(f.requests, r.Method+" "+r.URL.RequestURI())
	hook := f.hook
	f.mu.Unlock()
	if hook != nil {
		if status, body := hook(r); status != 0 {
			w.Header().Set("Content-Type", "application/xml")
			w.WriteHeader(status)
			io.WriteString(w, body)
			return
		}
	}
	if access != f.access {
		f.writeError(w, r, http.StatusForbidden, "InvalidAccessKeyId", "The access key is unknown")
		return
	}
	p := strings.TrimPrefix(r.URL.Path, "/")
	bucket, key, _ := strings.Cut(p, "/")
	if bucket != f.bucket {
		f.writeError(w, r, http.StatusNotFound, "NoSuchBucket", "The specified bucket does not exist")
		return
	}
	q := r.URL.Query()
	switch {
	case key == "" && r.Method == http.MethodGet:
		f.list(w, r, q)
	case key == "":
		f.writeError(w, r, http.StatusMethodNotAllowed, "MethodNotAllowed", "bucket operation")
	case r.Method == http.MethodPut && q.Get("uploadId") != "":
		f.putPart(w, r, q)
	case r.Method == http.MethodPut:
		f.put(w, r, key)
	case r.Method == http.MethodPost && q.Has("uploads"):
		f.initiate(w, key)
	case r.Method == http.MethodPost && q.Get("uploadId") != "":
		f.complete(w, r, q.Get("uploadId"))
	case r.Method == http.MethodDelete && q.Get("uploadId") != "":
		f.mu.Lock()
		delete(f.uploads, q.Get("uploadId"))
		f.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	case r.Method == http.MethodDelete:
		f.mu.Lock()
		delete(f.objects, key)
		f.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	case r.Method == http.MethodGet || r.Method == http.MethodHead:
		f.get(w, r, key)
	default:
		f.writeError(w, r, http.StatusMethodNotAllowed, "MethodNotAllowed", "unsupported")
	}
}

// body returns the request payload, decoding aws-chunked streaming bodies.
func (f *fakeS3) body(r *http.Request) ([]byte, error) {
	if !strings.HasPrefix(r.Header.Get("X-Amz-Content-Sha256"), "STREAMING-") {
		return io.ReadAll(r.Body)
	}
	br := bufio.NewReader(r.Body)
	var out bytes.Buffer
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			return nil, err
		}
		sizeHex, _, _ := strings.Cut(strings.TrimRight(line, "\r\n"), ";")
		n, err := strconv.ParseInt(sizeHex, 16, 64)
		if err != nil {
			return nil, fmt.Errorf("bad chunk header %q", line)
		}
		if n == 0 {
			break
		}
		if _, err := io.CopyN(&out, br, n); err != nil {
			return nil, err
		}
		if _, err := br.Discard(2); err != nil {
			return nil, err
		}
	}
	if want := r.Header.Get("X-Amz-Decoded-Content-Length"); want != "" && want != strconv.Itoa(out.Len()) {
		return nil, fmt.Errorf("decoded length %d, header %s", out.Len(), want)
	}
	return out.Bytes(), nil
}

func etagOf(b []byte) string {
	s := md5.Sum(b)
	return `"` + hex.EncodeToString(s[:]) + `"`
}

func (f *fakeS3) put(w http.ResponseWriter, r *http.Request, key string) {
	b, err := f.body(r)
	if err != nil {
		f.writeError(w, r, http.StatusBadRequest, "IncompleteBody", err.Error())
		return
	}
	f.mu.Lock()
	_, exists := f.objects[key]
	if exists && r.Header.Get("If-None-Match") == "*" {
		f.mu.Unlock()
		f.writeError(w, r, http.StatusPreconditionFailed, "PreconditionFailed", "At least one of the pre-conditions you specified did not hold")
		return
	}
	f.objects[key] = &fakeObject{data: b, etag: etagOf(b), modTime: time.Now().UTC()}
	f.mu.Unlock()
	w.Header().Set("ETag", etagOf(b))
	w.WriteHeader(http.StatusOK)
}

func (f *fakeS3) initiate(w http.ResponseWriter, key string) {
	f.mu.Lock()
	f.nextID++
	id := fmt.Sprintf("upload-%d", f.nextID)
	f.uploads[id] = map[int][]byte{}
	f.uploadKy[id] = key
	f.mu.Unlock()
	w.Header().Set("Content-Type", "application/xml")
	fmt.Fprintf(w, `%s<InitiateMultipartUploadResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/"><Bucket>%s</Bucket><Key>%s</Key><UploadId>%s</UploadId></InitiateMultipartUploadResult>`,
		xml.Header, f.bucket, key, id)
}

func (f *fakeS3) putPart(w http.ResponseWriter, r *http.Request, q url.Values) {
	n, _ := strconv.Atoi(q.Get("partNumber"))
	b, err := f.body(r)
	if err != nil {
		f.writeError(w, r, http.StatusBadRequest, "IncompleteBody", err.Error())
		return
	}
	f.mu.Lock()
	parts, ok := f.uploads[q.Get("uploadId")]
	if ok {
		parts[n] = b
	}
	f.mu.Unlock()
	if !ok {
		f.writeError(w, r, http.StatusNotFound, "NoSuchUpload", "unknown upload")
		return
	}
	w.Header().Set("ETag", etagOf(b))
}

func (f *fakeS3) complete(w http.ResponseWriter, r *http.Request, id string) {
	var req struct {
		Parts []struct {
			PartNumber int
			ETag       string
		} `xml:"Part"`
	}
	raw, _ := io.ReadAll(r.Body)
	if err := xml.Unmarshal(raw, &req); err != nil {
		f.writeError(w, r, http.StatusBadRequest, "MalformedXML", err.Error())
		return
	}
	f.mu.Lock()
	parts, ok := f.uploads[id]
	key := f.uploadKy[id]
	var all []byte
	if ok {
		for _, p := range req.Parts {
			all = append(all, parts[p.PartNumber]...)
		}
		f.objects[key] = &fakeObject{data: all, etag: etagOf(all), modTime: time.Now().UTC()}
		delete(f.uploads, id)
	}
	f.mu.Unlock()
	if !ok {
		f.writeError(w, r, http.StatusNotFound, "NoSuchUpload", "unknown upload")
		return
	}
	w.Header().Set("Content-Type", "application/xml")
	fmt.Fprintf(w, `%s<CompleteMultipartUploadResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/"><Bucket>%s</Bucket><Key>%s</Key><ETag>%s</ETag></CompleteMultipartUploadResult>`,
		xml.Header, f.bucket, key, etagOf(all))
}

func (f *fakeS3) get(w http.ResponseWriter, r *http.Request, key string) {
	f.mu.Lock()
	o, ok := f.objects[key]
	f.mu.Unlock()
	if !ok {
		f.writeError(w, r, http.StatusNotFound, "NoSuchKey", "The specified key does not exist.")
		return
	}
	data := o.data
	status := http.StatusOK
	h := w.Header()
	h.Set("ETag", o.etag)
	h.Set("Last-Modified", o.modTime.Format(http.TimeFormat))
	h.Set("Accept-Ranges", "bytes")
	if rg := r.Header.Get("Range"); rg != "" {
		start, end, ok := parseRange(rg, int64(len(data)))
		if !ok {
			f.writeError(w, r, http.StatusRequestedRangeNotSatisfiable, "InvalidRange", "bad range")
			return
		}
		h.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(data)))
		data = data[start : end+1]
		status = http.StatusPartialContent
	}
	h.Set("Content-Length", strconv.Itoa(len(data)))
	w.WriteHeader(status)
	if r.Method == http.MethodGet {
		w.Write(data)
	}
}

func parseRange(s string, size int64) (start, end int64, ok bool) {
	spec, found := strings.CutPrefix(s, "bytes=")
	if !found || size == 0 {
		return 0, 0, false
	}
	a, b, _ := strings.Cut(spec, "-")
	switch {
	case a == "":
		n, err := strconv.ParseInt(b, 10, 64)
		if err != nil || n <= 0 {
			return 0, 0, false
		}
		start, end = max(size-n, 0), size-1
	default:
		var err error
		if start, err = strconv.ParseInt(a, 10, 64); err != nil {
			return 0, 0, false
		}
		end = size - 1
		if b != "" {
			if end, err = strconv.ParseInt(b, 10, 64); err != nil {
				return 0, 0, false
			}
			end = min(end, size-1)
		}
	}
	if start > end || start >= size {
		return 0, 0, false
	}
	return start, end, true
}

type listResult struct {
	XMLName               xml.Name `xml:"ListBucketResult"`
	Xmlns                 string   `xml:"xmlns,attr"`
	Name                  string
	Prefix                string
	KeyCount              int
	MaxKeys               int
	Delimiter             string `xml:",omitempty"`
	EncodingType          string `xml:",omitempty"`
	IsTruncated           bool
	ContinuationToken     string       `xml:",omitempty"`
	NextContinuationToken string       `xml:",omitempty"`
	Contents              []listObject `xml:"Contents"`
	CommonPrefixes        []listPrefix `xml:"CommonPrefixes"`
}

type listObject struct {
	Key          string
	LastModified string
	ETag         string
	Size         int
	StorageClass string
}

type listPrefix struct{ Prefix string }

func (f *fakeS3) list(w http.ResponseWriter, r *http.Request, q url.Values) {
	prefix, delim := q.Get("prefix"), q.Get("delimiter")
	enc := q.Get("encoding-type") == "url"
	esc := func(s string) string {
		if enc {
			return url.QueryEscape(s)
		}
		return s
	}
	limit := f.pageSz
	if limit == 0 {
		limit = 1000
	}
	if v, err := strconv.Atoi(q.Get("max-keys")); err == nil && v > 0 && v < limit {
		limit = v
	}
	after := q.Get("continuation-token")
	if after == "" {
		after = q.Get("start-after")
	}

	f.mu.Lock()
	var keys []string
	for k := range f.objects {
		if strings.HasPrefix(k, prefix) {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	type entry struct {
		name   string // key or common prefix
		isPref bool
		obj    *fakeObject
	}
	var entries []entry
	seen := map[string]bool{}
	for _, k := range keys {
		if delim != "" {
			if i := strings.Index(k[len(prefix):], delim); i >= 0 {
				cp := k[:len(prefix)+i+len(delim)]
				if !seen[cp] {
					seen[cp] = true
					entries = append(entries, entry{name: cp, isPref: true})
				}
				continue
			}
		}
		entries = append(entries, entry{name: k, obj: f.objects[k]})
	}
	f.mu.Unlock()

	res := listResult{
		Xmlns: "http://s3.amazonaws.com/doc/2006-03-01/", Name: f.bucket, Prefix: esc(prefix),
		MaxKeys: limit, Delimiter: delim, ContinuationToken: after,
	}
	if enc {
		res.EncodingType = "url"
	}
	n := 0
	for _, e := range entries {
		if after != "" && e.name <= after {
			continue
		}
		if n == limit {
			res.IsTruncated = true
			break
		}
		n++
		res.NextContinuationToken = e.name
		if e.isPref {
			res.CommonPrefixes = append(res.CommonPrefixes, listPrefix{Prefix: esc(e.name)})
		} else {
			res.Contents = append(res.Contents, listObject{
				Key: esc(e.name), LastModified: e.obj.modTime.Format("2006-01-02T15:04:05.000Z"),
				ETag: e.obj.etag, Size: len(e.obj.data), StorageClass: "STANDARD",
			})
		}
	}
	res.KeyCount = n
	if !res.IsTruncated {
		res.NextContinuationToken = ""
	}
	w.Header().Set("Content-Type", "application/xml")
	b, _ := xml.Marshal(res)
	w.Write([]byte(xml.Header))
	w.Write(b)
}
