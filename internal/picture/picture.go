// Package picture readies a stored image for a model to see: PNG, JPEG, GIF
// or WebP, small enough for every model API, and upright. A larger image is
// scaled down, as the models would do anyway.
package picture

import (
	"bytes"
	"encoding/binary"
	"errors"
	"image"
	"image/draw"
	_ "image/gif" // registers GIF with image.Decode
	"image/jpeg"
	"image/png"

	"github.com/bespinian/keera-agents/internal/protocol"
)

var (
	// ErrFormat is a file that is not an image models read.
	ErrFormat = errors.New("the file is not a PNG, JPEG, GIF or WebP image")
	// ErrTooLarge is an image too large to read, or a WebP image, which
	// cannot be scaled down, larger than MaxBytes.
	ErrTooLarge = errors.New("the image is too large")
)

const (
	// MaxBytes is the largest image a model gets: the limit tool results
	// carry, so what Fit returns always fits.
	MaxBytes = protocol.MaxImageBytes
	// MaxSide is the longest side a model gets. Larger, the models scale
	// the image down themselves.
	MaxSide = 1568
	// maxPixels bounds what is decoded, so a small file cannot unpack to
	// gigabytes: 36 megapixels is 144 MB in memory.
	maxPixels = 36 << 20
)

// Type returns the MIME type of an image models read, by its content, or
// "".
func Type(data []byte) string {
	switch {
	case bytes.HasPrefix(data, []byte("\x89PNG\r\n\x1a\n")):
		return "image/png"
	case bytes.HasPrefix(data, []byte("\xff\xd8\xff")):
		return "image/jpeg"
	case bytes.HasPrefix(data, []byte("GIF87a")), bytes.HasPrefix(data, []byte("GIF89a")):
		return "image/gif"
	case len(data) >= 12 && string(data[:4]) == "RIFF" && string(data[8:12]) == "WEBP":
		return "image/webp"
	}
	return ""
}

// Fit returns the image as a model gets it, and its MIME type. An image
// within MaxBytes and MaxSide, and upright, is returned as it is. Another is
// turned upright and scaled to fit: as PNG when it was PNG or GIF and stays
// within MaxBytes, else as JPEG.
func Fit(data []byte) (string, []byte, error) {
	mime := Type(data)
	switch mime {
	case "":
		return "", nil, ErrFormat
	case "image/webp":
		// The standard library has no WebP; such an image is sent as it is.
		if len(data) > MaxBytes {
			return "", nil, ErrTooLarge
		}
		return mime, data, nil
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return "", nil, ErrFormat
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width*cfg.Height > maxPixels {
		return "", nil, ErrTooLarge
	}
	turn := 1
	if mime == "image/jpeg" {
		turn = orientation(data)
	}
	if len(data) <= MaxBytes && max(cfg.Width, cfg.Height) <= MaxSide && turn == 1 {
		return mime, data, nil
	}
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return "", nil, ErrFormat
	}
	b := img.Bounds()
	src := image.NewRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	draw.Draw(src, src.Rect, img, b.Min, draw.Src)
	out := upright(scale(src), turn)

	var buf bytes.Buffer
	if mime != "image/jpeg" {
		if err := png.Encode(&buf, out); err != nil {
			return "", nil, err
		}
		if buf.Len() <= MaxBytes {
			return "image/png", buf.Bytes(), nil
		}
		buf.Reset()
	}
	onWhite(out)
	if err := jpeg.Encode(&buf, out, &jpeg.Options{Quality: 85}); err != nil {
		return "", nil, err
	}
	if buf.Len() > MaxBytes {
		return "", nil, ErrTooLarge
	}
	return "image/jpeg", buf.Bytes(), nil
}

