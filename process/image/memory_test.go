package image

import (
	"bytes"
	"encoding/binary"
	"errors"
	"hash/crc32"
	stdimage "image"
	"image/color"
	"runtime"
	"testing"

	"golang.org/x/image/draw"

	pt "github.com/Kolonnade/Poikile/process/image/imagetest"
)

// pngHeader is a PNG that claims w×h in the given depth and color type,
// with no pixels.
func pngHeader(w, h uint32, depth, colorType, interlace byte) []byte {
	b := []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\x0dIHDR")
	b = binary.BigEndian.AppendUint32(b, w)
	b = binary.BigEndian.AppendUint32(b, h)
	b = append(b, depth, colorType, 0, 0, interlace)
	return binary.BigEndian.AppendUint32(b, crc32.ChecksumIEEE(b[12:]))
}

// jpegHeader is a JPEG frame header with the given samplings.
func jpegHeader(sof byte, samplings ...byte) []byte {
	b := []byte{0xff, 0xd8, 0xff, 0xe1, 0, 4, 1, 2, 0xff, sof, 0, byte(8 + 3*len(samplings)), 8, 0, 9, 0, 9, byte(len(samplings))}
	for i, s := range samplings {
		b = append(b, byte(i+1), s, 0)
	}
	return b
}

// A side longer than a JPEG can have is refused by the header: a 1×70,000
// image is few pixels, but the scaler's tables grow with the long side.
func TestProcess_RefusesLongSides(t *testing.T) {
	for _, d := range [][2]uint32{{1, 70_000}, {70_000, 1}, {1, 100_000_000}, {0x7fffffff, 0x7fffffff}} {
		if _, err := Process(bytes.NewReader(pngHeader(d[0], d[1], 8, 0, 0)), DefaultConfig()); !errors.Is(err, ErrTooManyPixels) && !errors.Is(err, ErrDecode) {
			t.Errorf("%v: %v, want ErrTooManyPixels", d, err)
		}
	}
	if _, err := Process(bytes.NewReader(pngHeader(1, 70_000, 8, 0, 0)), DefaultConfig()); !errors.Is(err, ErrTooManyPixels) {
		t.Errorf("1×70000: %v, want ErrTooManyPixels", err)
	}
}

// A few KB can decode to hundreds of MB. It is refused before that.
func TestProcess_MemoryLimit(t *testing.T) {
	cfg := DefaultConfig()
	cfg.MaxMemory = 200 << 20
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	_, err := Process(bytes.NewReader(pngHeader(8000, 8000, 16, 6, 0)), cfg)
	runtime.ReadMemStats(&after)
	if !errors.Is(err, ErrTooManyPixels) {
		t.Fatalf("err = %v, want ErrTooManyPixels", err)
	}
	if n := after.TotalAlloc - before.TotalAlloc; n > 1<<20 {
		t.Fatalf("allocated %d bytes for a refused image", n)
	}
	if _, err := Process(bytes.NewReader(pt.JPEG(640, 480, nil, nil)), cfg); err != nil {
		t.Fatalf("ordinary photo: %v", err)
	}
}

func TestDecodedBytes(t *testing.T) {
	const px = 1000 * 1000
	for name, tt := range map[string]struct {
		format string
		data   []byte
		model  color.Model
		want   int64
	}{
		"gray":        {"png", nil, color.GrayModel, px},
		"palette":     {"gif", nil, color.Palette{color.Black}, px},
		"rgba":        {"png", nil, color.NRGBAModel, 4 * px},
		"16-bit":      {"png", nil, color.NRGBA64Model, 8 * px},
		"interlaced":  {"png", pngHeader(1, 1, 16, 6, 1), color.NRGBA64Model, 16 * px},
		"4:2:0":       {"jpeg", jpegHeader(0xc0, 0x22, 0x11, 0x11), color.YCbCrModel, px * 3 / 2},
		"4:4:4":       {"jpeg", jpegHeader(0xc0, 0x11, 0x11, 0x11), color.YCbCrModel, px * 3},
		"progressive": {"jpeg", jpegHeader(0xc2, 0x22, 0x11, 0x11), color.YCbCrModel, px * 15 / 2},
		"bad jpeg":    {"jpeg", []byte{0xff, 0xd8, 0xff, 0xc0}, color.YCbCrModel, px * 20},
		"truncated":   {"jpeg", jpegHeader(0xc0, 0x22, 0x11, 0x11)[:20], color.YCbCrModel, px * 20},
	} {
		if got := decodedBytes(tt.format, tt.data, stdimage.Config{ColorModel: tt.model, Width: 1000, Height: 1000}); got != tt.want {
			t.Errorf("%s: %d, want %d", name, got, tt.want)
		}
	}
}

