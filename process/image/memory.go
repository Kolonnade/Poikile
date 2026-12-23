package image

import (
	"encoding/binary"
	stdimage "image"
	"image/color"

	"golang.org/x/image/draw"
)

// maxSide is the longest side a JPEG can have, and so any rendition. It
// also keeps an image of a few pixels by millions out of the scaler, whose
// tables grow with the longer side.
const maxSide = 1<<16 - 1

// checkSize refuses an image by its header, before anything is decoded.
func checkSize(w, h, maxPixels int64) error {
	if w > maxSide || h > maxSide || w*h > maxPixels {
		return ErrTooManyPixels
	}
	return nil
}

// decodedBytes estimates what decoding data allocates.
func decodedBytes(format string, data []byte, ic stdimage.Config) int64 {
	px := int64(ic.Width) * int64(ic.Height)
	switch format {
	case "jpeg":
		return px * jpegHalfBytes(data) / 2
	case "webp", "heif":
		// WebP: the pixels, and as much again while a lossless image or an
		// alpha plane is unpacked.
		return px * 8
	}
	n := px * 4
	switch ic.ColorModel {
	case color.GrayModel:
		n = px
	case color.Gray16Model:
		n = px * 2
	case color.RGBA64Model, color.NRGBA64Model:
		n = px * 8
	default:
		if _, ok := ic.ColorModel.(color.Palette); ok {
			n = px
		}
	}
	if format == "png" && len(data) > 28 && data[28] != 0 {
		n *= 2 // interlaced: every pass is an image of its own first
	}
	return n
}

// jpegHalfBytes returns how many half bytes per pixel a JPEG decodes to:
// one byte per sample, and four more per sample in a progressive one, whose
// coefficients are kept until the last scan. A header it can't follow gets
// the most a JPEG can need.
func jpegHalfBytes(data []byte) int64 {
	const most = 2 * 4 * 5
	for i := 2; i+4 <= len(data); {
		if data[i] != 0xff {
			return most
		}
		m := data[i+1]
		if m == 0xff { // fill byte
			i++
			continue
		}
		if m == 0x01 || (m >= 0xd0 && m <= 0xd8) { // no length
			i += 2
			continue
		}
		if m == 0xda || m == 0xd9 {
			return most
		}
		n := int(binary.BigEndian.Uint16(data[i+2:]))
		if m >= 0xc0 && m <= 0xc2 {
			seg := data[i+4:]
			if n < 8 || len(seg) < n-2 {
				return most
			}
			comps := int(seg[5])
			if comps < 1 || comps > 4 || n < 8+3*comps {
				return most
			}
			area, hmax, vmax := 0, 1, 1
			for c := range comps {
				h, v := int(seg[7+3*c]>>4), int(seg[7+3*c]&15)
				area += h * v
				hmax, vmax = max(hmax, h), max(vmax, v)
			}
			half := int64((2*area + hmax*vmax - 1) / (hmax * vmax))
			if comps == 1 {
				half = 2
			}
			if m == 0xc2 {
				half *= 5
			}
			return min(half, most)
		}
		i += 2 + n
	}
	return most
}

// workBytes estimates what Process holds at once for a w×h image: the
// decoded image, the full-size upright copy when a full-size rendition
// needs one, and the largest smaller rendition while it is made.
func workBytes(decoded, w, h int64, vs []Variant) int64 {
	full, edge := false, int64(0)
	for _, v := range vs {
		if v.LongEdge == 0 {
			full = true
		} else {
			edge = max(edge, int64(v.LongEdge))
		}
	}
	n := decoded
	if full || edge >= max(w, h) {
		n += w * h * 8 // turned upright, then flattened
	}
	if edge > 0 && edge < max(w, h) {
		// scale's step between the two directions, its strips, and the
		// result with its upright and flattened copies.
		n += edge*min(w, h)*4 + stripSize*max(w, h)*32 + edge*edge*12
	}
	return n
}

// stripSize is how many rows or columns scale works on at a time.
const stripSize = 32

// scale resizes src to dw×dh with Catmull-Rom, one direction at a time and
// in strips. Handed the whole image, the scaler keeps 32 bytes for every
// target column of every source row, which is many times the photo itself.
// Scaling one direction leaves the other's rows or columns independent of
// each other, so a strip gives the same result as the whole.
func scale(src stdimage.Image, dw, dh int) *stdimage.RGBA {
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	// A Scaler keeps its tables and buffer between strips of one size.
	scaler := func(old draw.Scaler, dw, dh, sw, sh, n, first int) draw.Scaler {
		if old != nil && n == first {
			return old
		}
		return draw.CatmullRom.NewScaler(dw, dh, sw, sh)
	}
	var z draw.Scaler
	wide := stdimage.NewRGBA(stdimage.Rect(0, 0, dw, h))
	for y := 0; y < h; y += stripSize {
		n := min(stripSize, h-y)
		z = scaler(z, dw, n, w, n, n, min(stripSize, h))
		z.Scale(wide, stdimage.Rect(0, y, dw, y+n), src, stdimage.Rect(b.Min.X, b.Min.Y+y, b.Max.X, b.Min.Y+y+n), draw.Src, nil)
	}
	z = nil
	dst := stdimage.NewRGBA(stdimage.Rect(0, 0, dw, dh))
	for x := 0; x < dw; x += stripSize {
		n := min(stripSize, dw-x)
		z = scaler(z, n, dh, n, h, n, min(stripSize, dw))
		z.Scale(dst, stdimage.Rect(x, 0, x+n, dh), wide, stdimage.Rect(x, 0, x+n, h), draw.Src, nil)
	}
	return dst
}
