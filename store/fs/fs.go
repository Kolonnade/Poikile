// Package fs is a store.Provider over files under a root directory, for
// local dev and home servers. Each object is one file, root/<bucket>/<key>,
// holding a header line and then its bytes. The header is a JSON object
// with the object's headers and SHA-256; objects written before there were
// other headers have the content type alone (a content type never starts
// with "{"). Writes go to a temp file and are renamed into place, so a
// failed Put leaves the previous object (or nothing) behind; Create links
// the temp file into place instead, which fails if the key exists.
package fs

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Kolonnade/Poikile/bucket"
	"github.com/Kolonnade/Poikile/store"
)

const (
	tmpDir = ".tmp"
	// publicFile holds a public bucket's PublicPrefixes as JSON. Keys
	// never start with ".", so it can't collide with an object.
	publicFile = ".public"
)

// Options configure a Provider.
type Options struct {
	// BaseURL is where UploadHandler is mounted, e.g. "http://localhost:8080/upload".
	BaseURL string
	// PublicBaseURL is where PublicHandler is mounted, e.g.
	// "http://localhost:8080/public". Empty means PublicURL returns
	// store.ErrNotPublic.
	PublicBaseURL string
	// Secret signs upload URLs; at least 16 bytes.
	Secret []byte
	// Now defaults to time.Now.
	Now func() time.Time
}

// Provider stores objects as files.
type Provider struct {
	root string
	opts Options
}

var (
	_ store.Provider    = (*Provider)(nil)
	_ store.PublicURLer = (*Provider)(nil)
)

// New returns a Provider rooted at root.
func New(root string, opts Options) (*Provider, error) {
	if root == "" {
		return nil, errors.New("fs: root is required")
	}
	if len(opts.Secret) < 16 {
		return nil, errors.New("fs: Secret must be at least 16 bytes")
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	opts.BaseURL = strings.TrimRight(opts.BaseURL, "/")
	opts.PublicBaseURL = strings.TrimRight(opts.PublicBaseURL, "/")
	abs, err := filepath.Abs(root)
	if err != nil {
		return nil, fmt.Errorf("fs: %w", err)
	}
	return &Provider{root: abs, opts: opts}, nil
}

func (p *Provider) bucketDir(b string) (string, error) {
	if err := bucket.ValidateName(b); err != nil {
		return "", err
	}
	return filepath.Join(p.root, b), nil
}

func (p *Provider) path(b, key string) (string, string, error) {
	dir, err := p.bucketDir(b)
	if err != nil {
		return "", "", err
	}
	if err := store.ValidKey(key); err != nil {
		return "", "", err
	}
	return dir, filepath.Join(dir, filepath.FromSlash(key)), nil
}

// EnsureBucket creates root/<bucket> and its temp directory, and records
// the template's PublicPrefixes for PublicHandler (or removes them, for a
// private template).
func (p *Provider) EnsureBucket(ctx context.Context, name string, t bucket.Template) error {
	dir, err := p.bucketDir(name)
	if err != nil {
		return err
	}
	if err := t.Validate(); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Join(dir, tmpDir), 0o700); err != nil {
		return fmt.Errorf("fs: ensure bucket %s: %w", name, err)
	}
	pub := filepath.Join(dir, publicFile)
	if !t.Public() {
		if err := os.Remove(pub); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("fs: ensure bucket %s: %w", name, err)
		}
		return nil
	}
	b, err := json.Marshal(t.PublicPrefixes)
	if err != nil {
		return fmt.Errorf("fs: ensure bucket %s: %w", name, err)
	}
	tmp, err := os.CreateTemp(filepath.Join(dir, tmpDir), "public-*")
	if err != nil {
		return fmt.Errorf("fs: ensure bucket %s: %w", name, err)
	}
	_, werr := tmp.Write(b)
	cerr := tmp.Close()
	if err := errors.Join(werr, cerr); err != nil {
		os.Remove(tmp.Name())
		return fmt.Errorf("fs: ensure bucket %s: %w", name, err)
	}
	if err := os.Rename(tmp.Name(), pub); err != nil {
		os.Remove(tmp.Name())
		return fmt.Errorf("fs: ensure bucket %s: %w", name, err)
	}
	return nil
}

