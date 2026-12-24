package clean

import (
	"bytes"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"reflect"
	"strings"
	"testing"
)

const secret = "SECRET+37.7749-122.4194"

func picture() image.Image {
	m := image.NewRGBA(image.Rect(0, 0, 64, 48))
	for i := range m.Pix {
		m.Pix[i] = byte(i * 7)
	}
	return m
}

// tiff is an EXIF block with an orientation and something to hide.
func tiff(o binary.ByteOrder, orient uint16) string {
	b := []byte("MM\x00*")
	if o == binary.LittleEndian {
		b = []byte("II*\x00")
	}
	a := o.(binary.AppendByteOrder)
	b = a.AppendUint32(b, 8)
	b = a.AppendUint16(b, 2)
	b = a.AppendUint16(b, 0x10f)
	b = a.AppendUint16(b, 2)
	b = a.AppendUint32(b, uint32(len(secret)))
	b = a.AppendUint32(b, 38)
	b = a.AppendUint16(b, 0x112)
	b = a.AppendUint16(b, 3)
	b = a.AppendUint32(b, 1)
	b = a.AppendUint16(b, orient)
	b = append(b, 0, 0)
	b = a.AppendUint32(b, 0)
	return string(b) + secret
}

func seg(m byte, p string) string {
	return "\xff" + string([]byte{m}) + string(binary.BigEndian.AppendUint16(nil, uint16(len(p)+2))) + p
}

func chunk(typ, p string) string {
	b := string(binary.BigEndian.AppendUint32(nil, uint32(len(p)))) + typ + p
	return b + string(binary.BigEndian.AppendUint32(nil, crc32.ChecksumIEEE([]byte(typ+p))))
}

func box(typ string, p ...string) string {
	s := strings.Join(p, "")
	return string(binary.BigEndian.AppendUint32(nil, uint32(len(s)+8))) + typ + s
}

func riff(typ, p string) string {
	s := typ + string(binary.LittleEndian.AppendUint32(nil, uint32(len(p)))) + p
	if len(p)%2 == 1 {
		s += "\x00"
	}
	return s
}

func run(t *testing.T, in string) string {
	t.Helper()
	var out bytes.Buffer
	if err := Copy(&out, strings.NewReader(in)); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "SECRET") {
		t.Errorf("still there: %q", out.String()[max(0, strings.Index(out.String(), "SECRET")-20):])
	}
	return out.String()
}

