package pdf

import (
	"bytes"
	"compress/zlib"
	"encoding/ascii85"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The files in testdata are basic.pdf, written by hand, and what qpdf makes
// of it: objstm.pdf with object and cross-reference streams, and the
// encrypted ones. Each holds the same two pages.
var wantPages = []string{
	"Letterhead AG, Bern\nGrüezi Zürich\nOffer for you\nPrice: € 100, ffix\nAfter the image.",
	"Offert02",
}

func TestPages(t *testing.T) {
	for _, file := range []string{"basic", "objstm", "rc4-40", "aes-128", "aes-256"} {
		b, err := os.ReadFile(filepath.Join("testdata", file+".pdf"))
		if err != nil {
			t.Fatal(err)
		}
		testPages(t, file, b)
		// A line added after the header makes every offset wrong, as an
		// editor that saves carelessly does.
		i := bytes.IndexByte(b, '\n') + 1
		testPages(t, file+" shifted", append(append(append([]byte{}, b[:i]...), "%x\n"...), b[i:]...))
	}
}

func testPages(t *testing.T, file string, b []byte) {
	t.Helper()
	pages, err := Pages(b)
	if err != nil {
		t.Errorf("%s: %v", file, err)
		return
	}
	if len(pages) != len(wantPages) {
		t.Errorf("%s: %d pages: %q", file, len(pages), pages)
		return
	}
	for i, want := range wantPages {
		if pages[i] != want {
			t.Errorf("%s page %d = %q, want %q", file, i+1, pages[i], want)
		}
	}
}

func TestPassword(t *testing.T) {
	b, err := os.ReadFile("testdata/password.pdf")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Pages(b); !errors.Is(err, ErrEncrypted) {
		t.Errorf("err = %v", err)
	}
}

func TestNotPDF(t *testing.T) {
	for _, b := range [][]byte{nil, []byte("hello"), []byte("%PDF-1.4\ngarbage"), []byte("%PDF-1.4\n1 0 obj << /Type /Catalog >> endobj")} {
		if _, err := Pages(b); !errors.Is(err, ErrNotPDF) {
			t.Errorf("%q: err = %v", b, err)
		}
	}
}

// build writes a PDF of the given objects, numbered from 1, with a
// cross-reference table at the offsets given by off, or the right ones.
func build(objs []string, off func(i, right int) int) []byte {
	var b bytes.Buffer
	b.WriteString("%PDF-1.4\n")
	offs := make([]int, len(objs))
	for i, o := range objs {
		offs[i] = b.Len()
		fmt.Fprintf(&b, "%d 0 obj\n%s\nendobj\n", i+1, o)
	}
	x := b.Len()
	fmt.Fprintf(&b, "xref\n0 %d\n0000000000 65535 f \n", len(objs)+1)
	for i, o := range offs {
		if off != nil {
			o = off(i, o)
		}
		fmt.Fprintf(&b, "%010d 00000 n \n", o)
	}
	fmt.Fprintf(&b, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(objs)+1, x)
	return b.Bytes()
}

func onePage(content string) []string {
	return []string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /Resources << /Font << /F1 5 0 R >> >> /Contents 4 0 R >>",
		fmt.Sprintf("<< /Length %d >>\nstream\n%s\nendstream", len(content), content),
		"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>",
	}
}

func TestDamagedXref(t *testing.T) {
	// Every offset is wrong, and the stream's length too: the objects are
	// found by looking for them.
	objs := onePage("BT /F1 10 Tf (Still readable) Tj ET")
	objs[3] = strings.Replace(objs[3], "/Length 35", "/Length 99", 1)
	if !strings.Contains(objs[3], "99") {
		t.Fatal("the length was not changed")
	}
	pages, err := Pages(build(objs, func(i, right int) int { return right + 7 }))
	if err != nil || len(pages) != 1 || pages[0] != "Still readable" {
		t.Errorf("pages = %q, %v", pages, err)
	}
}

// A string left open at the end of an inline image loses only the image,
// not the document.
func TestOpenStringInInlineImage(t *testing.T) {
	pages, err := Pages(build(onePage("BT /F1 10 Tf (kept) Tj ET BI <"), nil))
	if err != nil || len(pages) != 1 || pages[0] != "kept" {
		t.Errorf("pages = %q, %v", pages, err)
	}
}

func TestLayout(t *testing.T) {
	for content, want := range map[string]string{
		// A gap a word wide is a space; a kern is not.
		"BT /F1 10 Tf [(Hel)-20(lo)-300(world)] TJ ET": "Hello world",
		// Words placed one by one on a line.
		"BT /F1 10 Tf 10 10 Td (one) Tj 30 0 Td (two) Tj ET": "one two",
		// T* and ' start new lines.
		"BT /F1 10 Tf 12 TL (a) Tj T* (b) Tj (c) ' ET": "a\nb\nc",
		// A rotated line is still one line.
		"BT /F1 10 Tf 0 1 -1 0 100 100 Tm (up) Tj ( and up) Tj ET": "up and up",
		// Standard encoding's quotes, and octal escapes.
		"BT /F1 10 Tf (it\\047s \\(ok\\)) Tj ET": "it’s (ok)",
		// No font set: Latin-1 is a fair guess.
		"BT 10 0 0 10 0 0 Tm (plain) Tj ET": "plain",
	} {
		pages, err := Pages(build(onePage(content), nil))
		if err != nil || len(pages) != 1 || pages[0] != want {
			t.Errorf("%s = %q, %v; want %q", content, pages, err, want)
		}
	}
}

