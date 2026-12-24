// Package clean copies photos and videos without the data that says where
// and how they were taken: the place, the camera and its serial number, the
// name of its owner, captions. The picture itself is copied as it is, not
// compressed again.
//
// Use it when a file goes to people its uploader didn't choose, such as a
// download anyone may make.
package clean

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
)

// ErrCannot means the file is a photo in a format Copy can't clean (HEIC,
// AVIF, TIFF and raw photos built on it). Nothing has been written.
var ErrCannot = errors.New("clean: can't remove the data from this kind of photo")

// ErrFormat means the file isn't what its first bytes say. Something may have
// been written, all of it clean.
var ErrFormat = errors.New("clean: malformed file")

// Copy writes src to dst without its metadata. It goes by the file's first
// bytes, not by its name or declared type:
//
//   - JPEG, PNG, WebP, GIF: everything but what is needed to show the picture,
//     its orientation and color profile included, is left out. So is what
//     follows the picture, such as the second photo some phones add.
//   - MP4, MOV, M4A: descriptions are blanked, the size stays the same. A
//     recording of positions over time, as action cameras make it, is a track
//     like sound and stays.
//   - HEIC, AVIF, TIFF: ErrCannot.
//   - Anything else is copied unchanged: Copy knows nothing about it.
//
// The new size isn't known in advance. After an error the copy is incomplete.
func Copy(dst io.Writer, src io.Reader) error {
	r := bufio.NewReaderSize(src, 64<<10)
	w := bufio.NewWriterSize(dst, 32<<10)
	head, err := r.Peek(16)
	if err != nil && err != io.EOF {
		return err
	}
	c := &copier{r: r, w: w}
	switch kind(head) {
	case "jpeg":
		err = c.jpeg()
	case "png":
		err = c.png()
	case "gif":
		err = c.gif()
	case "webp":
		err = c.webp()
	case "mp4":
		err = c.boxes(-1, 0)
	case "cannot":
		return ErrCannot
	default:
		_, err = io.Copy(w, r)
	}
	if err == io.EOF || err == io.ErrUnexpectedEOF {
		err = fmt.Errorf("%w: it ends too early", ErrFormat)
	}
	if ferr := w.Flush(); err == nil {
		err = ferr
	}
	return err
}

func kind(b []byte) string {
	has := func(at int, s string) bool { return len(b) >= at+len(s) && string(b[at:at+len(s)]) == s }
	switch {
	case has(0, "\xff\xd8\xff"):
		return "jpeg"
	case has(0, "\x89PNG\r\n\x1a\n"):
		return "png"
	case has(0, "GIF87a"), has(0, "GIF89a"):
		return "gif"
	case has(0, "RIFF") && has(8, "WEBP"):
		return "webp"
	case has(0, "II*\x00"), has(0, "MM\x00*"), has(0, "II+\x00"), has(0, "MM\x00+"):
		return "cannot"
	case has(4, "ftyp"):
		for _, s := range []string{"heic", "heix", "hevc", "hevx", "heim", "heis", "hevm", "hevs", "mif1", "mif2", "msf1", "miaf", "avif", "avis", "avic", "crx "} {
			if has(8, s) {
				return "cannot"
			}
		}
		return "mp4"
	case has(4, "moov"), has(4, "mdat"), has(4, "wide"), has(4, "free"), has(4, "skip"), has(4, "pnot"):
		return "mp4"
	}
	return ""
}

type copier struct {
	r *bufio.Reader
	w *bufio.Writer
}

func (c *copier) read(n int64) ([]byte, error) {
	b := make([]byte, n)
	_, err := io.ReadFull(c.r, b)
	return b, err
}

func (c *copier) copy(n int64) error {
	_, err := io.CopyN(c.w, c.r, n)
	return err
}

func (c *copier) skip(n int64) error {
	_, err := io.CopyN(io.Discard, c.r, n)
	return err
}

