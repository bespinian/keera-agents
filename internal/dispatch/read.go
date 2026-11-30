package dispatch

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/bespinian/keera-agents/internal/connectors"
	"github.com/bespinian/keera-agents/internal/docx"
	"github.com/bespinian/keera-agents/internal/ooxml"
	"github.com/bespinian/keera-agents/internal/pdf"
	"github.com/bespinian/keera-agents/internal/picture"
	"github.com/bespinian/keera-agents/internal/pptx"
	"github.com/bespinian/keera-agents/internal/protocol"
	"github.com/bespinian/keera-agents/internal/xlsx"
)

// readBudget is how much of a file's text one read returns, leaving room in
// a tool's result for the header and the note on what is left.
const readBudget = protocol.MaxToolResult - 2<<10

// readContent is a file as a read returns it to the model: a PDF, Word
// document, workbook or presentation as its text, an image as a picture,
// and other text in parts.
func readContent(f connectors.File, content []byte, in toolArgs) (any, error) {
	if picture.Type(content) != "" {
		return imageResult(f, content)
	}
	if isImage(f) {
		return nil, fmt.Errorf("%s is an image in a format you cannot see; PNG, JPEG, GIF and WebP work", f.Name)
	}
	parsed, err := parse(f, content)
	if err != nil {
		return nil, err
	}
	switch p := parsed.(type) {
	case pdfPages:
		return pagesText(f, p, in.Pages)
	case []xlsx.Sheet:
		return xlsxText(f, p, in.Sheet, in.Part)
	case []pptx.Slide:
		return pptxText(f, p, in.Slides)
	case wordText:
		f.MimeType = "text/plain"
		return textPart(f, []byte(p), in.Part)
	}
	return textPart(f, content, in.Part)
}

type (
	// pdfPages is the text of a PDF's pages.
	pdfPages []string
	// wordText is the text of a Word document.
	wordText string
)

// parse reads a file by its format: a PDF's pages, a workbook's sheets, a
// presentation's slides or a Word document's text. Other text is nil.
// Images are left to the callers.
func parse(f connectors.File, content []byte) (any, error) {
	switch {
	case isPDF(f, content):
		pages, err := pdf.Pages(content)
		if err != nil {
			return nil, unreadable(f, err, "a PDF")
		}
		return pdfPages(pages), nil
	// A store may hand a workbook over as text already, such as CSV.
	case isXlsx(f) && !strings.HasPrefix(f.MimeType, "text/"):
		sheets, err := xlsx.Sheets(content)
		if err != nil {
			return nil, unreadable(f, err, "an Excel workbook")
		}
		return sheets, nil
	case isPptx(f) && !strings.HasPrefix(f.MimeType, "text/"):
		slides, err := pptx.Slides(content)
		if err != nil {
			return nil, unreadable(f, err, "a PowerPoint presentation")
		}
		return slides, nil
	// Some file stores turn Word documents into text; the rest hand over
	// the zip they are.
	case isDocx(f) && bytes.HasPrefix(content, []byte("PK\x03\x04")):
		text, err := docx.Text(content)
		if err != nil {
			return nil, unreadable(f, err, "a Word document")
		}
		return wordText(text), nil
	case isBinary(content):
		return nil, fmt.Errorf("%s (%s) is not text, nor a kind of file you can read", f.Name, cmp.Or(f.MimeType, "of an unknown type"))
	}
	return nil, nil
}

// readsLarge reports whether f is read past MaxFileBytes: the text of a
// PDF, a Word document or a presentation is far smaller than the file,
// whose images take the space, a workbook is read a sheet at a time, and an
// image is scaled down.
func readsLarge(f connectors.File, content []byte) bool {
	return isPDF(f, content) || isDocx(f) || isPptx(f) || isXlsx(f) || isImage(f)
}

// isBinary reports whether content is not text, by a NUL byte near its
// start, as text in any common encoding but UTF-16 has none.
func isBinary(content []byte) bool {
	return bytes.IndexByte(content[:min(len(content), 8<<10)], 0) >= 0
}

// isPDF reports whether f is a PDF, by its type, its name, or, where
// there is any, its content.
func isPDF(f connectors.File, content []byte) bool {
	return strings.EqualFold(f.MimeType, "application/pdf") ||
		strings.EqualFold(path.Ext(f.Name), ".pdf") ||
		bytes.HasPrefix(content, []byte("%PDF-"))
}