// Phone photos of 24 and 48 megapixels keep their previews within 256 MB
// when no full-size rendition is asked for.
func TestWorkBytes_PhonePhoto(t *testing.T) {
	vs := []Variant{{Name: "thumb", LongEdge: 480}, {Name: "display", LongEdge: 2048}}
	for _, d := range [][2]int64{{5712, 4284}, {8064, 6048}, {6048, 8064}} {
		w, h := d[0], d[1]
		if n := workBytes(w*h*3/2, w, h, vs); n > 256<<20 {
			t.Errorf("%d×%d needs %d MB", w, h, n>>20)
		}
	}
	const w, h = 11547, 8660 // 100 MP, with a full-size rendition
	if n := workBytes(w*h*4, w, h, DefaultConfig().Variants); n > DefaultMaxMemory {
		t.Errorf("100 MP with the defaults: %d MB", n>>20)
	}
}

// Scaling in strips looks the same as scaling at once, without seams.
func TestScale(t *testing.T) {
	const w, h = 1003, 701
	src := stdimage.NewNRGBA(stdimage.Rect(5, 7, 5+w, 7+h))
	for y := range h {
		for x := range w {
			c := color.NRGBA{uint8(x * 255 / w), uint8(y * 255 / h), 90, 255}
			if (x/9+y/7)%2 == 0 {
				c.B = 200
			}
			src.SetNRGBA(5+x, 7+y, c)
		}
	}
	for _, d := range [][2]int{{100, 70}, {500, 349}, {333, 700}} {
		got := scale(src, d[0], d[1])
		want := stdimage.NewRGBA(got.Bounds())
		draw.CatmullRom.Scale(want, want.Bounds(), src, src.Bounds(), draw.Src, nil)
		for i := range want.Pix {
			if n := int(got.Pix[i]) - int(want.Pix[i]); n < -4 || n > 4 {
				t.Fatalf("%v: byte %d differs by %d", d, i, n)
			}
		}
	}
	if r, _, _, _ := flatten(scale(stdimage.NewNRGBA(stdimage.Rect(0, 0, 90, 90)), 40, 40)).At(3, 3).RGBA(); r != 0xffff {
		t.Errorf("transparent became %x, want white", r)
	}
}

// What Process really holds stays near the estimate it is refused by.
func TestProcess_Memory(t *testing.T) {
	const w, h = 4032, 3024
	data := pt.JPEG(w, h, nil, &pt.EXIF{Orientation: 6})
	cfg := Config{Variants: []Variant{{Name: "thumb", LongEdge: 480, Quality: 85}, {Name: "display", LongEdge: 2048, Quality: 85}}}
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	res, err := Process(bytes.NewReader(data), cfg)
	runtime.ReadMemStats(&after)
	if err != nil {
		t.Fatal(err)
	}
	if v := res.Variants[1]; v.Width != 1536 || v.Height != 2048 || res.Width != h || res.Height != w {
		t.Fatalf("image %d×%d, display %d×%d", res.Width, res.Height, v.Width, v.Height)
	}
	// Everything allocated, freed or not: over 500 MB when the scaler had
	// the whole photo.
	if n := (after.TotalAlloc - before.TotalAlloc) >> 20; n > 250 {
		t.Errorf("allocated %d MB for a 12 MP photo", n)
	} else {
		t.Logf("allocated %d MB", n)
	}
}
