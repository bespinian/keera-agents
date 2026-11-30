// Package docx reads the text of a Word document, paragraph by paragraph,
// so an agent can read one. Pictures and formatting are left out.
package docx

import (
	"encoding/xml"
	"errors"
	"strings"

	"github.com/bespinian/keera-agents/internal/ooxml"
)

var (
	// ErrEncrypted is a document that cannot be opened without a password.
	ErrEncrypted = errors.New("the document is protected with a password")
	// ErrNotDocx is a file that is not a Word document, or too damaged to
	// read.
	ErrNotDocx = errors.New("the file is not a Word document, or is damaged")
	// ErrTooLarge is a document that unpacks to more than is read, as
	// package ooxml bounds it.
	ErrTooLarge = errors.New("the document unpacks to too much content")
)

// Text returns a document's text: a line for each paragraph, with tabs and
// line breaks kept.
func Text(data []byte) (string, error) {
	f, err := ooxml.Open(data)
	if errors.Is(err, ooxml.ErrEncrypted) {
		return "", ErrEncrypted
	}
	if err != nil {
		return "", ErrNotDocx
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
	switch {
	case f.TooLarge():
		return "", ErrTooLarge
	case err != nil:
		return "", ErrNotDocx
	}
	return strings.TrimSpace(out.String()), nil
}