// isDocx reports whether f is a Word document, which file stores read as
// its text.
func isDocx(f connectors.File) bool {
	return strings.EqualFold(f.MimeType, "application/vnd.openxmlformats-officedocument.wordprocessingml.document") ||
		strings.EqualFold(path.Ext(f.Name), ".docx")
}

// isXlsx reports whether f is an Excel workbook, which files_read reads
// sheet by sheet.
func isXlsx(f connectors.File) bool {
	switch strings.ToLower(path.Ext(f.Name)) {
	case ".xlsx", ".xlsm":
		return true
	}
	return strings.EqualFold(f.MimeType, "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet") ||
		strings.EqualFold(f.MimeType, "application/vnd.ms-excel.sheet.macroEnabled.12")
}

// xlsxText is a workbook's text as files_read returns it: the sheet asked
// for, or as many from the first as fit, each under a heading, with its
// columns' names above its rows, so the agent can cite cells.
func xlsxText(f connectors.File, sheets []xlsx.Sheet, sheet string, part int) (string, error) {
	if len(sheets) == 0 {
		return fmt.Sprintf("%s (Excel workbook) has no sheets with cells.", f.Name), nil
	}
	return sheetsText(f, sheets, sheet, part)
}

// unreadable says why a file's parser failed on it: a password, its size,
// or else damage. kind names the format, such as "a PDF".
func unreadable(f connectors.File, err error, kind string) error {
	switch {
	case errors.Is(err, pdf.ErrEncrypted), errors.Is(err, ooxml.ErrEncrypted):
		return fmt.Errorf("%s is protected with a password; you cannot read it", f.Name)
	case errors.Is(err, pdf.ErrTooLarge), errors.Is(err, ooxml.ErrTooLarge):
		return fmt.Errorf("%s is too large to read", f.Name)
	}
	return fmt.Errorf("%s cannot be read as %s: it may be damaged", f.Name, kind)
}

// sheetsText lays out the sheets of a workbook for xlsxText.
func sheetsText(f connectors.File, sheets []xlsx.Sheet, sheet string, part int) (string, error) {
	head := workbookHead(f, sheets)
	if sheet == "" && part == 0 {
		var body strings.Builder
		shown := 0
		for _, s := range sheets {
			text := fmt.Sprintf("\n--- Sheet %q ---\n%s", s.Name, sheetBody(s, s.Text))
			if len(head)+body.Len()+len(text) > readBudget {
				break
			}
			body.WriteString(text)
			shown++
		}
		if shown > 0 {
			out := head + "\n" + body.String()
			if shown < len(sheets) {
				out += fmt.Sprintf("\n[Read on with sheet %q.]", sheets[shown].Name)
			}
			return out, nil
		}
		// The first sheet alone is too long: read it in parts.
		sheet = sheets[0].Name
	}
	i := slices.IndexFunc(sheets, func(s xlsx.Sheet) bool { return strings.EqualFold(s.Name, sheet) })
	if i < 0 {
		if sheet == "" {
			return "", errors.New("give the sheet whose part to read")
		}
		names := make([]string, len(sheets))
		for j, s := range sheets {
			names[j] = strconv.Quote(s.Name)
		}
		return "", fmt.Errorf("%s has no sheet %q; its sheets are %s", f.Name, sheet, strings.Join(names, ", "))
	}
	s := sheets[i]
	cols := sheetBody(s, "")
	parts := splitText(s.Text, max(readBudget-len(head)-len(cols)-512, 4<<10))
	if part == 0 {
		part = 1
	}
	if part < 1 || part > len(parts) {
		return "", fmt.Errorf("sheet %q has parts 1 to %d", s.Name, len(parts))
	}
	title := fmt.Sprintf("--- Sheet %q ---", s.Name)
	if len(parts) > 1 {
		title = fmt.Sprintf("--- Sheet %q, part %d of %d ---", s.Name, part, len(parts))
	}
	out := head + "\n\n" + title + "\n" + sheetBody(s, parts[part-1])
	switch {
	case part < len(parts):
		out += fmt.Sprintf("\n[Read on with sheet %q, part %d.]", s.Name, part+1)
	case i+1 < len(sheets):
		out += fmt.Sprintf("\n[Read on with sheet %q.]", sheets[i+1].Name)
	}
	return out, nil
}

