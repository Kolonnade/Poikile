package store_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"testing"

	"github.com/Kolonnade/Poikile/bucket"
	"github.com/Kolonnade/Poikile/store"
	"github.com/Kolonnade/Poikile/store/memory"
)

const (
	privBkt = "test-grp-0f8fad5b-d9cb-469f-a165-70867728950e"
	pubBkt  = "test-pub-0f8fad5b-d9cb-469f-a165-70867728950e"
	key     = "photos/0f8fad5b-d9cb-469f-a165-70867728950e/web"
)

func TestCopyPrivateToPublicAndBack(t *testing.T) {
	ctx := context.Background()
	priv, pub := memory.New(), memory.New()
	tpl := bucket.Baseline("https://app.example")
	if err := priv.EnsureBucket(ctx, privBkt, tpl); err != nil {
		t.Fatal(err)
	}
	tpl.PublicPrefixes = []string{"photos/"}
	if err := pub.EnsureBucket(ctx, pubBkt, tpl); err != nil {
		t.Fatal(err)
	}
	if err := priv.Put(ctx, privBkt, key, bytes.NewReader([]byte("jpeg")), store.ObjectInfo{ContentType: "image/jpeg", Size: 4}); err != nil {
		t.Fatal(err)
	}

	info, err := store.Copy(ctx, priv, privBkt, key, pub, pubBkt, key, func(i store.ObjectInfo) store.ObjectInfo {
		i.CacheControl = "public, max-age=60"
		i.Size = 99   // ignored
		i.SHA256 = "" // ignored
		return i
	})
	want := store.ObjectInfo{ContentType: "image/jpeg", Size: 4, CacheControl: "public, max-age=60", SHA256: "41e5787e9f28562d07b891b1816b492309d646c0f2829743fa4963a9f9cc1d61"}
	if err != nil || info != want {
		t.Fatalf("Copy = %+v, %v", info, err)
	}
	rc, got, err := pub.Get(ctx, pubBkt, key)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(rc)
	rc.Close()
	if string(b) != "jpeg" || got != want {
		t.Fatalf("public copy = %q, %+v", b, got)
	}
	if _, _, err := priv.Get(ctx, privBkt, key); err != nil {
		t.Fatalf("Copy removed the source: %v", err)
	}

	back := "photos/0f8fad5b-d9cb-469f-a165-70867728950e/web2"
	if info, err := store.Copy(ctx, pub, pubBkt, key, priv, privBkt, back, func(i store.ObjectInfo) store.ObjectInfo {
		i.CacheControl = ""
		return i
	}); err != nil || info.CacheControl != "" {
		t.Fatalf("Copy back = %+v, %v", info, err)
	}
	if _, err := store.Copy(ctx, priv, privBkt, "photos/missing/web", pub, pubBkt, key, nil); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("missing source: %v", err)
	}
}
