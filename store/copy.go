package store

import (
	"context"
	"fmt"
)

// Copy streams from/fromKey to to/toKey, which may be in another bucket or
// another provider, and returns what it stored. This is how an asset moves
// between a private and a public bucket: buckets are never switched
// between the two. edit, when set, changes the headers stored with the
// copy, such as CacheControl for a public bucket; the size and SHA256
// can't change. A source with a SHA256 is checked against it as it is
// copied.
//
// Copy never deletes the source. Delete it afterwards with serve.Delete
// (or serve.DeletePublic), which evicts it from the cache first (rule 9).
func Copy(ctx context.Context, from Provider, fromBucket, fromKey string, to Provider, toBucket, toKey string, edit func(ObjectInfo) ObjectInfo) (ObjectInfo, error) {
	rc, info, err := from.Get(ctx, fromBucket, fromKey)
	if err != nil {
		return ObjectInfo{}, fmt.Errorf("store: copy %s/%s: %w", fromBucket, fromKey, err)
	}
	defer rc.Close()
	size, sum := info.Size, info.SHA256
	if edit != nil {
		info = edit(info)
		info.Size, info.SHA256 = size, sum
	}
	if err := to.Put(ctx, toBucket, toKey, rc, info); err != nil {
		return ObjectInfo{}, fmt.Errorf("store: copy to %s/%s: %w", toBucket, toKey, err)
	}
	return info, nil
}