// blank skips n bytes and writes as many zeros.
func (c *copier) blank(n int64) error {
	if err := c.skip(n); err != nil {
		return err
	}
	return c.zeros(n)
}

func (c *copier) zeros(n int64) error {
	var z [4096]byte
	for n > 0 {
		k := min(n, int64(len(z)))
		if _, err := c.w.Write(z[:k]); err != nil {
			return err
		}
		n -= k
	}
	return nil
}

func (c *copier) jpeg() error {
	if err := c.copy(2); err != nil {
		return err
	}
	oriented := false
	for {
		b, err := c.r.ReadByte()
		if err != nil {
			return err
		}
		if b != 0xff {
			return fmt.Errorf("%w: no JPEG marker", ErrFormat)
		}
		for b == 0xff { // any number of fill bytes
			if b, err = c.r.ReadByte(); err != nil {
				return err
			}
		}
		m := b
		if m == 0 {
			return fmt.Errorf("%w: no JPEG marker", ErrFormat)
		}
		if m == 0xd9 { // the end; what follows is another file
			_, err := c.w.Write([]byte{0xff, m})
			return err
		}
		if m == 0x01 || m >= 0xd0 && m <= 0xd7 {
			if _, err := c.w.Write([]byte{0xff, m}); err != nil {
				return err
			}
			continue
		}
		l, err := c.read(2)
		if err != nil {
			return err
		}
		n := int(binary.BigEndian.Uint16(l)) - 2
		if n < 0 {
			return fmt.Errorf("%w: JPEG segment", ErrFormat)
		}
		p, err := c.read(int64(n))
		if err != nil {
			return err
		}
		keep := true
		switch {
		case m == 0xe0:
			keep = bytes.HasPrefix(p, []byte("JFIF\x00"))
			if keep && len(p) > 14 { // without its thumbnail
				p = append(p[:12:12], 0, 0)
			}
		case m == 0xe2:
			keep = bytes.HasPrefix(p, []byte("ICC_PROFILE\x00"))
		case m == 0xee:
			keep = bytes.HasPrefix(p, []byte("Adobe"))
		case m == 0xe1:
			keep = false
			if t, ok := bytes.CutPrefix(p, []byte("Exif\x00")); ok && len(t) > 0 && !oriented {
				if o := orientation(t[1:]); o > 1 {
					p, keep, oriented = append([]byte("Exif\x00\x00"), exif(o)...), true, true
				}
			}
		case m > 0xe2 && m <= 0xef, m == 0xfe:
			keep = false
		}
		if keep {
			h := binary.BigEndian.AppendUint16([]byte{0xff, m}, uint16(len(p)+2))
			if _, err := c.w.Write(append(h, p...)); err != nil {
				return err
			}
		}
		if m == 0xda {
			if err := c.scan(); err != nil {
				return err
			}
		}
	}
}

// scan copies a JPEG scan's compressed data, up to the next marker.
func (c *copier) scan() error {
	for {
		b, err := c.r.Peek(2)
		if err != nil {
			return err
		}
		if n := b[1]; b[0] == 0xff && n != 0 && (n < 0xd0 || n > 0xd7) {
			return nil
		}
		if err := c.w.WriteByte(b[0]); err != nil {
			return err
		}
		if _, err := c.r.Discard(1); err != nil {
			return err
		}
	}
}

// pngKeep are the optional PNG chunks that say how to show the picture.
var pngKeep = map[string]bool{"tRNS": true, "gAMA": true, "cHRM": true, "sRGB": true, "iCCP": true, "sBIT": true, "bKGD": true, "hIST": true, "pHYs": true,
	"cICP": true, "mDCV": true, "cLLI": true, "acTL": true, "fcTL": true, "fdAT": true}

const maxExif = 1 << 20

