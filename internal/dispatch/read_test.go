package dispatch

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/bespinian/keera-agents/internal/connectors"
	"github.com/bespinian/keera-agents/internal/protocol"
	"github.com/bespinian/keera-agents/internal/xlsx"
)

func TestSectionRange(t *testing.T) {
	for in, want := range map[string]string{
		"": "1-10", "3": "3-3", "3-7": "3-7", "3 - 7": "3-7", "3–7": "3-7", "8-": "8-10", "8-99": "8-10",
		"0": "error", "11": "error", "7-3": "error", "x": "error", "1-x": "error",
	} {
		first, last, err := sectionRange(in, 10, "page", "the PDF")
		got := fmt.Sprintf("%d-%d", first, last)
		if err != nil {
			got = "error"
		}
		if got != want {
			t.Errorf("sectionRange(%q) = %s, want %s", in, got, want)
		}
	}
}

func TestPDFText(t *testing.T) {
	b, err := os.ReadFile("../pdf/testdata/basic.pdf")
	if err != nil {
		t.Fatal(err)
	}
	f := connectors.File{Name: "Offerte.pdf"}
	if !isPDF(connectors.File{Name: "x.PDF"}, nil) || !isPDF(connectors.File{Name: "x"}, b) || !isPDF(f, nil) {
		t.Error("isPDF")
	}
	got, err := readText(f, b, toolArgs{})
	if err != nil || !strings.HasPrefix(got, "Offerte.pdf (PDF, 2 pages): pages 1-2\n\n--- Page 1 ---\nLetterhead AG") ||
		!strings.Contains(got, "--- Page 2 ---\nOffert02") || strings.Contains(got, "Read on") {
		t.Errorf("all = %q, %v", got, err)
	}
	got, err = readText(f, b, toolArgs{Pages: "2"})
	if err != nil || got != "Offerte.pdf (PDF, 2 pages): page 2\n\n--- Page 2 ---\nOffert02\n" {
		t.Errorf("page 2 = %q, %v", got, err)
	}
	if _, err := readText(f, b, toolArgs{Pages: "3"}); err == nil || !strings.Contains(err.Error(), "has 2 pages") {
		t.Errorf("page 3: %v", err)
	}

	locked, err := os.ReadFile("../pdf/testdata/password.pdf")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := readText(f, locked, toolArgs{}); err == nil || !strings.Contains(err.Error(), "password") {
		t.Errorf("locked: %v", err)
	}
	if _, err := readText(f, []byte("%PDF-1.4 junk"), toolArgs{}); err == nil || !strings.Contains(err.Error(), "damaged") {
		t.Errorf("junk: %v", err)
	}
}

func TestPagesTextBudget(t *testing.T) {
	// Pages of 20 KiB each: three fit in one read, and the rest are left
	// for the next.
	text := slices.Repeat([]string{strings.Repeat("word ", 4<<10)}, 5)
	f := connectors.File{Name: "long.pdf"}
	got, err := pagesText(f, text, "")
	if err != nil || !strings.HasPrefix(got, "long.pdf (PDF, 5 pages): pages 1-3\n") || !strings.HasSuffix(got, `[Read on with pages "4-5".]`) {
		t.Errorf("got %.80q ... %q, %v", got, got[max(0, len(got)-40):], err)
	}
	got, err = pagesText(f, text, "5")
	if err != nil || !strings.HasPrefix(got, "long.pdf (PDF, 5 pages): page 5\n") || strings.Contains(got, "Read on") {
		t.Errorf("page 5 = %.80q, %v", got, err)
	}
}

func TestPptxText(t *testing.T) {
	b, err := os.ReadFile("../pptx/testdata/review.pptx")
	if err != nil {
		t.Fatal(err)
	}
	f := connectors.File{Name: "Review.pptx"}
	if !isPptx(connectors.File{Name: "x.PPSX"}) || !isPptx(connectors.File{Name: "x", MimeType: "application/vnd.openxmlformats-officedocument.presentationml.presentation"}) || isPptx(connectors.File{Name: "x.ppt"}) {
		t.Error("isPptx")
	}
	got, err := readText(f, b, toolArgs{})
	want := "Review.pptx (PowerPoint presentation, 3 slides): slides 1-3\n" +
		"\n--- Slide 1: Quarterly review ---\nZürich office, Q3\n" +
		"\n--- Slide 2: Sales ---\nUp 12%\nTwo new clients\nRegion\tRevenue\nNorth\t1.2 million\nSpeaker notes:\nMention the new hires.\n" +
		"\n--- Slide 3 (hidden): Backup ---\nOnly if asked\n"
	if err != nil || got != want {
		t.Errorf("all = %q, %v", got, err)
	}
	got, err = readText(f, b, toolArgs{Slides: "3"})
	if err != nil || got != "Review.pptx (PowerPoint presentation, 3 slides): slide 3\n\n--- Slide 3 (hidden): Backup ---\nOnly if asked\n" {
		t.Errorf("slide 3 = %q, %v", got, err)
	}
	if _, err := readText(f, b, toolArgs{Slides: "4"}); err == nil || !strings.Contains(err.Error(), "the presentation has 3 slides") {
		t.Errorf("slide 4: %v", err)
	}
	if _, err := readText(f, []byte("PK\x03\x04junk"), toolArgs{}); err == nil || !strings.Contains(err.Error(), "damaged") {
		t.Errorf("junk: %v", err)
	}
}

