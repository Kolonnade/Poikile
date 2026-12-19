package bucket

import (
	"fmt"
	"net/url"
	"path"
	"strings"
)

// Defaults for Template.
const (
	DefaultNoncurrentDays = 30
	IncomingDays          = 1
	IncomingPrefix        = "incoming/"
)

// CORSMethods are the only methods the one allowed origin may use.
var CORSMethods = []string{"PUT", "POST"}

// Template is the configurable part of the bucket baseline.
//
// Default encryption (SSE-S3) and versioning are always applied by every
// provider and are deliberately not fields, so they cannot be switched off.
// Public access is blocked unless PublicPrefixes is set. Objects under
// IncomingPrefix expire after IncomingDays; CORS allows CORSMethods from
// Origin only.
type Template struct {
	// Origin is the one web origin CORS allows, scheme://host[:port].
	Origin string
	// NoncurrentDays is when noncurrent versions expire.
	NoncurrentDays int
	// IncomingDays is when objects under incoming/ expire.
	IncomingDays int
	// LogBucket receives access logs; empty disables access logging.
	LogBucket string
	// PublicPrefixes makes the bucket public for keys under these
	// prefixes only, such as "photos/" or "files/": anyone with a key's
	// URL may read it, and nobody may list. Empty keeps the bucket
	// private. Use a bucket of its own for public assets, and never
	// change a bucket between private and public: copy assets instead.
	// IncomingPrefix can never be public.
	PublicPrefixes []string
}

// Public reports whether the template makes any keys public.
func (t Template) Public() bool { return len(t.PublicPrefixes) > 0 }

// IsPublicKey reports whether key is under one of t's public prefixes.
func (t Template) IsPublicKey(key string) bool {
	for _, p := range t.PublicPrefixes {
		if strings.HasPrefix(key, p) {
			return true
		}
	}
	return false
}

// Baseline returns the template with defaults for origin.
func Baseline(origin string) Template {
	return Template{Origin: origin, NoncurrentDays: DefaultNoncurrentDays, IncomingDays: IncomingDays}
}

// Validate checks the template.
func (t Template) Validate() error {
	u, err := url.Parse(t.Origin)
	if t.Origin == "" || err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" ||
		(u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" || u.User != nil {
		return fmt.Errorf("bucket: origin %q must be scheme://host[:port]", t.Origin)
	}
	if t.NoncurrentDays < 1 {
		return fmt.Errorf("bucket: NoncurrentDays must be at least 1")
	}
	if t.IncomingDays < 1 {
		return fmt.Errorf("bucket: IncomingDays must be at least 1")
	}
	for _, p := range t.PublicPrefixes {
		seg := strings.TrimSuffix(p, "/")
		if !strings.HasSuffix(p, "/") || seg == "" || path.Clean(seg) != seg || strings.HasPrefix(seg, "/") ||
			strings.HasPrefix(seg, ".") || strings.Contains(seg, "/.") || strings.ContainsAny(seg, "*?\"\\") {
			return fmt.Errorf("bucket: public prefix %q must be a clean path ending in /", p)
		}
		if strings.HasPrefix(IncomingPrefix, p) || strings.HasPrefix(p, IncomingPrefix) {
			return fmt.Errorf("bucket: %s can never be public", IncomingPrefix)
		}
	}
	if t.LogBucket != "" {
		if err := ValidateName(t.LogBucket); err != nil {
			return fmt.Errorf("bucket: log bucket: %w", err)
		}
	}
	return nil
}
