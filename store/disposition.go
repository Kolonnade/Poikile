package store

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

// Attachment returns a Content-Disposition that saves the response as a
// download named filename. The name is cleaned first (see cleanFilename);
// an empty or unusable one gives a plain "attachment". Non-ASCII names get
// an RFC 5987 filename* as well as an ASCII filename fallback.
func Attachment(filename string) string {
	name := cleanFilename(filename)
	if name == "" {
		return "attachment"
	}
	v := `attachment; filename="` + asciiFilename(name) + `"`
	if asciiFilename(name) != name {
		v += "; filename*=UTF-8''" + encodeRFC5987(name)
	}
	return v
}

// cleanFilename drops path components and replaces control characters,
// quotes and backslashes, so the name is safe in a header and on disk.
func cleanFilename(s string) string {
	if i := strings.LastIndexAny(s, `/\`); i >= 0 {
		s = s[i+1:]
	}
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || r == '"' || r == utf8.RuneError {
			return '_'
		}
		return r
	}, s)
	s = strings.TrimSpace(s)
	if s == "." || s == ".." {
		return ""
	}
	return s
}

// asciiFilename is the fallback filename= for clients without filename*.
func asciiFilename(s string) string {
	return strings.Map(func(r rune) rune {
		if r > 0x7e {
			return '_'
		}
		return r
	}, s)
}

// encodeRFC5987 percent-encodes s as an RFC 5987 ext-value.
func encodeRFC5987(s string) string {
	const attr = "!#$&+-.^_`|~"
	var b strings.Builder
	for _, c := range []byte(s) {
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte(attr, c) >= 0 {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}