func TestIsImage(t *testing.T) {
	for f, want := range map[connectors.File]bool{
		{Name: "a.PNG"}: true, {Name: "a.heic"}: true, {Name: "a", MimeType: "image/jpeg"}: true,
		{Name: "a.svg"}: false, {Name: "a", MimeType: "image/svg+xml"}: false, {Name: "a.pdf"}: false,
	} {
		if isImage(f) != want {
			t.Errorf("isImage(%+v) = %v", f, !want)
		}
	}
	f := connectors.File{Name: "x.png"}
	if _, err := imageResult(f, []byte("\x89PNG\r\n\x1a\njunk")); err == nil || !strings.Contains(err.Error(), "damaged") {
		t.Errorf("junk: %v", err)
	}
}

func TestXlsxText(t *testing.T) {
	b, err := os.ReadFile("../xlsx/testdata/budget.xlsx")
	if err != nil {
		t.Fatal(err)
	}
	f := connectors.File{Name: "Budget.xlsx"}
	if !isXlsx(connectors.File{Name: "x.XLSM"}) || !isXlsx(connectors.File{Name: "x", MimeType: "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"}) || isXlsx(connectors.File{Name: "x.xls"}) {
		t.Error("isXlsx")
	}
	const head = `Budget.xlsx (Excel workbook, 2 sheets: "Budget": 4 rows, columns A-D; "Notes" (hidden): 2 rows, columns A-C)`
	got, err := readText(f, b, toolArgs{})
	want := head + "\n\n--- Sheet \"Budget\" ---\n\tA\tB\tC\tD\n1\tItem\tAmount\tDate\tPaid\n2\tRent\t1500\t2025-03-01\t1\n" +
		"3\tFood in Zürich\t420.1\t2025-03-14\t0\n5\tTotal\t1920.1\t\ttwo lines\n" +
		"\n--- Sheet \"Notes\" ---\n\tA\tB\tC\n1\tChecked by Ada\n3\t\t\tRent\n"
	if err != nil || got != want {
		t.Errorf("all = %q, %v", got, err)
	}
	got, err = readText(f, b, toolArgs{Sheet: "notes"})
	if err != nil || got != head+"\n\n--- Sheet \"Notes\" ---\n\tA\tB\tC\n1\tChecked by Ada\n3\t\t\tRent\n" {
		t.Errorf("Notes = %q, %v", got, err)
	}
	if _, err := readText(f, b, toolArgs{Sheet: "Q3"}); err == nil || !strings.Contains(err.Error(), `its sheets are "Budget", "Notes"`) {
		t.Errorf("Q3: %v", err)
	}
	if _, err := readText(f, b, toolArgs{Sheet: "Budget", Part: 2}); err == nil || !strings.Contains(err.Error(), "parts 1 to 1") {
		t.Errorf("part 2: %v", err)
	}
	if _, err := readText(f, []byte("PK\x03\x04junk"), toolArgs{}); err == nil || !strings.Contains(err.Error(), "damaged") {
		t.Errorf("junk: %v", err)
	}
}

func TestSheetsTextBudget(t *testing.T) {
	// Rows of 1 KiB: a sheet of 100 is read in two parts, and its parts
	// and the next sheet are offered.
	var long strings.Builder
	for i := 1; i <= 100; i++ {
		fmt.Fprintf(&long, "%d\t%s\n", i, strings.Repeat("x", 1<<10))
	}
	sheets := []xlsx.Sheet{
		{Name: "Big", Rows: 100, Cols: 1, Text: long.String()},
		{Name: "Small", Rows: 1, Cols: 2, Text: "1\ta\tb\n"},
		{Name: "Blank"},
	}
	f := connectors.File{Name: "Book.xlsx"}
	got, err := sheetsText(f, sheets, "", 0)
	if err != nil || !strings.Contains(got, `--- Sheet "Big", part 1 of 2 ---`+"\n\tA\n1\t") || !strings.HasSuffix(got, `[Read on with sheet "Big", part 2.]`) {
		t.Errorf("first = %.200q ... %q, %v", got, got[max(0, len(got)-60):], err)
	}
	got, err = sheetsText(f, sheets, "big", 2)
	if err != nil || !strings.Contains(got, `part 2 of 2 ---`+"\n\tA\n") || !strings.Contains(got, "\n100\t") || !strings.HasSuffix(got, `[Read on with sheet "Small".]`) {
		t.Errorf("part 2 = %.200q ... %q, %v", got, got[max(0, len(got)-60):], err)
	}
	got, err = sheetsText(f, sheets[1:], "", 0)
	if err != nil || !strings.HasSuffix(got, "--- Sheet \"Small\" ---\n\tA\tB\n1\ta\tb\n\n--- Sheet \"Blank\" ---\n(empty)\n") ||
		!strings.Contains(got, `"Blank": empty`) {
		t.Errorf("small = %q, %v", got, err)
	}
	if _, err := sheetsText(f, sheets, "", 2); err == nil {
		t.Error("a part without a sheet")
	}
}