func (c *copier) png() error {
	if err := c.copy(8); err != nil {
		return err
	}
	for {
		h, err := c.read(8)
		if err != nil {
			return err
		}
		n, typ := int64(binary.BigEndian.Uint32(h)), string(h[4:])
		if n > 1<<31-1 {
			return fmt.Errorf("%w: PNG chunk", ErrFormat)
		}
		switch {
		case typ[0] >= 'A' && typ[0] <= 'Z' || pngKeep[typ]:
			if _, err := c.w.Write(h); err != nil {
				return err
			}
			if err := c.copy(n + 4); err != nil {
				return err
			}
			if typ == "IEND" {
				return nil
			}
		case typ == "eXIf" && n <= maxExif:
			p, err := c.read(n)
			if err != nil {
				return err
			}
			if err := c.skip(4); err != nil {
				return err
			}
			if o := orientation(p); o > 1 {
				b := append([]byte("eXIf"), exif(o)...)
				out := append(binary.BigEndian.AppendUint32(nil, uint32(len(b)-4)), b...)
				if _, err := c.w.Write(binary.BigEndian.AppendUint32(out, crc32.ChecksumIEEE(b))); err != nil {
					return err
				}
			}
		default:
			if err := c.skip(n + 4); err != nil {
				return err
			}
		}
	}
}

func (c *copier) webp() error {
	h, err := c.r.Peek(12)
	if err != nil {
		return err
	}
	left := int64(binary.LittleEndian.Uint32(h[4:])) - 4
	if err := c.copy(12); err != nil {
		return err
	}
	for left >= 8 {
		h, err := c.read(8)
		if err != nil {
			return err
		}
		n := int64(binary.LittleEndian.Uint32(h[4:]))
		padded := n + n%2
		if left -= 8 + padded; left < 0 {
			return fmt.Errorf("%w: WebP chunk", ErrFormat)
		}
		if _, err := c.w.Write(h); err != nil {
			return err
		}
		switch typ := string(h[:4]); typ {
		case "VP8 ", "VP8L", "VP8X", "ALPH", "ANIM", "ANMF", "ICCP":
			err = c.copy(padded)
		case "EXIF":
			if n > maxExif {
				err = c.blank(padded)
				break
			}
			var p []byte
			if p, err = c.read(padded); err != nil {
				break
			}
			t, _ := bytes.CutPrefix(p, []byte("Exif\x00\x00"))
			min := exif(max(orientation(t), 1))
			clear(p)
			if len(min) <= int(n) {
				copy(p, min)
			}
			_, err = c.w.Write(p)
		default: // the file's size is in its first bytes, so keep it
			err = c.blank(padded)
		}
		if err != nil {
			return err
		}
	}
	return c.zeros(left)
}

func (c *copier) gif() error {
	table := func(flags byte) int64 {
		if flags&0x80 == 0 {
			return 0
		}
		return 3 << (flags&7 + 1)
	}
	h, err := c.read(13)
	if err != nil {
		return err
	}
	if _, err := c.w.Write(h); err != nil {
		return err
	}
	if err := c.copy(table(h[10])); err != nil {
		return err
	}
	for {
		b, err := c.r.ReadByte()
		if err != nil {
			return err
		}
		switch b {
		case 0x3b:
			return c.w.WriteByte(b)
		case 0x2c:
			d, err := c.read(9)
			if err != nil {
				return err
			}
			if _, err := c.w.Write(append([]byte{b}, d...)); err != nil {
				return err
			}
			if err := c.copy(table(d[8]) + 1); err != nil {
				return err
			}
			if err := c.blocks(true); err != nil {
				return err
			}
		case 0x21:
			h, err := c.r.Peek(13)
			if len(h) < 2 {
				return err
			}
			label := h[0]
			keep := label == 0xf9 || label == 0x01 ||
				label == 0xff && len(h) == 13 && (string(h[2:]) == "NETSCAPE2.0" || string(h[2:]) == "ANIMEXTS1.0")
			if keep {
				if _, err := c.w.Write([]byte{b, label}); err != nil {
					return err
				}
			}
			if err := c.skip(1); err != nil {
				return err
			}
			if err := c.blocks(keep); err != nil {
				return err
			}
		default:
			return fmt.Errorf("%w: GIF block", ErrFormat)
		}
	}
}