// workbookHead names a workbook's sheets and their sizes, so the agent can
// choose what to read.
func workbookHead(f connectors.File, sheets []xlsx.Sheet) string {
	list := make([]string, len(sheets))
	for i, s := range sheets {
		item := strconv.Quote(s.Name)
		if s.Hidden {
			item += " (hidden)"
		}
		switch {
		case s.Rows == 0:
			item += ": empty"
		case s.Cols == 1:
			item += fmt.Sprintf(": %d rows, column A", s.Rows)
		default:
			item += fmt.Sprintf(": %d rows, columns A-%s", s.Rows, xlsx.Column(s.Cols))
		}
		list[i] = item
	}
	return fmt.Sprintf("%s (Excel workbook, %d sheets: %s)", f.Name, len(sheets), strings.Join(list, "; "))
}

// sheetBody is rows of a sheet under its columns' names. Names too many to
// help, of a sheet whose last cell is far right, are left out.
func sheetBody(s xlsx.Sheet, rows string) string {
	if s.Rows == 0 {
		return "(empty)\n"
	}
	var cols strings.Builder
	for c := 1; c <= s.Cols && cols.Len() < 4<<10; c++ {
		cols.WriteString("\t" + xlsx.Column(c))
	}
	if cols.Len() >= 4<<10 {
		return rows
	}
	return cols.String() + "\n" + rows
}

// pagesText is the pages asked for, or as many from the first as fit, each
// under a heading, so the agent can cite pages and read on.
func pagesText(f connectors.File, text []string, pages string) (string, error) {
	n := len(text)
	if !hasText(text) {
		return fmt.Sprintf("%s (PDF, %d pages) has no text in it: it is likely scanned, and you cannot read it.", f.Name, n), nil
	}
	return rangeText(fmt.Sprintf("%s (PDF, %d pages)", f.Name, n), pageSections(text), pages, "page", "the PDF")
}

// pageSections are a PDF's pages, each under a heading.
func pageSections(text []string) []string {
	sections := make([]string, len(text))
	for i, p := range text {
		sections[i] = fmt.Sprintf("\n--- Page %d ---\n%s\n", i+1, p)
	}
	return sections
}

// hasText reports whether a PDF's pages hold any text.
func hasText(pages []string) bool {
	return slices.ContainsFunc(pages, func(p string) bool { return strings.TrimSpace(p) != "" })
}

// isPptx reports whether f is a PowerPoint presentation, which files_read
// reads slide by slide.
func isPptx(f connectors.File) bool {
	switch strings.ToLower(path.Ext(f.Name)) {
	case ".pptx", ".pptm", ".ppsx", ".ppsm":
		return true
	}
	switch strings.ToLower(f.MimeType) {
	case "application/vnd.openxmlformats-officedocument.presentationml.presentation",
		"application/vnd.openxmlformats-officedocument.presentationml.slideshow",
		"application/vnd.ms-powerpoint.presentation.macroenabled.12",
		"application/vnd.ms-powerpoint.slideshow.macroenabled.12":
		return true
	}
	return false
}

// pptxText is a presentation's text as files_read returns it: the slides
// asked for, or as many from the first as fit, each with its title and
// speaker notes.
func pptxText(f connectors.File, deck []pptx.Slide, slides string) (string, error) {
	if len(deck) == 0 {
		return fmt.Sprintf("%s (PowerPoint presentation) has no slides.", f.Name), nil
	}
	n := len(deck)
	if !slices.ContainsFunc(deck, func(s pptx.Slide) bool { return s.Title != "" || s.Text != "" || s.Notes != "" }) {
		return fmt.Sprintf("%s (PowerPoint presentation, %d slides) has no text in it: its slides hold only pictures, which you cannot read.", f.Name, n), nil
	}
	return rangeText(fmt.Sprintf("%s (PowerPoint presentation, %d slides)", f.Name, n), slideSections(deck), slides, "slide", "the presentation")
}

// slideSections are a presentation's slides, each under a heading with its
// title, and with its speaker notes.
func slideSections(deck []pptx.Slide) []string {
	sections := make([]string, len(deck))
	for i, s := range deck {
		var b strings.Builder
		fmt.Fprintf(&b, "\n--- Slide %d", i+1)
		if s.Hidden {
			b.WriteString(" (hidden)")
		}
		if s.Title != "" {
			b.WriteString(": " + s.Title)
		}
		b.WriteString(" ---\n")
		switch {
		case s.Text != "":
			b.WriteString(s.Text)
		case s.Title == "":
			b.WriteString("(no text)\n")
		}
		if s.Notes != "" {
			b.WriteString("Speaker notes:\n" + s.Notes)
		}
		sections[i] = b.String()
	}
	return sections
}

