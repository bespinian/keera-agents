package pptx

import (
	"archive/zip"
	"bytes"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/bespinian/keera-agents/internal/ooxml"
)

func TestSlides(t *testing.T) {
	// Made with LibreOffice Impress: a title slide, a slide with a list, a
	// table with two lines in a cell, and notes, and a hidden slide.
	data, err := os.ReadFile("testdata/review.pptx")
	if err != nil {
		t.Fatal(err)
	}
	got, err := Slides(data)
	if err != nil {
		t.Fatal(err)
	}
	want := []Slide{
		{Title: "Quarterly review", Text: "Zürich office, Q3\n"},
		{Title: "Sales", Text: "Up 12%\nTwo new clients\nRegion\tRevenue\nNorth\t1.2 million\n", Notes: "Mention the new hires.\n"},
		{Title: "Backup", Hidden: true, Text: "Only if asked\n"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v\nwant %+v", got, want)
	}
}

const relNS = "http://schemas.openxmlformats.org/officeDocument/2006/relationships/"

// deckOf zips the parts of a presentation, with a slide for each of
// slides, listed in reverse order of their files' names.
func deckOf(t *testing.T, parts map[string]string, slides ...string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	put := func(name, body string) {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write([]byte(body))
	}
	// The main part is somewhere else than usual, and the slides are named
	// by absolute paths, as some programs write them.
	put("_rels/.rels", `<Relationships><Relationship Id="r1" Type="`+relNS+`officeDocument" Target="deck/main.xml"/></Relationships>`)
	rels, list := `<Relationships>`, ""
	for i := len(slides) - 1; i >= 0; i-- {
		n := string(rune('1' + i))
		rels += `<Relationship Id="s` + n + `" Type="` + relNS + `slide" Target="/deck/slide` + n + `.xml"/>`
		list += `<p:sldId id="25` + n + `" r:id="s` + n + `"/>`
		put("deck/slide"+n+".xml", slides[i])
	}
	put("deck/_rels/main.xml.rels", rels+`</Relationships>`)
	put("deck/main.xml", `<p:presentation xmlns:p="p" xmlns:r="`+relNS+`"><p:sldIdLst>`+list+`</p:sldIdLst></p:presentation>`)
	for name, body := range parts {
		put(name, body)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func slideXML(shapes string) string {
	return `<p:sld xmlns:p="p" xmlns:a="a" xmlns:mc="mc"><p:cSld><p:spTree>` + shapes + `</p:spTree></p:cSld></p:sld>`
}

func sp(ph, paras string) string {
	nv := `<p:nvPr/>`
	if ph != "" {
		nv = `<p:nvPr>` + ph + `</p:nvPr>`
	}
	return `<p:sp><p:nvSpPr>` + nv + `</p:nvSpPr><p:txBody>` + paras + `</p:txBody></p:sp>`
}

func TestSlidesShapes(t *testing.T) {
	first := slideXML(
		sp(`<p:ph type="ctrTitle"/>`, `<a:p><a:r><a:t>Two</a:t></a:r><a:br/><a:r><a:t>lines</a:t></a:r></a:p>`) +
			sp(`<p:ph type="sldNum"/>`, `<a:p><a:fld><a:t>‹#›</a:t></a:fld></a:p>`) +
			`<p:grpSp>` + sp("", `<a:p><a:r><a:t>In a </a:t></a:r><a:r><a:t>group</a:t></a:r></a:p><a:p/>`) + `</p:grpSp>` +
			`<mc:AlternateContent><mc:Choice>` + sp("", `<a:p><a:r><a:t>New</a:t></a:r></a:p>`) +
			`</mc:Choice><mc:Fallback>` + sp("", `<a:p><a:r><a:t>Old</a:t></a:r></a:p>`) + `</mc:Fallback></mc:AlternateContent>`)
	second := slideXML(sp(`<p:ph type="title"/>`, `<a:p><a:r><a:t>Second</a:t></a:r></a:p>`) +
		sp(`<p:ph type="title"/>`, `<a:p><a:r><a:t>Another title</a:t></a:r></a:p>`))
	notes := `<Relationships><Relationship Id="n" Type="` + relNS + `notesSlide" Target="notes.xml"/></Relationships>`
	data := deckOf(t, map[string]string{
		"deck/_rels/slide1.xml.rels": notes,
		"deck/notes.xml": slideXML(sp(`<p:ph type="sldImg"/>`, "") +
			sp(`<p:ph type="body" idx="1"/>`, `<a:p><a:r><a:t>Say hello</a:t></a:r></a:p>`) +
			sp(`<p:ph type="sldNum"/>`, `<a:p><a:r><a:t>1</a:t></a:r></a:p>`)),
	}, first, second)
	got, err := Slides(data)
	if err != nil {
		t.Fatal(err)
	}
	// The list's order, not the files' names, sets the slides' order.
	want := []Slide{
		{Title: "Second", Text: "Another title\n"},
		{Title: "Two lines", Text: "In a group\nNew\n", Notes: "Say hello\n"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v\nwant %+v", got, want)
	}
}

func TestSlidesRejects(t *testing.T) {
	// An OLE file: with a password, or an old .ppt.
	ole := []byte("\xd0\xcf\x11\xe0\xa1\xb1\x1a\xe1")
	if _, err := Slides(append(ole, "E\x00n\x00c\x00r\x00y\x00p\x00t\x00e\x00d\x00P\x00a\x00c\x00k\x00a\x00g\x00e\x00"...)); !errors.Is(err, ooxml.ErrEncrypted) {
		t.Errorf("encrypted: %v", err)
	}
	if _, err := Slides(append(ole, "PowerPoint Document"...)); !errors.Is(err, ooxml.ErrNotOOXML) {
		t.Errorf("ppt: %v", err)
	}
	if _, err := Slides([]byte("PK\x03\x04junk")); !errors.Is(err, ooxml.ErrNotOOXML) {
		t.Errorf("junk: %v", err)
	}
	if _, err := Slides(deckOf(t, nil, `<p:sld><a:p>`)); !errors.Is(err, ooxml.ErrNotOOXML) {
		t.Errorf("broken: %v", err)
	}
}

func TestSlidesTooLarge(t *testing.T) {
	// Text past ooxml.MaxText stops the reading.
	para := `<a:p><a:r><a:t>` + strings.Repeat("x", 1<<20) + `</a:t></a:r></a:p>`
	data := deckOf(t, nil, slideXML(sp("", strings.Repeat(para, ooxml.MaxText>>20+1))))
	if _, err := Slides(data); !errors.Is(err, ooxml.ErrTooLarge) {
		t.Errorf("text: %v", err)
	}
}
