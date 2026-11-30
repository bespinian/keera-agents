package ooxml

import (
	"encoding/xml"
	"errors"
	"strings"
	"testing"

	"github.com/bespinian/keera-agents/internal/ooxml/ooxmltest"
)

const relsHead = `<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">`

func TestRels(t *testing.T) {
	f, err := open(ooxmltest.Zip(t, map[string]string{
		"_rels/.rels": relsHead +
			`<Relationship Id="r1" Type="http://x/officeDocument" Target="/doc/main.xml"/></Relationships>`,
		"doc/_rels/main.xml.rels": relsHead +
			`<Relationship Id="a" Type="http://x/sheet" Target="parts/one.xml"/>` +
			`<Relationship Id="b" Type="http://x/hyperlink" Target="https://example.com" TargetMode="External"/>` +
			`</Relationships>`,
	}))
	if err != nil {
		t.Fatal(err)
	}
	if got := f.Main("fallback.xml"); got != "doc/main.xml" {
		t.Errorf("Main = %q", got)
	}
	rels, err := f.Rels("doc/main.xml")
	if err != nil {
		t.Fatal(err)
	}
	// Targets are paths in the zip; links out of it are left out.
	if len(rels) != 1 || rels["a"] != (Rel{Kind: "sheet", Target: "doc/parts/one.xml"}) {
		t.Errorf("Rels = %+v", rels)
	}
	if _, err := f.Rels("doc/missing.xml"); !errors.Is(err, ErrNotOOXML) {
		t.Errorf("missing part: %v", err)
	}
}

func TestOpenRejects(t *testing.T) {
	ole := "\xd0\xcf\x11\xe0\xa1\xb1\x1a\xe1"
	if _, err := open([]byte(ole + encryptedPackage)); !errors.Is(err, ErrEncrypted) {
		t.Errorf("encrypted: %v", err)
	}
	if _, err := open([]byte(ole + "Workbook")); !errors.Is(err, ErrNotOOXML) {
		t.Errorf("old format: %v", err)
	}
	if _, err := open([]byte("PK\x03\x04junk")); !errors.Is(err, ErrNotOOXML) {
		t.Errorf("junk: %v", err)
	}
}

func TestTooLarge(t *testing.T) {
	f, err := open(ooxmltest.Zip(t, map[string]string{"a.xml": "<a>" + strings.Repeat("x", 1<<10) + "</a>"}))
	if err != nil {
		t.Fatal(err)
	}
	f.left = 100
	if err := f.Each("a.xml", func(xml.Token) {}); err == nil || !f.tooLarge() {
		t.Errorf("unzipped past the limit: %v", err)
	}
}
