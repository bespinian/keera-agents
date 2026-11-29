// Package pptx reads the text of a PowerPoint presentation, slide by slide,
// with each slide's speaker notes, so an agent can read one. Pictures,
// charts and SmartArt are left out.
package pptx

import (
	"encoding/xml"
	"errors"
	"strings"

	"github.com/bespinian/keera-agents/internal/ooxml"
)

var (
	// ErrEncrypted is a presentation that cannot be opened without a
	// password.
	ErrEncrypted = errors.New("the presentation is protected with a password")
	// ErrNotPPTX is a file that is not a PowerPoint presentation, or too
	// damaged to read.
	ErrNotPPTX = errors.New("the file is not a PowerPoint presentation, or is damaged")
	// ErrTooLarge is a presentation that unpacks to more than is read, as
	// package ooxml bounds it.
	ErrTooLarge = errors.New("the presentation unpacks to too much content")
)

// Slide is one slide's text.
type Slide struct {
	// Title is the text of the slide's title, on one line.
	Title  string
	Hidden bool
	// Text is the rest of the slide's text: a line for each paragraph, and
	// for each row of a table, its cells separated by tabs.
	Text  string
	Notes string
}

// Slides returns the slides of a presentation, in its order.
func Slides(data []byte) (slides []Slide, err error) {
	f, err := ooxml.Open(data)
	if errors.Is(err, ooxml.ErrEncrypted) {
		return nil, ErrEncrypted
	}
	if err != nil {
		return nil, ErrNotPPTX
	}
	d := &deck{File: f}
	defer func() {
		switch {
		case f.TooLarge():
			slides, err = nil, ErrTooLarge
		case err != nil:
			slides, err = nil, ErrNotPPTX
		}
	}()
	return d.read()
}

type deck struct{ *ooxml.File }

func (d *deck) read() ([]Slide, error) {
	main := d.Main("ppt/presentation.xml")
	// The list of slides sets their order; their files' names need not.
	var ids []string
	err := d.Each(main, func(tok xml.Token) {
		e, ok := tok.(xml.StartElement)
		if !ok || e.Name.Local != "sldId" {
			return
		}
		// The slide's own id has no namespace; r:id names its part.
		for _, a := range e.Attr {
			if a.Name.Local == "id" && a.Name.Space != "" {
				ids = append(ids, a.Value)
			}
		}
	})
	if err != nil {
		return nil, err
	}
	rels, err := d.Rels(main)
	if err != nil {
		return nil, err
	}
	slides := []Slide{}
	for _, id := range ids {
		r, ok := rels[id]
		if !ok || r.Kind != "slide" {
			continue
		}
		s, err := d.slide(r.Target)
		if err != nil {
			return nil, err
		}
		slides = append(slides, s)
	}
	return slides, nil
}

func (d *deck) slide(name string) (Slide, error) {
	var s Slide
	shapes, hidden, err := d.shapes(name)
	if err != nil {
		return s, err
	}
	s.Hidden = hidden
	var text []string
	for _, sh := range shapes {
		switch sh.placeholder {
		case "title", "ctrTitle":
			if s.Title == "" {
				s.Title = strings.Join(strings.Fields(sh.text), " ")
				continue
			}
		case "sldNum", "dt":
			// Filled in when shown; their text is a placeholder.
			continue
		}
		text = append(text, sh.text)
	}
	s.Text = joinText(text)
	// Notes are optional: a slide without any has no notes part.
	rels, err := d.Rels(name)
	if err != nil {
		return s, nil
	}
	for _, r := range rels {
		if r.Kind != "notesSlide" {
			continue
		}
		shapes, _, err := d.shapes(r.Target)
		if err != nil {
			return s, err
		}
		var notes []string
		for _, sh := range shapes {
			// The notes page also shows the slide's picture, its number,
			// the date, and the header and footer of every page.
			switch sh.placeholder {
			case "sldImg", "sldNum", "dt", "hdr", "ftr":
				continue
			}
			notes = append(notes, sh.text)
		}
		s.Notes = joinText(notes)
	}
	return s, nil
}

func joinText(parts []string) string {
	var b strings.Builder
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			b.WriteString(p)
			b.WriteByte('\n')
		}
	}
	return b.String()
}

// shape is the text of a shape or a table on a slide, and the kind of
// placeholder it fills, if any.
type shape struct {
	placeholder string
	text        string
}

// shapes reads the text of a slide or a notes page, shape by shape, in the
// order they are drawn, and whether the slide is hidden.
func (d *deck) shapes(name string) ([]shape, bool, error) {
	var (
		shapes   []shape
		hidden   bool
		cur      *shape
		b        strings.Builder
		inT      bool
		inCell   bool
		fallback int
	)
	err := d.Each(name, func(tok xml.Token) {
		// Content in two forms gives a fallback for older programs, which
		// would repeat the text.
		if fallback > 0 {
			switch t := tok.(type) {
			case xml.StartElement:
				if t.Name.Local == "Fallback" {
					fallback++
				}
			case xml.EndElement:
				if t.Name.Local == "Fallback" {
					fallback--
				}
			}
			return
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "sld":
				hidden = ooxml.Attr(t, "show") == "0" || ooxml.Attr(t, "show") == "false"
			case "Fallback":
				fallback++
			case "sp", "graphicFrame":
				cur = &shape{}
				b.Reset()
			case "ph":
				if cur != nil {
					// A placeholder without a type is the body.
					cur.placeholder = ooxml.Attr(t, "type")
					if cur.placeholder == "" {
						cur.placeholder = "body"
					}
				}
			case "t":
				inT = true
			case "br":
				// A line break in a table's cell stays on the row's line.
				if inCell {
					b.WriteByte(' ')
				} else {
					b.WriteByte('\n')
				}
			case "tc":
				inCell = true
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "t":
				inT = false
			case "p":
				// Paragraphs in a table's cell share its line.
				if inCell {
					b.WriteByte(' ')
				} else {
					b.WriteByte('\n')
				}
			case "tc":
				inCell = false
				b.WriteByte('\t')
			case "tr":
				// Spaces between a cell's paragraphs, not a row's empty
				// last cells, are trimmed.
				row := b.String()
				i := strings.LastIndexByte(row, '\n') + 1
				cells := strings.Split(strings.TrimRight(row[i:], "\t"), "\t")
				for j, c := range cells {
					cells[j] = strings.TrimSpace(c)
				}
				b.Reset()
				b.WriteString(row[:i])
				b.WriteString(strings.Join(cells, "\t"))
				b.WriteByte('\n')
			case "sp", "graphicFrame":
				if cur != nil {
					cur.text = b.String()
					shapes = append(shapes, *cur)
					cur = nil
				}
			}
		case xml.CharData:
			if inT && cur != nil {
				b.Write(t)
				d.Text += len(t)
			}
		}
	})
	return shapes, hidden, err
}
