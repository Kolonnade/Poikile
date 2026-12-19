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
type ObjectInfo struct {
	ContentType        string
	Size               int64
	CacheControl       string
	ContentDisposition string
}

// CheckInfo rejects header values that could split a header. Every Put
// calls it.
func CheckInfo(info ObjectInfo) error {
	for name, v := range map[string]string{"content type": info.ContentType, "cache control": info.CacheControl, "content disposition": info.ContentDisposition} {
		if strings.ContainsAny(v, "\r\n") {
			return fmt.Errorf("store: %s contains a newline", name)
		}
	}
	return nil
}

// Provider stores objects. Delete of a missing key is not an error, and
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
	Delete(ctx context.Context, bucket, key string) error
	SignUpload(ctx context.Context, bucket, key string, lim upload.Limits) (upload.Target, error)
	EnsureBucket(ctx context.Context, name string, t bucket.Template) error
	DeleteBucket(ctx context.Context, name string) error
}