// rangeText is the sections asked for, such as a PDF's pages, or as many
// from the first as fit, so the agent can read on with the rest.
func rangeText(head string, sections []string, want, unit, whole string) (string, error) {
	first, last, err := sectionRange(want, len(sections), unit, whole)
	if err != nil {
		return "", err
	}
	var body strings.Builder
	shown := first - 1
	for i := first; i <= last; i++ {
		part := sections[i-1]
		if i > first && body.Len()+len(part) > readBudget {
			break
		}
		body.WriteString(part)
		shown = i
	}
	if shown > first {
		head += fmt.Sprintf(": %ss %d-%d", unit, first, shown)
	} else {
		head += fmt.Sprintf(": %s %d", unit, first)
	}
	out := head + "\n" + body.String()
	if shown < last {
		out += fmt.Sprintf("\n[Read on with %ss \"%d-%d\".]", unit, shown+1, last)
	}
	return out, nil
}

// sectionRange reads a range of n sections, such as "5", "5-12" or "5-".
// Empty is every section.
func sectionRange(want string, n int, unit, whole string) (int, int, error) {
	if want == "" {
		return 1, n, nil
	}
	bad := fmt.Errorf("%ss must be a %s or a range, such as 5 or 5-12; %s has %d %ss", unit, unit, whole, n, unit)
	from, to, isRange := strings.Cut(strings.ReplaceAll(want, "–", "-"), "-")
	first, err := strconv.Atoi(strings.TrimSpace(from))
	if err != nil {
		return 0, 0, bad
	}
	last := first
	switch to = strings.TrimSpace(to); {
	case isRange && to == "":
		last = n
	case isRange:
		if last, err = strconv.Atoi(to); err != nil {
			return 0, 0, bad
		}
	}
	if first < 1 || first > n || last < first {
		return 0, 0, bad
	}
	return first, min(last, n), nil
}

// textPart is part n, from 1, of a file's text as files_read returns it.
// A text longer than one read is cut into parts at line breaks, so the
// agent can read on.
func textPart(f connectors.File, content []byte, n int) (string, error) {
	parts := splitText(string(content), readBudget)
	if n == 0 {
		n = 1
	}
	if n < 1 || n > len(parts) {
		return "", fmt.Errorf("part must be from 1 to %d", len(parts))
	}
	head := fmt.Sprintf("%s (%s, %d bytes)", f.Name, f.MimeType, len(content))
	if len(parts) == 1 {
		return head + "\n\n" + parts[0], nil
	}
	out := fmt.Sprintf("%s: part %d of %d\n\n%s", head, n, len(parts), parts[n-1])
	if n < len(parts) {
		out += fmt.Sprintf("\n[Read on with part %d.]", n+1)
	}
	return out, nil
}

// splitText cuts s into parts of at most size bytes, after a line break
// where there is one, and never inside a character.
func splitText(s string, size int) []string {
	parts := []string{}
	for len(s) > size {
		cut := strings.LastIndexByte(s[:size], '\n') + 1
		if cut == 0 {
			cut = size
			for cut > 0 && !utf8.RuneStart(s[cut]) {
				cut--
			}
		}
		parts = append(parts, s[:cut])
		s = s[cut:]
	}
	return append(parts, s)
}

// isImage reports whether f is an image by its type or name, whether or
// not in a format a model sees. SVG is text, and read as such.
func isImage(f connectors.File) bool {
	mime := strings.ToLower(f.MimeType)
	if strings.HasPrefix(mime, "image/") && !strings.HasPrefix(mime, "image/svg") {
		return true
	}
	switch strings.ToLower(path.Ext(f.Name)) {
	case ".png", ".jpg", ".jpeg", ".gif", ".webp", ".heic", ".heif", ".avif", ".bmp", ".tif", ".tiff":
		return true
	}
	return false
}

// imageResult is an image as files_read returns it: for the model to see,
// scaled down and turned upright where it needs to be.
func imageResult(f connectors.File, content []byte) (protocol.ToolResult, error) {
	mime, data, err := picture.Fit(content)
	switch {
	case errors.Is(err, picture.ErrTooLarge):
		return protocol.ToolResult{}, fmt.Errorf("%s is too large an image to see", f.Name)
	case err != nil:
		return protocol.ToolResult{}, fmt.Errorf("%s cannot be read as an image: it may be damaged", f.Name)
	}
	// Fit returns only formats ImageURL takes, within its limit, so the URL
	// is never empty.
	url := protocol.ImageURL(mime, data)
	return protocol.ToolResult{Content: fmt.Sprintf("%s (%s, %d bytes)", f.Name, mime, len(content)), Images: []string{url}}, nil
}
