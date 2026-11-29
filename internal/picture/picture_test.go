package picture

import (
	"bytes"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"testing"
)

// halves is an image of w by h, its left half red and its right half blue.
func halves(w, h int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			c := color.RGBA{R: 255, A: 255}
			if x >= w/2 {
				c = color.RGBA{B: 255, A: 255}
			}
			img.Set(x, y, c)
		}
	}
	return img
}

func encodePNG(t *testing.T, img image.Image) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// withOrientation makes a JPEG of img that says it is shown turned.
func withOrientation(t *testing.T, img image.Image, turn uint16) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 95}); err != nil {
		t.Fatal(err)
	}
	// A big-endian TIFF header and one directory with the orientation.
	tiff := []byte("MM\x00\x2a\x00\x00\x00\x08\x00\x01")
	tiff = binary.BigEndian.AppendUint16(tiff, 0x0112)
	tiff = append(tiff, 0, 3, 0, 0, 0, 1)
	tiff = binary.BigEndian.AppendUint16(tiff, turn)
	tiff = append(tiff, 0, 0, 0, 0, 0, 0)
	seg := append([]byte("Exif\x00\x00"), tiff...)
	app1 := binary.BigEndian.AppendUint16([]byte{0xff, 0xe1}, uint16(len(seg)+2))
	jpg := buf.Bytes()
	return append(append(append([]byte{}, jpg[:2]...), append(app1, seg...)...), jpg[2:]...)
}

func near(c color.Color, want color.RGBA) bool {
	r, g, b, _ := c.RGBA()
	d := func(a uint32, b uint8) bool { return int(a>>8)-int(b) < 40 && int(b)-int(a>>8) < 40 }
	return d(r, want.R) && d(g, want.G) && d(b, want.B)
}

func TestFitAsItIs(t *testing.T) {
	data := encodePNG(t, halves(40, 20))
	mime, out, err := Fit(data)
	if err != nil || mime != "image/png" || !bytes.Equal(out, data) {
		t.Errorf("Fit = %s, %d bytes, %v", mime, len(out), err)
	}
}

func TestFitScales(t *testing.T) {
	mime, out, err := Fit(encodePNG(t, halves(3000, 1000)))
	if err != nil || mime != "image/png" {
		t.Fatalf("Fit = %s, %v", mime, err)
	}
	img, err := png.Decode(bytes.NewReader(out))
	if err != nil {
		t.Fatal(err)
	}
	if b := img.Bounds(); b.Dx() != MaxSide || b.Dy() != 522 {
		t.Errorf("scaled to %v", b)
	}
	if !near(img.At(10, 10), color.RGBA{R: 255}) || !near(img.At(MaxSide-10, 10), color.RGBA{B: 255}) {
		t.Error("colours moved")
	}
}

func TestFitTurns(t *testing.T) {
	// Shown turned a quarter clockwise, the left half is the top.
	mime, out, err := Fit(withOrientation(t, halves(64, 32), 6))
	if err != nil || mime != "image/jpeg" {
		t.Fatalf("Fit = %s, %v", mime, err)
	}
	img, err := jpeg.Decode(bytes.NewReader(out))
	if err != nil {
		t.Fatal(err)
	}
	if b := img.Bounds(); b.Dx() != 32 || b.Dy() != 64 {
		t.Fatalf("turned to %v", b)
	}
	if !near(img.At(16, 8), color.RGBA{R: 255}) || !near(img.At(16, 56), color.RGBA{B: 255}) {
		t.Errorf("top %v, bottom %v", img.At(16, 8), img.At(16, 56))
	}
	// Turned the other way, the left half is the bottom.
	_, out, _ = Fit(withOrientation(t, halves(64, 32), 8))
	img, _ = jpeg.Decode(bytes.NewReader(out))
	if !near(img.At(16, 56), color.RGBA{R: 255}) {
		t.Errorf("8: bottom %v", img.At(16, 56))
	}
}

func TestUprightAll(t *testing.T) {
	// A 2 by 1 image: a, b. Each orientation's upright form.
	src := image.NewRGBA(image.Rect(0, 0, 2, 1))
	src.Pix = []uint8{1, 0, 0, 0, 2, 0, 0, 0}
	for turn, want := range map[int][]uint8{
		1: {1, 2}, 2: {2, 1}, 3: {2, 1}, 4: {1, 2},
		5: {1, 2}, 6: {1, 2}, 7: {2, 1}, 8: {2, 1},
	} {
		got := upright(src, turn)
		vals := []uint8{got.Pix[0], got.Pix[4]}
		if turn >= 5 && (got.Rect.Dx() != 1 || got.Rect.Dy() != 2) {
			t.Errorf("%d: %v", turn, got.Rect)
		}
		if !bytes.Equal(vals, want) {
			t.Errorf("%d: %v, want %v", turn, vals, want)
		}
	}
}

func TestOnWhite(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 2, 1))
	img.Pix = []uint8{0, 0, 0, 0, 100, 0, 0, 128}
	onWhite(img)
	if want := []uint8{255, 255, 255, 255, 227, 127, 127, 255}; !bytes.Equal(img.Pix, want) {
		t.Errorf("%v", img.Pix)
	}
}

func TestFitRejects(t *testing.T) {
	if _, _, err := Fit([]byte("%PDF-1.7")); !errors.Is(err, ErrFormat) {
		t.Errorf("pdf: %v", err)
	}
	webp := append([]byte("RIFF\x00\x00\x00\x00WEBP"), make([]byte, MaxBytes)...)
	if _, _, err := Fit(webp); !errors.Is(err, ErrTooLarge) {
		t.Errorf("webp: %v", err)
	}
	if mime, _, err := Fit(webp[:100]); err != nil || mime != "image/webp" {
		t.Errorf("small webp: %s, %v", mime, err)
	}
	// A header that claims 10000 by 10000 pixels is not decoded.
	big := encodePNG(t, image.NewGray(image.Rect(0, 0, 1, 1)))
	binary.BigEndian.PutUint32(big[16:], 10000)
	binary.BigEndian.PutUint32(big[20:], 10000)
	binary.BigEndian.PutUint32(big[29:], crc32.ChecksumIEEE(big[12:29]))
	if _, _, err := Fit(big); !errors.Is(err, ErrTooLarge) {
		t.Errorf("big: %v", err)
	}
	if _, _, err := Fit([]byte("\x89PNG\r\n\x1a\njunk")); !errors.Is(err, ErrFormat) {
		t.Errorf("junk: %v", err)
	}
}

func TestOrientationDamaged(t *testing.T) {
	for _, data := range [][]byte{
		{0xff, 0xd8, 0xff, 0xe1, 0xff, 0xff},
		append([]byte{0xff, 0xd8, 0xff, 0xe1, 0, 10}, "Exif\x00\x00MM"...),
		append([]byte{0xff, 0xd8, 0xff, 0xe1, 0, 20}, "Exif\x00\x00MM\x00\x2a\xff\xff\xff\xf0\x00\x00\x00\x00"...),
	} {
		if got := orientation(data); got != 1 {
			t.Errorf("%q: %d", data, got)
		}
	}
}
