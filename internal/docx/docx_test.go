package docx

import (
	"archive/zip"
	"bytes"
	"errors"
	"testing"

	"github.com/bespinian/keera-agents/internal/ooxml"
)

func zipOf(t *testing.T, parts map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, body := range parts {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write([]byte(body))
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestText(t *testing.T) {
	doc := zipOf(t, map[string]string{"word/document.xml": `<?xml version="1.0"?>` +
		`<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"><w:body>` +
		`<w:p><w:r><w:t>Hello</w:t></w:r><w:r><w:tab/><w:t xml:space="preserve"> world</w:t></w:r></w:p>` +
		`<w:p><w:r><w:t>Second</w:t><w:br/><w:t>&amp; last</w:t></w:r></w:p>` +
		// A text box is saved twice, the second time for older programs.
		`<w:p><w:r><mc:AlternateContent xmlns:mc="http://schemas.openxmlformats.org/markup-compatibility/2006">` +
		`<mc:Choice Requires="wps"><w:p><w:r><w:t>Boxed</w:t></w:r></w:p></mc:Choice>` +
		`<mc:Fallback><w:p><w:r><w:t>Boxed</w:t></w:r></w:p></mc:Fallback></mc:AlternateContent></w:r></w:p>` +
		`</w:body></w:document>`})
	got, err := Text(doc)
	if err != nil {
		t.Fatal(err)
	}
	if want := "Hello\t world\nSecond\n& last\nBoxed"; got != want {
		t.Errorf("Text = %q, want %q", got, want)
	}
}

func TestTextRefuses(t *testing.T) {
	for name, data := range map[string][]byte{
		"another zip": zipOf(t, map[string]string{"other.xml": "<a/>"}),
		"not a zip":   []byte("not a zip"),
	} {
		if _, err := Text(data); !errors.Is(err, ooxml.ErrNotOOXML) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	encrypted := append([]byte("\xd0\xcf\x11\xe0\xa1\xb1\x1a\xe1"), "E\x00n\x00c\x00r\x00y\x00p\x00t\x00e\x00d\x00P\x00a\x00c\x00k\x00a\x00g\x00e\x00"...)
	if _, err := Text(encrypted); !errors.Is(err, ooxml.ErrEncrypted) {
		t.Errorf("encrypted: err = %v", err)
	}
}