func samePicture(t *testing.T, a, b string) {
	t.Helper()
	x, _, err := image.Decode(strings.NewReader(a))
	if err != nil {
		t.Fatal(err)
	}
	y, _, err := image.Decode(strings.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(x, y) {
		t.Error("the picture changed")
	}
}

func TestJPEG(t *testing.T) {
	var b bytes.Buffer
	if err := jpeg.Encode(&b, picture(), nil); err != nil {
		t.Fatal(err)
	}
	body := b.String()[2:]
	for _, o := range []binary.ByteOrder{binary.BigEndian, binary.LittleEndian} {
		in := "\xff\xd8" + seg(0xe0, "JFIF\x00\x01\x02\x00\x00\x01\x00\x01\x01\x01"+secret) + seg(0xe1, "Exif\x00\x00"+tiff(o, 6)) + seg(0xe1, "http://ns.adobe.com/xap/1.0/\x00"+secret) +
			seg(0xe2, "ICC_PROFILE\x00\x01\x01profile") + seg(0xe2, "MPF\x00"+secret) + seg(0xed, "Photoshop 3.0\x00"+secret) + seg(0xfe, secret) + "\xff\xff" + body[1:] +
			"\xff\xd8" + seg(0xe1, "Exif\x00\x00"+tiff(o, 6)) + body
		out := run(t, in)
		samePicture(t, in, out)
		if !strings.Contains(out, "ICC_PROFILE\x00\x01\x01profile") {
			t.Error("the color profile is gone")
		}
		i := strings.Index(out, "Exif\x00\x00")
		if i < 0 || orientation([]byte(out[i+6:])) != 6 {
			t.Error("the orientation is gone")
		}
		if run(t, out) != out {
			t.Error("a second time changes it again")
		}
	}
}

func TestPNG(t *testing.T) {
	var b bytes.Buffer
	if err := png.Encode(&b, picture()); err != nil {
		t.Fatal(err)
	}
	s := b.String()
	in := s[:33] + chunk("tEXt", "Comment\x00"+secret) + chunk("eXIf", tiff(binary.BigEndian, 3)) + chunk("iTXt", secret) + chunk("prVt", secret) + chunk("gAMA", "\x00\x00\xb1\x8f") + s[33:] + secret
	out := run(t, in)
	samePicture(t, in, out)
	if out != s[:33]+chunk("eXIf", string(exif(3)))+chunk("gAMA", "\x00\x00\xb1\x8f")+s[33:] {
		t.Error("not what is needed to show it")
	}
}

func TestGIF(t *testing.T) {
	pal := color.Palette{color.Black, color.White, color.RGBA{255, 0, 0, 255}}
	g := &gif.GIF{LoopCount: 3}
	for i := range 3 {
		m := image.NewPaletted(image.Rect(0, 0, 40, 30), pal)
		for j := range m.Pix {
			m.Pix[j] = byte((i + j) % 3)
		}
		g.Image, g.Delay = append(g.Image, m), append(g.Delay, 7)
	}
	var b bytes.Buffer
	if err := gif.EncodeAll(&b, g); err != nil {
		t.Fatal(err)
	}
	s := b.String()
	sub := string([]byte{byte(len(secret))}) + secret + "\x00"
	end := len(s) - 1
	in := s[:end] + "\x21\xfe" + sub + "\x21\xff\x0bXMP DataXMP" + sub + s[end:] + secret
	if out := run(t, in); out != s {
		t.Error("the picture, its frames or its loop changed")
	}
}

func TestWebP(t *testing.T) {
	body := "WEBP" + riff("VP8X", "0123456789") + riff("ICCP", "profile") + riff("VP8L", "picture") + riff("EXIF", tiff(binary.LittleEndian, 8)) + riff("XMP ", secret)
	in := "RIFF" + string(binary.LittleEndian.AppendUint32(nil, uint32(len(body)))) + body
	out := run(t, in+secret)
	if len(out) != len(in) || !strings.HasPrefix(out, in[:strings.Index(in, "EXIF")]) {
		t.Error("its size or picture changed")
	}
	if i := strings.Index(out, "EXIF"); orientation([]byte(out[i+8:])) != 8 {
		t.Error("the orientation is gone")
	}
}

func TestMP4(t *testing.T) {
	media := box("mdia", box("mdhd", "x"), box("meta", secret), box("minf", box("stbl", "table")))
	for name, in := range map[string]string{
		"iphone": box("ftyp", "qt  ") + box("wide") + box("mdat", "frames") + box("moov", box("mvhd", "x"), box("trak", box("tkhd", "x"), media, box("udta", secret)), box("udta", box("\xa9xyz", secret)), box("meta", box("keys", secret))) + box("uuid", secret),
		"large":  box("ftyp", "isom") + "\x00\x00\x00\x01mdat" + string(binary.BigEndian.AppendUint64(nil, 22)) + "frames" + box("moov", box("udta", secret), "\x00\x00\x00\x00"),
		"to end": box("ftyp", "M4A ") + box("moov", box("udta", secret)) + "\x00\x00\x00\x00mdatframes",
	} {
		out := run(t, in)
		if len(out) != len(in) {
			t.Errorf("%s: %d bytes, not %d", name, len(out), len(in))
		}
		for _, s := range []string{"frames", "table"} {
			if strings.Index(out, s) != strings.Index(in, s) {
				t.Errorf("%s: %s moved", name, s)
			}
		}
	}
}

func TestOther(t *testing.T) {
	for _, s := range []string{"", "x", "%PDF-1.7 anything", "plain text\n"} {
		var out bytes.Buffer
		if err := Copy(&out, strings.NewReader(s)); err != nil || out.String() != s {
			t.Errorf("%q: %q, %v", s, out.String(), err)
		}
	}
	for _, s := range []string{box("ftyp", "heic") + secret, box("ftyp", "avif") + secret, tiff(binary.LittleEndian, 1)} {
		var out bytes.Buffer
		if err := Copy(&out, strings.NewReader(s)); !errors.Is(err, ErrCannot) || out.Len() > 0 {
			t.Errorf("%q: %v", s[:12], err)
		}
	}
	for _, s := range []string{"\xff\xd8\xff\xe1\x00", "\xff\xd8\xff\xe1\x00\x01", "\xff\xd8\xff\xdbno", "GIF89a", "\x89PNG\r\n\x1a\n\xff\xff\xff\xffIDAT", box("ftyp", "isom") + "\x00\x00\x00\x02moov", "RIFF\xff\x00\x00\x00WEBPEXIF\xff\xff\x00\x00"} {
		if err := Copy(&bytes.Buffer{}, strings.NewReader(s)); !errors.Is(err, ErrFormat) {
			t.Errorf("%q: %v", s, err)
		}
	}
}

func FuzzCopy(f *testing.F) {
	var j, p bytes.Buffer
	_ = jpeg.Encode(&j, picture(), nil)
	_ = png.Encode(&p, picture())
	f.Add(j.Bytes())
	f.Add(p.Bytes())
	f.Add([]byte(box("ftyp", "isom") + box("moov", box("trak", box("udta", secret)))))
	f.Add([]byte("GIF89a\x01\x00\x01\x00\x00\x00\x00\x21\xfe\x01x\x00\x3b"))
	f.Add([]byte("RIFF\x1c\x00\x00\x00WEBPEXIF\x10\x00\x00\x00MM\x00*\x00\x00\x00\x08\x00\x00\x00\x00\x00\x00\x00\x00"))
	f.Fuzz(func(t *testing.T, b []byte) {
		var one, two bytes.Buffer
		if Copy(&one, bytes.NewReader(b)) != nil {
			return
		}
		if one.Len() > len(b)+64 {
			t.Fatalf("%d bytes from %d", one.Len(), len(b))
		}
		if err := Copy(&two, bytes.NewReader(one.Bytes())); err != nil || !bytes.Equal(one.Bytes(), two.Bytes()) {
			t.Fatalf("cleaning it again: %v", err)
		}
	})
}