// blocks reads a chain of GIF data blocks.
func (c *copier) blocks(keep bool) error {
	for {
		n, err := c.r.ReadByte()
		if err != nil {
			return err
		}
		if keep {
			if err := c.w.WriteByte(n); err != nil {
				return err
			}
			err = c.copy(int64(n))
		} else {
			err = c.skip(int64(n))
		}
		if err != nil || n == 0 {
			return err
		}
	}
}

// boxes copies the boxes of an MP4 or QuickTime file, left bytes of them (-1:
// to the end). Those that describe the recording become free space, so that
// the positions in the file stay right.
func (c *copier) boxes(left int64, depth int) error {
	for left != 0 {
		if depth > 0 && left < 8 {
			// QuickTime ends some lists with a zero.
			return c.blank(left)
		}
		if _, err := c.r.Peek(1); depth == 0 && err == io.EOF {
			return nil
		}
		h, err := c.read(8)
		if err != nil {
			return err
		}
		n, typ := int64(binary.BigEndian.Uint32(h)), string(h[4:])
		body := n - 8
		if n == 1 {
			l, err := c.read(8)
			if err != nil {
				return err
			}
			h = append(h, l...)
			if n = int64(binary.BigEndian.Uint64(l)); n < 16 {
				return fmt.Errorf("%w: MP4 box", ErrFormat)
			}
			body = n - 16
		}
		toEnd := n == 0 && depth == 0
		if !toEnd && (body < 0 || left >= 0 && n > left) {
			return fmt.Errorf("%w: MP4 box", ErrFormat)
		}
		describes := typ == "udta" || typ == "meta" || typ == "uuid"
		if describes {
			copy(h[4:], "free")
		}
		if _, err := c.w.Write(h); err != nil {
			return err
		}
		switch {
		case toEnd && (describes || typ == "moov" || typ == "moof"):
			return fmt.Errorf("%w: MP4 box without a size", ErrFormat)
		case toEnd:
			_, err := io.Copy(c.w, c.r)
			return err
		case describes, typ == "free", typ == "skip":
			err = c.blank(body)
		case depth < 8 && (typ == "moov" || typ == "trak" || typ == "mdia" || typ == "moof" || typ == "traf"):
			err = c.boxes(body, depth+1)
		default:
			err = c.copy(body)
		}
		if err != nil {
			return err
		}
		if left > 0 {
			left -= n
		}
	}
	return nil
}

// orientation is the EXIF orientation (1 to 8) in a TIFF block, 0 if none.
func orientation(b []byte) int {
	if len(b) < 8 {
		return 0
	}
	var o binary.ByteOrder
	switch string(b[:4]) {
	case "II*\x00":
		o = binary.LittleEndian
	case "MM\x00*":
		o = binary.BigEndian
	default:
		return 0
	}
	at := int64(o.Uint32(b[4:]))
	if at+2 > int64(len(b)) {
		return 0
	}
	for n := int64(o.Uint16(b[at:])); n > 0; n-- {
		e := at + 2 + 12*(n-1)
		if e+12 > int64(len(b)) {
			continue
		}
		if o.Uint16(b[e:]) == 0x112 {
			if v := o.Uint16(b[e+8:]); v >= 1 && v <= 8 {
				return int(v)
			}
		}
	}
	return 0
}

// exif is a TIFF block that holds an orientation and nothing else.
func exif(orientation int) []byte {
	return []byte{'M', 'M', 0, '*', 0, 0, 0, 8, 0, 1, 0x01, 0x12, 0, 3, 0, 0, 0, 1, 0, byte(orientation), 0, 0, 0, 0, 0, 0}
}