// publicTemplate returns the bucket's recorded public prefixes; a private
// or missing bucket has none.
func (p *Provider) publicTemplate(b string) (bucket.Template, error) {
	dir, err := p.bucketDir(b)
	if err != nil {
		return bucket.Template{}, err
	}
	data, err := os.ReadFile(filepath.Join(dir, publicFile))
	if errors.Is(err, fs.ErrNotExist) {
		return bucket.Template{}, nil
	}
	if err != nil {
		return bucket.Template{}, err
	}
	var t bucket.Template
	if err := json.Unmarshal(data, &t.PublicPrefixes); err != nil {
		return bucket.Template{}, fmt.Errorf("fs: %s/%s: %w", b, publicFile, err)
	}
	return t, nil
}

// PublicURL returns PublicBaseURL/<bucket>/<key> for a key under one of
// the bucket's public prefixes, or store.ErrNotPublic.
func (p *Provider) PublicURL(b, key string) (string, error) {
	if _, _, err := p.path(b, key); err != nil {
		return "", err
	}
	t, err := p.publicTemplate(b)
	if err != nil {
		return "", err
	}
	if p.opts.PublicBaseURL == "" || !t.IsPublicKey(key) {
		return "", fmt.Errorf("fs: public url %s/%s: %w", b, key, store.ErrNotPublic)
	}
	return p.opts.PublicBaseURL + "/" + b + "/" + key, nil
}

// Put writes body atomically, replacing any object at key.
func (p *Provider) Put(ctx context.Context, b, key string, body io.Reader, info store.ObjectInfo) error {
	return p.write(b, key, body, info, false)
}

// Create writes body only if key holds no object, else returns
// store.ErrExists. It hard-links the finished temp file into place, which
// the file system refuses if the key exists, so of two Creates at once
// exactly one succeeds.
func (p *Provider) Create(ctx context.Context, b, key string, body io.Reader, info store.ObjectInfo) error {
	return p.write(b, key, body, info, true)
}

// sumPlaceholder holds the SHA-256's place in the header until the body
// has been read; it is overwritten in place, at the same length.
var sumPlaceholder = strings.Repeat("0", sha256.Size*2)

func (p *Provider) write(b, key string, body io.Reader, info store.ObjectInfo, create bool) (err error) {
	op := "put"
	if create {
		op = "create"
	}
	dir, dst, err := p.path(b, key)
	if err != nil {
		return err
	}
	if err := store.CheckInfo(info); err != nil {
		return fmt.Errorf("fs: %s %s/%s: %w", op, b, key, err)
	}
	want := info.SHA256
	info.SHA256 = sumPlaceholder
	header, err := encodeHeader(info)
	if err != nil {
		return fmt.Errorf("fs: %s %s/%s: %w", op, b, key, err)
	}
	sumAt := int64(strings.LastIndex(header, sumPlaceholder))
	if _, err := os.Stat(dir); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("fs: %s %s/%s: %w", op, b, key, store.ErrNoBucket)
		}
		return fmt.Errorf("fs: %s %s/%s: %w", op, b, key, err)
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return fmt.Errorf("fs: %s %s/%s: %w", op, b, key, err)
	}
	f, err := os.CreateTemp(filepath.Join(dir, tmpDir), "put-*")
	if err != nil {
		return fmt.Errorf("fs: %s %s/%s: %w", op, b, key, err)
	}
	tmp := f.Name()
	closed := false
	defer func() {
		if !closed {
			f.Close()
		}
		// After a Create's link, or on any error, the temp name goes.
		if err != nil || create {
			os.Remove(tmp)
		}
	}()
	if _, err = io.WriteString(f, header+"\n"); err != nil {
		return fmt.Errorf("fs: %s %s/%s: %w", op, b, key, err)
	}
	h := sha256.New()
	if _, err = io.Copy(io.MultiWriter(f, h), body); err != nil {
		return fmt.Errorf("fs: %s %s/%s: %w", op, b, key, err)
	}
	got := hex.EncodeToString(h.Sum(nil))
	if want != "" && want != got {
		err = store.ErrChecksumMismatch
		return fmt.Errorf("fs: %s %s/%s: %w", op, b, key, err)
	}
	if _, err = f.WriteAt([]byte(got), sumAt); err != nil {
		return fmt.Errorf("fs: %s %s/%s: %w", op, b, key, err)
	}
	if err = f.Sync(); err != nil {
		return fmt.Errorf("fs: %s %s/%s: %w", op, b, key, err)
	}
	closed = true
	if err = f.Close(); err != nil {
		return fmt.Errorf("fs: %s %s/%s: %w", op, b, key, err)
	}
	if create {
		if err = os.Link(tmp, dst); err != nil {
			if errors.Is(err, fs.ErrExist) {
				err = store.ErrExists
			}
			return fmt.Errorf("fs: %s %s/%s: %w", op, b, key, err)
		}
		return nil
	}
	if err = os.Rename(tmp, dst); err != nil {
		return fmt.Errorf("fs: %s %s/%s: %w", op, b, key, err)
	}
	return nil
}

