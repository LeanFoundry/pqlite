package backup

import (
	"path"
	"strings"

	"github.com/minio/minio-go/v7"
)

// s3Address is where a target's objects really live: the service host without
// any bucket label, the bucket, and the key prefix inside that bucket.
type s3Address struct {
	host   string // host[:port], lower case, without a bucket label
	secure bool
	bucket string
	prefix string
	// virtual is set when the endpoint named the bucket in its host name, so
	// requests must address the bucket by host name.
	virtual bool
}

// resolveS3Address works out where a target's objects live.
//
// Some stores, such as Alibaba Cloud OSS, accept only virtual-hosted requests
// (https://<bucket>.<host>/<key>). An endpoint that already names a bucket in
// its host, for example https://b.oss-ap-southeast-5.aliyuncs.com, makes every
// request go to that bucket, and the store reads the whole request path as the
// object key. Requests used to be path-style (/<target bucket>/<key>), so the
// target URL's bucket became the first segment of each key. The address keeps
// that layout, so existing objects keep their keys, but names the real bucket,
// so a listing asks the bucket for keys under that prefix instead of asking
// for an object.
//
// Without a bucket label the client chooses: virtual-hosted requests for
// Amazon S3, Alibaba Cloud OSS and Google Cloud Storage, path-style elsewhere.
func resolveS3Address(endpoint, target string) (s3Address, error) {
	bucket, prefix, err := parseS3URL(target)
	if err != nil {
		return s3Address{}, err
	}
	host, secure, err := parseEndpoint(endpoint)
	if err != nil {
		return s3Address{}, err
	}
	a := s3Address{host: strings.ToLower(host), secure: secure, bucket: bucket, prefix: prefix}
	if label := bucketHostLabel(a.host, bucket); label != "" {
		a.host = strings.TrimPrefix(a.host, label+".")
		a.prefix = strings.Trim(path.Join(bucket, prefix), "/")
		a.bucket = label
		a.virtual = true
	}
	return a, nil
}

// bucketHostLabel returns the bucket named by the first label of host, or "".
// The label is a bucket when it equals the target's bucket, or when the rest
// of the host is an Alibaba Cloud OSS (oss-<region>...aliyuncs.com) or Amazon
// S3 (s3[.-]...amazonaws.com) service endpoint.
func bucketHostLabel(host, bucket string) string {
	name, _, _ := strings.Cut(host, ":")
	labels := strings.Split(name, ".")
	if len(labels) < 3 || labels[0] == "" {
		return ""
	}
	if labels[0] == strings.ToLower(bucket) {
		return labels[0]
	}
	switch {
	case strings.HasSuffix(name, ".aliyuncs.com") && strings.HasPrefix(labels[1], "oss-"):
		return labels[0]
	case strings.HasSuffix(name, ".amazonaws.com") && (labels[1] == "s3" || strings.HasPrefix(labels[1], "s3-")) && labels[0] != "s3":
		return labels[0]
	}
	return ""
}

func (a s3Address) lookup() minio.BucketLookupType {
	if a.virtual || virtualHostOnly(a.host) {
		return minio.BucketLookupDNS
	}
	return minio.BucketLookupAuto
}

// virtualHostOnly reports a service endpoint whose store refuses path-style
// requests but that the client would address path-style on its own. Tencent
// Cloud COS (cos.<region>.myqcloud.com) answers path-style requests with
// PathStyleDomainForbidden; minio-go only picks virtual-hosted requests by
// itself for Amazon S3, Alibaba Cloud OSS and Google Cloud Storage. Keys keep
// the target's prefix: only the bucket moves from the path to the host name.
func virtualHostOnly(host string) bool {
	name, _, _ := strings.Cut(host, ":")
	return strings.HasPrefix(name, "cos.") && strings.HasSuffix(name, ".myqcloud.com")
}

// S3Bucket identifies the bucket an S3 target lives in, without its key
// prefix. Targets with equal S3Bucket values use the same bucket, so
// credentials that work for one work for the other, whichever way their
// endpoint is spelled.
type S3Bucket struct {
	Scheme, Host, Name, Region string
}

// String names the bucket for an operator.
func (b S3Bucket) String() string {
	return "bucket " + b.Name + " at " + b.Host + " (" + b.Region + ")"
}

// S3BucketOf returns the bucket that endpoint and target address.
func S3BucketOf(endpoint, target, region string) (S3Bucket, error) {
	a, err := resolveS3Address(endpoint, target)
	if err != nil {
		return S3Bucket{}, err
	}
	scheme := "http"
	if a.secure {
		scheme = "https"
	}
	return S3Bucket{Scheme: scheme, Host: a.host, Name: a.bucket, Region: region}, nil
}
