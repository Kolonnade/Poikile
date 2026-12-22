// Package store is the storage seam every other package sits on
// (see README). There is deliberately no List: keys come from the
// app's database, never from listing a bucket.
package store

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/Kolonnade/Poikile/bucket"
	"github.com/Kolonnade/Poikile/upload"
)

// ErrNotFound is returned by Get for a missing bucket or key.
var ErrNotFound = errors.New("store: not found")

// ErrNoBucket is returned by Put when the bucket was never ensured.
var ErrNoBucket = errors.New("store: no such bucket")

// ErrBucketNotEmpty is returned by DeleteBucket when objects remain.
var ErrBucketNotEmpty = errors.New("store: bucket not empty")

// ErrExists is returned by Create when the key already holds an object,
// which is left unchanged.
var ErrExists = errors.New("store: object exists")

// ErrChecksumMismatch is returned by Put and Create when the bytes read do
// not hash to ObjectInfo.SHA256. Nothing is stored.
var ErrChecksumMismatch = errors.New("store: sha256 mismatch")

// ErrNotPublic is returned by PublicURL for a key that is not under one of
// the bucket's public prefixes, or when public URLs are not configured.
var ErrNotPublic = errors.New("store: not public")

// PublicURLer is implemented by providers that can serve a public bucket
// directly (see bucket.Template.PublicPrefixes). It is separate from
// Provider so providers without public buckets need not implement it.
type PublicURLer interface {
	// PublicURL returns the URL anyone can read bucket/key from, or
	// ErrNotPublic. It does not check that the object exists.
	PublicURL(bucket, key string) (string, error)
}

// ObjectInfo describes a stored object.
//
// CacheControl and ContentDisposition are stored with the object and sent
// by whoever serves it straight from storage (a public bucket, a CDN).
// serve sets its own headers and ignores them.
//
// SHA256 is the lowercase hex SHA-256 of the object's bytes. On Put and
// Create it is optional: when set, the write fails with
// ErrChecksumMismatch and stores nothing unless the bytes match it. Every
// write stores the hash it computed (on S3, as the object's SHA-256
// checksum), and Get returns it. Objects written without one (before this
// field existed, or uploaded straight to S3 with a pre-signed POST) return
// an empty SHA256.
type ObjectInfo struct {
	ContentType        string
	Size               int64
	CacheControl       string
	ContentDisposition string
	SHA256             string
}

// CheckInfo rejects header values that could split a header, and a SHA256
// that is not 64 lowercase hex digits. Every Put and Create calls it.
func CheckInfo(info ObjectInfo) error {
	for name, v := range map[string]string{"content type": info.ContentType, "cache control": info.CacheControl, "content disposition": info.ContentDisposition} {
		if strings.ContainsAny(v, "\r\n") {
			return fmt.Errorf("store: %s contains a newline", name)
		}
	}
	if info.SHA256 != "" && !ValidSHA256(info.SHA256) {
		return fmt.Errorf("store: sha256 %q is not 64 lowercase hex digits", info.SHA256)
	}
	return nil
}

// ValidSHA256 reports whether s is a SHA-256 in lowercase hex.
func ValidSHA256(s string) bool {
	if len(s) != 64 {
		return false
	}
	for _, c := range s {
		if !('0' <= c && c <= '9' || 'a' <= c && c <= 'f') {
			return false
		}
	}
	return true
}

// Provider stores objects. Put overwrites; Create writes only a key that
// holds no object, and otherwise returns ErrExists and leaves the object as
// it was. Of two Creates of one key at once, at most one succeeds. Delete of a missing key is not an error, and
// Delete is permanent: on a versioned bucket it removes every version of
// the key, so the bucket can be emptied.
//
// DeleteBucket removes an empty bucket; deleting a missing bucket is not an
// error, so a deletion job can resume. It never lists or deletes objects
// itself (rule 4): the app deletes each key it knows first, and a bucket
// that still holds any returns ErrBucketNotEmpty.
type Provider interface {
	Get(ctx context.Context, bucket, key string) (io.ReadCloser, ObjectInfo, error)
	Put(ctx context.Context, bucket, key string, body io.Reader, info ObjectInfo) error
	Create(ctx context.Context, bucket, key string, body io.Reader, info ObjectInfo) error
	Delete(ctx context.Context, bucket, key string) error
	SignUpload(ctx context.Context, bucket, key string, lim upload.Limits) (upload.Target, error)
	EnsureBucket(ctx context.Context, name string, t bucket.Template) error
	DeleteBucket(ctx context.Context, name string) error
}