func TestSplitText(t *testing.T) {
	for _, c := range []struct {
		in   string
		size int
		want []string
	}{
		{"short", 10, []string{"short"}},
		{"aaaa\nbbbb\ncccc\n", 10, []string{"aaaa\nbbbb\n", "cccc\n"}},
		{"abcdefghij", 4, []string{"abcd", "efgh", "ij"}},
		// Not inside a character: ä is two bytes.
		{"ääää", 3, []string{"ä", "ä", "ä", "ä"}},
	} {
		if got := splitText(c.in, c.size); !slices.Equal(got, c.want) {
			t.Errorf("splitText(%q, %d) = %q, want %q", c.in, c.size, got, c.want)
		}
	}
}

func TestTextPart(t *testing.T) {
	f := connectors.File{Name: "Vertrag.docx", MimeType: "text/plain"}
	if got, err := textPart(f, []byte("hello"), 0); err != nil || got != "Vertrag.docx (text/plain, 5 bytes)\n\nhello" {
		t.Errorf("short = %q, %v", got, err)
	}
	// 150 lines of 1000 bytes: three parts.
	long := []byte(strings.Repeat(strings.Repeat("x", 999)+"\n", 150))
	got, err := textPart(f, long, 0)
	if err != nil || !strings.HasPrefix(got, "Vertrag.docx (text/plain, 150000 bytes): part 1 of 3\n\nxxx") ||
		!strings.HasSuffix(got, "\n[Read on with part 2.]") || len(got) > protocol.MaxToolResult {
		t.Errorf("part 1 = %.80q ... %q, %v", got, got[max(0, len(got)-30):], err)
	}
	got, err = textPart(f, long, 3)
	if err != nil || !strings.Contains(got, "part 3 of 3") || strings.Contains(got, "Read on") {
		t.Errorf("part 3 = %.80q, %v", got, err)
	}
	if _, err := textPart(f, long, 4); err == nil || !strings.Contains(err.Error(), "from 1 to 3") {
		t.Errorf("part 4: %v", err)
	}
}

// A file a tool fetched, such as an email's attachment, is read as
// files_read reads one.
func TestReadDownload(t *testing.T) {
	pdf, err := os.ReadFile("../pdf/testdata/basic.pdf")
	if err != nil {
		t.Fatal(err)
	}
	var doc bytes.Buffer
	zw := zip.NewWriter(&doc)
	w, _ := zw.Create("word/document.xml")
	_, _ = w.Write([]byte(`<w:document xmlns:w="w"><w:body><w:p><w:r><w:t>Offer for Acme</w:t></w:r></w:p></w:body></w:document>`))
	_ = zw.Close()

	read := func(name, mime string, content []byte, args string) (string, error) {
		out, err := readDownload(connectors.Download{File: connectors.File{Name: name, MimeType: mime}, Content: content}, json.RawMessage(args))
		s, _ := out.(string)
		return s, err
	}
	if got, err := read("invoice.pdf", "application/pdf", pdf, `{"id":"m1","pages":"1"}`); err != nil || !strings.Contains(got, "--- Page 1 ---") {
		t.Errorf("a PDF = %q, %v", got, err)
	}
	if got, err := read("offer.docx", "", doc.Bytes(), `{}`); err != nil || !strings.Contains(got, "Offer for Acme") {
		t.Errorf("a Word document = %q, %v", got, err)
	}
	if got, err := read("note.txt", "text/plain", []byte("hello"), `{}`); err != nil || !strings.HasSuffix(got, "hello") {
		t.Errorf("text = %q, %v", got, err)
	}
	if _, err := read("archive.zip", "application/zip", []byte("PK\x03\x04\x00\x00"), `{}`); err == nil || !strings.Contains(err.Error(), "not text") {
		t.Errorf("a zip: %v", err)
	}
	if _, err := read("log.txt", "text/plain", bytes.Repeat([]byte("x"), connectors.MaxFileBytes+1), `{}`); err == nil {
		t.Error("a text over MaxFileBytes was read")
	}
	if got, err := read("call.m4a", "audio/mp4", []byte("x"), `{}`); err != nil || !strings.Contains(got, "is audio") {
		t.Errorf("audio = %q, %v", got, err)
	}
}

// readText is readContent for a file read as text.
func readText(f connectors.File, content []byte, in toolArgs) (string, error) {
	out, err := readContent(f, content, in)
	s, _ := out.(string)
	return s, err
}