func TestFilters(t *testing.T) {
	text := []byte("BT /F1 10 Tf (Filtered) Tj ET")
	var z bytes.Buffer
	zw := zlib.NewWriter(&z)
	_, _ = zw.Write(text)
	_ = zw.Close()
	for filter, data := range map[string][]byte{
		"/ASCIIHexDecode":               fmt.Appendf(nil, "%x>", text),
		"/ASCII85Decode":                ascii85Of(text),
		"[/ASCII85Decode /FlateDecode]": ascii85Of(z.Bytes()),
		"/RunLengthDecode":              append(append([]byte{byte(len(text) - 1)}, text...), 128),
		"/LZWDecode":                    lzwOf(text),
	} {
		objs := onePage("")
		objs[3] = fmt.Sprintf("<< /Length %d /Filter %s >>\nstream\n%s\nendstream", len(data), filter, data)
		pages, err := Pages(build(objs, nil))
		if err != nil || len(pages) != 1 || pages[0] != "Filtered" {
			t.Errorf("%s: %q, %v", filter, pages, err)
		}
	}
}

func ascii85Of(b []byte) []byte {
	out := make([]byte, ascii85.MaxEncodedLen(len(b)))
	return append(out[:ascii85.Encode(out, b)], "~>"...)
}

// Each z is four zero bytes, so the output is longer than 4/5 of the input.
func TestASCII85Zeros(t *testing.T) {
	out, err := unascii85([]byte("<~ "+strings.Repeat("z", 100)+" ~>"), 1<<10)
	if err != nil || len(out) != 400 || bytes.ContainsFunc(out, func(r rune) bool { return r != 0 }) {
		t.Errorf("out = %d bytes, %v", len(out), err)
	}
	if _, err := unascii85([]byte(strings.Repeat("z", 100)), 399); err != ErrTooLarge {
		t.Errorf("over the limit: %v", err)
	}
}

// Writers get numbers wrong; a long wrong one must not take long to read.
func TestNumbers(t *testing.T) {
	for in, want := range map[string]any{
		"12":                             12,
		"-1.5":                           -1.5,
		"--1":                            -1.0,
		"1.2.3":                          1.2,
		".5":                             0.5,
		"-":                              0,
		"1" + strings.Repeat(".", 1<<20): 1.0,
	} {
		if got := (&lexer{b: []byte(in)}).number(); got != want {
			t.Errorf("%.10q = %v, want %v", in, got, want)
		}
	}
}

// One budget bounds the codes of every CMap in a document, as each font
// may hold its own.
func TestCMapBudget(t *testing.T) {
	left := 100
	for range 2 {
		cm := parseCMap([]byte("1 beginbfrange <0000> <FFFF> <0041> endbfrange"), &left)
		if len(cm.uni) > 100 {
			t.Fatalf("mapped %d codes", len(cm.uni))
		}
	}
	if left != 0 {
		t.Errorf("left = %d", left)
	}
}

// lzwOf writes b as LZW codes without compressing: a clear code, a 9-bit
// code per byte, and the end. The table fills as the reader goes, so this
// holds for short inputs only.
func lzwOf(b []byte) []byte {
	codes := append([]int{256}, make([]int, 0, len(b))...)
	for _, c := range b {
		codes = append(codes, int(c))
	}
	codes = append(codes, 257)
	var out []byte
	var acc uint32
	bits := 0
	for _, c := range codes {
		acc = acc<<9 | uint32(c)
		bits += 9
		for bits >= 8 {
			out = append(out, byte(acc>>(bits-8)))
			bits -= 8
		}
	}
	if bits > 0 {
		out = append(out, byte(acc<<(8-bits)))
	}
	return out
}

func TestUnpredictPNG(t *testing.T) {
	// Two rows of three bytes: the first with Sub, the second with Up.
	data := []byte{1, 1, 1, 1, 2, 5, 5, 5}
	out, err := unpredict(data, dict{"Predictor": 12, "Columns": 3})
	if err != nil || !bytes.Equal(out, []byte{1, 2, 3, 6, 7, 8}) {
		t.Errorf("out = %v, %v", out, err)
	}
}

func TestEncodings(t *testing.T) {
	if got := winAnsi[0x80] + winAnsi[0x9F] + winAnsi[0xFC]; got != "€Ÿü" {
		t.Errorf("WinAnsi = %q", got)
	}
	if got := macRoman[0x80] + macRoman[0xA7] + macRoman[0xFF]; got != "Äßˇ" {
		t.Errorf("MacRoman = %q", got)
	}
	for n, want := range map[string]string{
		"adieresis": "ä", "germandbls": "ß", "uni00E9": "é", "uni00660069": "fi", "u1F600": "😀",
		"f_f_i": "ffi", "a.sc": "a", "Euro": "€", "g123": "",
	} {
		if got := glyphText(n); got != want {
			t.Errorf("glyphText(%q) = %q, want %q", n, got, want)
		}
	}
}

func TestClean(t *testing.T) {
	got := clean("  ﬁne day  \n\n\n\nnext\x01 line\t \n")
	if got != "fine day\n\nnext line" {
		t.Errorf("clean = %q", got)
	}
}

func FuzzPages(f *testing.F) {
	files, _ := filepath.Glob("testdata/*.pdf")
	for _, file := range files {
		b, err := os.ReadFile(file)
		if err != nil {
			f.Fatal(err)
		}
		f.Add(b)
	}
	catchPanics = false
	defer func() { catchPanics = true }()
	f.Fuzz(func(t *testing.T, b []byte) {
		// No panic, and an answer: either text or an error.
		_, _ = Pages(b)
	})
}
