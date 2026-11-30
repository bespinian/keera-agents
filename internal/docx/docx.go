// Package docx reads the text of a Word document, paragraph by paragraph,
// so an agent can read one. Pictures and formatting are left out.
package docx

import (
	"encoding/xml"
	"strings"

	"github.com/bespinian/keera-agents/internal/ooxml"
)

// Text returns a document's text: a line for each paragraph, with tabs and
// line breaks kept. Its errors are those of package ooxml.
func Text(data []byte) (string, error) {
	f, err := ooxml.Open(data)
	if err != nil {
		return "", err
	}
	var out strings.Builder
	inText := false
	err = f.Each(f.Main("word/document.xml"), func(tok xml.Token) {
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "t":
				inText = true
			case "tab":
				out.WriteByte('\t')
			case "br", "cr":
				out.WriteByte('\n')
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "t":
				inText = false
			case "p":
				out.WriteByte('\n')
			}
		case xml.CharData:
			if inText {
				out.Write(t)
				f.Text += len(t)
			}
		}
	})
	if err := f.Err(err); err != nil {
		return "", err
	}
	return strings.TrimSpace(out.String()), nil
}
