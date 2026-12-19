package fs

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Kolonnade/Poikile/bucket"
	"github.com/Kolonnade/Poikile/store"
)

const pubBkt = "test-pub-0f8fad5b-d9cb-469f-a165-70867728950e"

func publicSetup(t *testing.T) (*Provider, *httptest.Server) {
	t.Helper()
	mux := http.NewServeMux()
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	p, _ := setup(t, Options{PublicBaseURL: srv.URL + "/public/"})
	mux.Handle("/public/", http.StripPrefix("/public", p.PublicHandler()))
	tpl := bucket.Baseline("https://app.example")
	tpl.PublicPrefixes = []string{"photos/"}
	if err := p.EnsureBucket(context.Background(), pubBkt, tpl); err != nil {
		t.Fatal(err)
	}
	return p, srv
}

func putObj(t *testing.T, p *Provider, b, key string, info store.ObjectInfo, body string) {
	t.Helper()
	if err := p.Put(context.Background(), b, key, bytes.NewReader([]byte(body)), info); err != nil {
		t.Fatal(err)
	}
}

func TestPublicHandler(t *testing.T) {
	p, srv := publicSetup(t)
	info := store.ObjectInfo{ContentType: "image/jpeg", CacheControl: "public, max-age=60", ContentDisposition: "inline"}
	putObj(t, p, pubBkt, "photos/x/web", info, "jpeg")
	putObj(t, p, pubBkt, "files/x/file", store.ObjectInfo{ContentType: "text/plain"}, "secret")
	putObj(t, p, pubBkt, upKey, store.ObjectInfo{ContentType: "image/jpeg"}, "raw")
	putObj(t, p, bkt, "photos/x/web", store.ObjectInfo{ContentType: "image/jpeg"}, "private")

	u, err := p.PublicURL(pubBkt, "photos/x/web")
	if err != nil || u != srv.URL+"/public/"+pubBkt+"/photos/x/web" {
		t.Fatalf("PublicURL = %q, %v", u, err)
	}
	resp, err := http.Get(u)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	h := resp.Header
	if resp.StatusCode != 200 || string(body) != "jpeg" || h.Get("Content-Type") != "image/jpeg" ||
		h.Get("Cache-Control") != info.CacheControl || h.Get("Content-Disposition") != "inline" || h.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("GET = %d %q %v", resp.StatusCode, body, h)
	}
	if code := do(t, "HEAD", u, "", ""); code != 200 {
		t.Errorf("HEAD = %d", code)
	}
	if code := do(t, "PUT", u, "image/jpeg", "x"); code != http.StatusMethodNotAllowed {
		t.Errorf("PUT = %d", code)
	}

	for _, path := range []string{
		pubBkt + "/files/x/file", // not under a public prefix
		pubBkt + "/" + upKey,     // incoming
		pubBkt + "/photos/y/web", // missing
		bkt + "/photos/x/web",    // private bucket
		pubBkt + "/photos/../.public",
		pubBkt,
	} {
		if code := do(t, "GET", srv.URL+"/public/"+path, "", ""); code != http.StatusNotFound {
			t.Errorf("%s: status = %d", path, code)
		}
	}
	for b, key := range map[string]string{pubBkt: "files/x/file", bkt: "photos/x/web"} {
		if _, err := p.PublicURL(b, key); !errors.Is(err, store.ErrNotPublic) {
			t.Errorf("PublicURL %s/%s: %v", b, key, err)
		}
	}
}

func TestPublicBucketMadePrivate(t *testing.T) {
	p, _ := publicSetup(t)
	if err := p.EnsureBucket(context.Background(), pubBkt, bucket.Baseline("https://app.example")); err != nil {
		t.Fatal(err)
	}
	if _, err := p.PublicURL(pubBkt, "photos/x/web"); !errors.Is(err, store.ErrNotPublic) {
		t.Fatalf("PublicURL = %v", err)
	}
	if err := p.DeleteBucket(context.Background(), pubBkt); err != nil {
		t.Fatal(err)
	}
}

func TestDeletePublicBucket(t *testing.T) {
	p, _ := publicSetup(t)
	if err := p.DeleteBucket(context.Background(), pubBkt); err != nil {
		t.Fatalf("an empty public bucket: %v", err)
	}
}

func TestPublicURLNotConfigured(t *testing.T) {
	p, _ := setup(t, Options{})
	tpl := bucket.Baseline("https://app.example")
	tpl.PublicPrefixes = []string{"photos/"}
	if err := p.EnsureBucket(context.Background(), pubBkt, tpl); err != nil {
		t.Fatal(err)
	}
	if _, err := p.PublicURL(pubBkt, "photos/x/web"); !errors.Is(err, store.ErrNotPublic) {
		t.Fatalf("PublicURL = %v", err)
	}
}