// header is the JSON form of an object's header line.
type header struct {
	ContentType        string `json:"contentType,omitempty"`
	CacheControl       string `json:"cacheControl,omitempty"`
	ContentDisposition string `json:"contentDisposition,omitempty"`
	SHA256             string `json:"sha256,omitempty"`
}

// encodeHeader writes the content type alone when it is the only header,
// as every object before CacheControl and ContentDisposition was written.
// Objects written now always have a SHA256, so always get JSON.
func encodeHeader(info store.ObjectInfo) (string, error) {
	if info.CacheControl == "" && info.ContentDisposition == "" && info.SHA256 == "" && !strings.HasPrefix(info.ContentType, "{") {
		return info.ContentType, nil
	}
	b, err := json.Marshal(header{info.ContentType, info.CacheControl, info.ContentDisposition, info.SHA256})
	return string(b), err
}

func decodeHeader(line string) (store.ObjectInfo, error) {
	if !strings.HasPrefix(line, "{") {
		return store.ObjectInfo{ContentType: line}, nil
	}
	var h header
	if err := json.Unmarshal([]byte(line), &h); err != nil {
		return store.ObjectInfo{}, err
	}
	return store.ObjectInfo{ContentType: h.ContentType, CacheControl: h.CacheControl, ContentDisposition: h.ContentDisposition, SHA256: h.SHA256}, nil
}

type readCloser struct {
	io.Reader
	io.Closer
}

// Get opens the object.
func (p *Provider) Get(ctx context.Context, b, key string) (io.ReadCloser, store.ObjectInfo, error) {
	_, src, err := p.path(b, key)
	if err != nil {
		return nil, store.ObjectInfo{}, err
	}
	f, err := os.Open(src)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, store.ObjectInfo{}, fmt.Errorf("fs: get %s/%s: %w", b, key, store.ErrNotFound)
		}
		return nil, store.ObjectInfo{}, fmt.Errorf("fs: get %s/%s: %w", b, key, err)
	}
	st, err := f.Stat()
	if err != nil || st.IsDir() {
		f.Close()
		return nil, store.ObjectInfo{}, fmt.Errorf("fs: get %s/%s: %w", b, key, store.ErrNotFound)
	}
	r := bufio.NewReader(f)
	line, err := r.ReadString('\n')
	if err == nil {
		var info store.ObjectInfo
		if info, err = decodeHeader(strings.TrimSuffix(line, "\n")); err == nil {
			info.Size = st.Size() - int64(len(line))
			return readCloser{r, f}, info, nil
		}
	}
	f.Close()
	return nil, store.ObjectInfo{}, fmt.Errorf("fs: get %s/%s: bad header: %w", b, key, err)
}

// Delete removes the object; a missing one is not an error. Empty parent
// directories stay, and DeleteBucket ignores them.
func (p *Provider) Delete(ctx context.Context, b, key string) error {
	_, dst, err := p.path(b, key)
	if err != nil {
		return err
	}
	if err := os.Remove(dst); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("fs: delete %s/%s: %w", b, key, err)
	}
	return nil
}

// DeleteBucket removes root/<bucket> when it holds no objects. Leftover
// temp files from interrupted Puts don't count, and neither do empty
// directories. A missing bucket is not an error.
func (p *Provider) DeleteBucket(ctx context.Context, name string) error {
	dir, err := p.bucketDir(name)
	if err != nil {
		return err
	}
	if _, err := os.Stat(dir); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	tmp := filepath.Join(dir, tmpDir)
	err = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if path == tmp && d.IsDir() {
			return filepath.SkipDir
		}
		if path == filepath.Join(dir, publicFile) {
			return nil
		}
		if !d.IsDir() {
			return store.ErrBucketNotEmpty
		}
		return nil
	})
	if errors.Is(err, store.ErrBucketNotEmpty) {
		return fmt.Errorf("fs: delete bucket %s: %w", name, err)
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("fs: delete bucket %s: %w", name, err)
	}
	if err := os.RemoveAll(dir); err != nil {
		return fmt.Errorf("fs: delete bucket %s: %w", name, err)
	}
	return nil
}
