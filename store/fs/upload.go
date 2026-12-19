package fs

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/Kolonnade/Poikile/store"
	"github.com/Kolonnade/Poikile/upload"
)

// Type rules a signed upload carries in its "ct" parameter's mode.
const (
	modePrefix = ""      // ct is a prefix of the Content-Type
	modeExact  = "exact" // ct is the whole Content-Type
	modeAny    = "any"   // any well-formed Content-Type; ct is empty
)

// sign covers every query parameter, the type rule's mode included.
func (p *Provider) sign(b, key string, exp, max int64, ct, mode string) string {
	m := hmac.New(sha256.New, p.opts.Secret)
	m.Write([]byte(b + "\n" + key + "\n" + strconv.FormatInt(exp, 10) + "\n" + strconv.FormatInt(max, 10) + "\n" + ct))
	if mode != modePrefix {
		m.Write([]byte("\n" + mode))
	}
	return hex.EncodeToString(m.Sum(nil))
}

// SignUpload returns a PUT target on UploadHandler, signed with Secret.
func (p *Provider) SignUpload(ctx context.Context, b, key string, lim upload.Limits) (upload.Target, error) {
	lim, err := store.CheckUpload(key, lim)
	if err != nil {
		return upload.Target{}, err
	}
	if _, _, err := p.path(b, key); err != nil {
		return upload.Target{}, err
	}
	expires := p.opts.Now().Add(lim.TTL)
	exp := expires.Unix()
	q := url.Values{}
	q.Set("exp", strconv.FormatInt(exp, 10))
	q.Set("max", strconv.FormatInt(lim.MaxBytes, 10))
	ct, mode := lim.ContentTypePrefix, modePrefix
	switch {
	case lim.ContentType != "":
		ct, mode = lim.ContentType, modeExact
		q.Set("exact", "1")
	case lim.AnyContentType:
		ct, mode = "", modeAny
		q.Set("any", "1")
	}
	q.Set("ct", ct)
	q.Set("sig", p.sign(b, key, exp, lim.MaxBytes, ct, mode))
	return upload.Target{
		Method:  "PUT",
		URL:     p.opts.BaseURL + "/" + b + "/" + key + "?" + q.Encode(),
		Expires: time.Unix(exp, 0),
	}, nil
}

// UploadHandler accepts the PUTs SignUpload signs. The request path must be
// "<bucket>/<key>" (a leading "/" is allowed); mount it with
// http.StripPrefix.
func (p *Provider) UploadHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut {
			w.Header().Set("Allow", http.MethodPut)
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		b, key, ok := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
		if !ok {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		q := r.URL.Query()
		exp, err1 := strconv.ParseInt(q.Get("exp"), 10, 64)
		max, err2 := strconv.ParseInt(q.Get("max"), 10, 64)
		ct, mode := q.Get("ct"), modePrefix
		switch {
		case q.Get("exact") == "1" && q.Get("any") == "1":
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		case q.Get("exact") == "1":
			mode = modeExact
		case q.Get("any") == "1":
			mode = modeAny
		}
		if err1 != nil || err2 != nil || max <= 0 || (ct == "") != (mode == modeAny) ||
			!strings.HasPrefix(key, "incoming/") ||
			!hmac.Equal([]byte(q.Get("sig")), []byte(p.sign(b, key, exp, max, ct, mode))) ||
			p.opts.Now().Unix() > exp {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		contentType := r.Header.Get("Content-Type")
		var typeOK bool
		switch mode {
		case modeExact:
			typeOK = contentType == ct
		case modeAny:
			typeOK = upload.ValidContentType(contentType) == nil
		default:
			typeOK = strings.HasPrefix(contentType, ct)
		}
		if !typeOK {
			http.Error(w, "unsupported media type", http.StatusUnsupportedMediaType)
			return
		}
		if r.ContentLength > max {
			http.Error(w, "too large", http.StatusRequestEntityTooLarge)
			return
		}
		body := http.MaxBytesReader(w, r.Body, max)
		if err := p.Put(r.Context(), b, key, body, store.ObjectInfo{ContentType: contentType}); err != nil {
			var mbe *http.MaxBytesError
			switch {
			case errors.As(err, &mbe):
				http.Error(w, "too large", http.StatusRequestEntityTooLarge)
			case errors.Is(err, store.ErrNoBucket):
				http.Error(w, "not found", http.StatusNotFound)
			default:
				http.Error(w, "upload failed", http.StatusBadRequest)
			}
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
}

// PublicHandler serves GET and HEAD for keys under a public bucket's
// PublicPrefixes, with their stored headers, as a public S3 bucket would:
// for local development. The request path must be "<bucket>/<key>" (a
// leading "/" is allowed); mount it with http.StripPrefix. Anything else
// is the same 404.
func (p *Provider) PublicHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		b, key, ok := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
		if !ok {
			http.NotFound(w, r)
			return
		}
		if _, err := p.PublicURL(b, key); err != nil {
			http.NotFound(w, r)
			return
		}
		rc, info, err := p.Get(r.Context(), b, key)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		defer rc.Close()
		h := w.Header()
		if info.ContentType != "" {
			h.Set("Content-Type", info.ContentType)
		}
		if info.CacheControl != "" {
			h.Set("Cache-Control", info.CacheControl)
		}
		if info.ContentDisposition != "" {
			h.Set("Content-Disposition", info.ContentDisposition)
		}
		h.Set("Content-Length", strconv.FormatInt(info.Size, 10))
		h.Set("X-Content-Type-Options", "nosniff")
		w.WriteHeader(http.StatusOK)
		if r.Method == http.MethodGet {
			io.Copy(w, rc)
		}
	})
}