// scale shrinks src so its longest side is at most MaxSide, each pixel the
// average of those it covers.
func scale(src *image.RGBA) *image.RGBA {
	w, h := src.Rect.Dx(), src.Rect.Dy()
	if max(w, h) <= MaxSide {
		return src
	}
	dw, dh := MaxSide, max(1, h*MaxSide/w)
	if h > w {
		dw, dh = max(1, w*MaxSide/h), MaxSide
	}
	dst := image.NewRGBA(image.Rect(0, 0, dw, dh))
	for dy := range dh {
		y0, y1 := dy*h/dh, max((dy+1)*h/dh, dy*h/dh+1)
		for dx := range dw {
			x0, x1 := dx*w/dw, max((dx+1)*w/dw, dx*w/dw+1)
			var sum [4]int
			for y := y0; y < y1; y++ {
				row := src.Pix[y*src.Stride+x0*4 : y*src.Stride+x1*4]
				for i := 0; i < len(row); i += 4 {
					sum[0] += int(row[i])
					sum[1] += int(row[i+1])
					sum[2] += int(row[i+2])
					sum[3] += int(row[i+3])
				}
			}
			n := (x1 - x0) * (y1 - y0)
			o := dy*dst.Stride + dx*4
			for c := range sum {
				dst.Pix[o+c] = uint8(sum[c] / n)
			}
		}
	}
	return dst
}

// upright turns an image as its EXIF orientation, from 1 to 8, says it is
// shown. Phones store photos as the sensor saw them, and say so.
func upright(src *image.RGBA, turn int) *image.RGBA {
	if turn < 2 || turn > 8 {
		return src
	}
	w, h := src.Rect.Dx(), src.Rect.Dy()
	dw, dh := w, h
	if turn >= 5 {
		dw, dh = h, w
	}
	dst := image.NewRGBA(image.Rect(0, 0, dw, dh))
	for dy := range dh {
		for dx := range dw {
			var sx, sy int
			switch turn {
			case 2:
				sx, sy = w-1-dx, dy
			case 3:
				sx, sy = w-1-dx, h-1-dy
			case 4:
				sx, sy = dx, h-1-dy
			case 5:
				sx, sy = dy, dx
			case 6:
				sx, sy = dy, h-1-dx
			case 7:
				sx, sy = w-1-dy, h-1-dx
			case 8:
				sx, sy = w-1-dy, dx
			}
			copy(dst.Pix[dy*dst.Stride+dx*4:][:4], src.Pix[sy*src.Stride+sx*4:][:4])
		}
	}
	return dst
}

// onWhite lays an image with transparency on white, as JPEG has none.
func onWhite(img *image.RGBA) {
	for i := 0; i < len(img.Pix); i += 4 {
		// The colours are premultiplied by alpha.
		a := img.Pix[i+3]
		img.Pix[i] += 255 - a
		img.Pix[i+1] += 255 - a
		img.Pix[i+2] += 255 - a
		img.Pix[i+3] = 255
	}
}

// orientation reads a JPEG's EXIF orientation, or 1 when it has none.
func orientation(data []byte) int {
	for i := 2; i+4 <= len(data) && data[i] == 0xff; {
		marker := data[i+1]
		size := int(binary.BigEndian.Uint16(data[i+2:]))
		if marker == 0xda || size < 2 || i+2+size > len(data) {
			// The image data starts; EXIF comes before it.
			return 1
		}
		seg := data[i+4 : i+2+size]
		if marker == 0xe1 && bytes.HasPrefix(seg, []byte("Exif\x00\x00")) {
			return exifOrientation(seg[6:])
		}
		i += 2 + size
	}
	return 1
}

// exifOrientation reads the orientation tag of the first directory of a
// TIFF header.
func exifOrientation(tiff []byte) int {
	if len(tiff) < 8 {
		return 1
	}
	var order binary.ByteOrder
	switch string(tiff[:2]) {
	case "II":
		order = binary.LittleEndian
	case "MM":
		order = binary.BigEndian
	default:
		return 1
	}
	at := int(order.Uint32(tiff[4:]))
	if at < 8 || at+2 > len(tiff) {
		return 1
	}
	n := int(order.Uint16(tiff[at:]))
	for e := range n {
		entry := at + 2 + e*12
		if entry+12 > len(tiff) {
			return 1
		}
		if order.Uint16(tiff[entry:]) == 0x0112 {
			if v := int(order.Uint16(tiff[entry+8:])); v >= 1 && v <= 8 {
				return v
			}
			return 1
		}
	}
	return 1
}
