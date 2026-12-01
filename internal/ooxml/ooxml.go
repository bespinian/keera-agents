// Package ooxml reads the parts of an Office Open XML file, such as an Excel
// workbook, a PowerPoint presentation or a Word document: a zip of XML parts
// that name each other through relationships. It bounds what a file may unzip to, and how
// much text is read from it.
package ooxml

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"errors"
	"io"
	"path"
	"strings"
)

var (
	// ErrEncrypted is a file that cannot be opened without a password.
	ErrEncrypted = errors.New("the file is protected with a password")
	// ErrNotOOXML is a file that is not a zip, or lacks a part it names.
	ErrNotOOXML = errors.New("the file is not an Office Open XML file, or is damaged")
	// ErrTooLarge is a file that unpacks to more than MaxUnzipped, or more
	// than MaxText of text.
	ErrTooLarge = errors.New("the file unpacks to too much content")
)

const (
	// MaxUnzipped bounds what one file's parts unzip to, so a small crafted
	// file cannot unpack to gigabytes. Only the parts read count, not
	// pictures.
	MaxUnzipped = 256 << 20
	// MaxText bounds the text read from one file.
	MaxText = 32 << 20
)

// encryptedPackage is "EncryptedPackage" in UTF-16LE, the name of the
// stream in which a file with a password holds its encrypted zip.
const encryptedPackage = "E\x00n\x00c\x00r\x00y\x00p\x00t\x00e\x00d\x00" +
	"P\x00a\x00c\x00k\x00a\x00g\x00e\x00"

// File is an opened file. Readers add the text they keep to Text, and Each
// stops once it passes MaxText.
type File struct {
	Text  int
	files map[string]*zip.File
	// left is how much more may be unzipped.
	left int64
}

// Rel is a relationship between parts: its kind, the last segment of its
// type such as "worksheet", and the path in the zip of the part it names.
type Rel struct{ Kind, Target string }

// Read opens data and reads it with read. Its errors are ErrEncrypted,
// ErrNotOOXML and ErrTooLarge, whatever read returned.
func Read[T any](data []byte, read func(*File) (T, error)) (T, error) {
	var zero T
	f, err := open(data)
	if err != nil {
		return zero, err
	}
	v, err := read(f)
	if err := f.err(err); err != nil {
		return zero, err
	}
	return v, nil
}

// open reads data's list of parts.
func open(data []byte) (*File, error) {
	if bytes.HasPrefix(data, []byte("\xd0\xcf\x11\xe0\xa1\xb1\x1a\xe1")) {
		// A file with a password is an OLE file holding the encrypted zip.
		// Other OLE files are of the old formats, such as .xls.
		if bytes.Contains(data, []byte(encryptedPackage)) {
			return nil, ErrEncrypted
		}
		return nil, ErrNotOOXML
	}
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, ErrNotOOXML
	}
	f := &File{files: map[string]*zip.File{}, left: MaxUnzipped}
	for _, z := range zr.File {
		f.files[z.Name] = z
	}
	return f, nil
}

// tooLarge says whether reading stopped at a limit.
func (f *File) tooLarge() bool { return f.left <= 0 || f.Text > MaxText }

// err is the error to return for one that ended a read: ErrTooLarge once a
// limit is passed, as the error may then be any, else ErrNotOOXML.
func (f *File) err(err error) error {
	switch {
	case f.tooLarge():
		return ErrTooLarge
	case err != nil:
		return ErrNotOOXML
	}
	return nil
}

// Main is the path of the file's main part, or fallback if it names none.
func (f *File) Main(fallback string) string {
	rels, err := f.Rels("")
	if err != nil {
		return fallback
	}
	for _, r := range rels {
		if r.Kind == "officeDocument" {
			return r.Target
		}
	}
	return fallback
}

// Each calls fn for every token of a part. It leaves out the fallbacks of
// content given in two forms, mc:Fallback, which would repeat its text.
func (f *File) Each(name string, fn func(xml.Token)) error {
	z, ok := f.files[name]
	if !ok {
		return ErrNotOOXML
	}
	rc, err := z.Open()
	if err != nil {
		return err
	}
	defer func() { _ = rc.Close() }()
	dec := xml.NewDecoder(&counted{r: rc, left: &f.left})
	fallback := 0
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if t.Name.Local == "Fallback" {
				fallback++
			}
		case xml.EndElement:
			if t.Name.Local == "Fallback" {
				fallback--
				continue
			}
		}
		if fallback > 0 {
			continue
		}
		fn(tok)
		if f.Text > MaxText {
			return ErrTooLarge
		}
	}
}

// Rels reads the relationships of a part, or of the file for "", by id.
func (f *File) Rels(part string) (map[string]Rel, error) {
	dir, file := path.Split(part)
	name := dir + "_rels/" + file + ".rels"
	rels := map[string]Rel{}
	err := f.Each(name, func(tok xml.Token) {
		e, ok := tok.(xml.StartElement)
		if !ok || e.Name.Local != "Relationship" || Attr(e, "TargetMode") == "External" {
			return
		}
		t := Attr(e, "Target")
		if strings.HasPrefix(t, "/") {
			t = t[1:]
		} else {
			t = path.Join(dir, t)
		}
		kind := Attr(e, "Type")
		rels[Attr(e, "Id")] = Rel{Kind: kind[strings.LastIndexByte(kind, '/')+1:], Target: t}
	})
	return rels, err
}

// Attr is the value of e's attribute name, in any namespace.
func Attr(e xml.StartElement, name string) string {
	for _, a := range e.Attr {
		if a.Name.Local == name {
			return a.Value
		}
	}
	return ""
}

// counted stops a read once the file has unzipped all it may.
type counted struct {
	r    io.Reader
	left *int64
}

func (c *counted) Read(p []byte) (int, error) {
	if *c.left <= 0 {
		return 0, ErrTooLarge
	}
	if int64(len(p)) > *c.left {
		p = p[:*c.left]
	}
	n, err := c.r.Read(p)
	*c.left -= int64(n)
	return n, err
}
