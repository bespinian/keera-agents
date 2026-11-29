// Package xlsx reads the cell values of an Excel workbook, sheet by sheet,
// so an agent can read one. It returns what cells hold, not their formulas,
// and writes dates as dates; other number formats are left out.
package xlsx

import (
	"encoding/xml"
	"errors"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/bespinian/keera-agents/internal/ooxml"
)

var (
	// ErrEncrypted is a workbook that cannot be opened without a password.
	ErrEncrypted = errors.New("the workbook is protected with a password")
	// ErrNotXLSX is a file that is not an Excel workbook, or too damaged
	// to read.
	ErrNotXLSX = errors.New("the file is not an Excel workbook, or is damaged")
	// ErrTooLarge is a workbook that unpacks to more than is read, as
	// package ooxml bounds it.
	ErrTooLarge = errors.New("the workbook unpacks to too much content")
)

// maxCol is Excel's last column, XFD.
const maxCol = 16384

// Sheet is one worksheet's values.
type Sheet struct {
	Name   string
	Hidden bool
	// Rows is how many rows hold a value. Cols is the number, from 1, of
	// the last column that holds one.
	Rows, Cols int
	// Text has a line for each row that holds a value: the row's number,
	// then its cells from column A, separated by tabs.
	Text string
}

// Column is the name of column n, from 1: A, B, ..., Z, AA.
func Column(n int) string {
	var b []byte
	for ; n > 0; n = (n - 1) / 26 {
		b = append(b, byte('A'+(n-1)%26))
	}
	slices.Reverse(b)
	return string(b)
}

// Sheets returns the worksheets of a workbook, in its order. Chart sheets
// have no cells and are left out.
func Sheets(data []byte) (sheets []Sheet, err error) {
	f, err := ooxml.Open(data)
	if errors.Is(err, ooxml.ErrEncrypted) {
		return nil, ErrEncrypted
	}
	if err != nil {
		return nil, ErrNotXLSX
	}
	b := &book{File: f}
	defer func() {
		switch {
		case f.TooLarge():
			sheets, err = nil, ErrTooLarge
		case err != nil:
			sheets, err = nil, ErrNotXLSX
		}
	}()
	return b.read()
}

type book struct {
	*ooxml.File
	strings  []string
	dates    []bool
	date1904 bool
}

type sheetRef struct {
	name, id string
	hidden   bool
}

func (b *book) read() ([]Sheet, error) {
	main := b.Main("xl/workbook.xml")
	refs, err := b.workbook(main)
	if err != nil {
		return nil, err
	}
	rels, err := b.Rels(main)
	if err != nil {
		return nil, err
	}
	for _, r := range rels {
		// Workbooks of only numbers have no strings; the styles are only
		// needed for dates.
		switch r.Kind {
		case "sharedStrings":
			if err := b.sharedStrings(r.Target); err != nil {
				return nil, err
			}
		case "styles":
			if err := b.styles(r.Target); err != nil {
				return nil, err
			}
		}
	}
	sheets := []Sheet{}
	for _, ref := range refs {
		r, ok := rels[ref.id]
		if !ok || r.Kind != "worksheet" {
			continue
		}
		s, err := b.sheet(r.Target)
		if err != nil {
			return nil, err
		}
		s.Name, s.Hidden = ref.name, ref.hidden
		sheets = append(sheets, s)
	}
	return sheets, nil
}

func (b *book) workbook(name string) ([]sheetRef, error) {
	var refs []sheetRef
	err := b.Each(name, func(tok xml.Token) {
		e, ok := tok.(xml.StartElement)
		if !ok {
			return
		}
		switch e.Name.Local {
		case "workbookPr":
			v := ooxml.Attr(e, "date1904")
			b.date1904 = v == "1" || v == "true"
		case "sheet":
			state := ooxml.Attr(e, "state")
			refs = append(refs, sheetRef{name: ooxml.Attr(e, "name"), id: ooxml.Attr(e, "id"), hidden: state == "hidden" || state == "veryHidden"})
		}
	})
	return refs, err
}

// richText collects the text of a string item, <si> or <is>, leaving out
// its phonetic guides.
type richText struct {
	b        strings.Builder
	inT      bool
	phonetic int
}

func (r *richText) token(tok xml.Token) {
	switch t := tok.(type) {
	case xml.StartElement:
		switch t.Name.Local {
		case "t":
			r.inT = true
		case "rPh":
			r.phonetic++
		}
	case xml.EndElement:
		switch t.Name.Local {
		case "t":
			r.inT = false
		case "rPh":
			r.phonetic--
		}
	case xml.CharData:
		if r.inT && r.phonetic == 0 {
			r.b.Write(t)
		}
	}
}

func (b *book) sharedStrings(name string) error {
	var item *richText
	return b.Each(name, func(tok xml.Token) {
		switch t := tok.(type) {
		case xml.StartElement:
			if t.Name.Local == "si" {
				item = &richText{}
				return
			}
		case xml.EndElement:
			if t.Name.Local == "si" && item != nil {
				b.strings = append(b.strings, item.b.String())
				item = nil
				return
			}
		}
		if item != nil {
			item.token(tok)
		}
	})
}

// styles notes which cell formats show a date.
func (b *book) styles(name string) error {
	custom := map[int]string{}
	inXfs := false
	return b.Each(name, func(tok xml.Token) {
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "numFmt":
				if id, err := strconv.Atoi(ooxml.Attr(t, "numFmtId")); err == nil {
					custom[id] = ooxml.Attr(t, "formatCode")
				}
			case "cellXfs":
				inXfs = true
			case "xf":
				if inXfs {
					id, _ := strconv.Atoi(ooxml.Attr(t, "numFmtId"))
					b.dates = append(b.dates, isDate(id, custom))
				}
			}
		case xml.EndElement:
			if t.Name.Local == "cellXfs" {
				inXfs = false
			}
		}
	})
}

// isDate reports whether number format id shows a date or a time of day.
// Formats of elapsed time, such as [h]:mm, are left as numbers.
func isDate(id int, custom map[int]string) bool {
	if code, ok := custom[id]; ok {
		return dateFormat(code)
	}
	return id >= 14 && id <= 22 || id == 45 || id == 47 || id >= 27 && id <= 36 || id >= 50 && id <= 58
}

// dateFormat reports whether a format code shows a date or a time of day,
// by the parts of its first section that are not shown as written.
func dateFormat(code string) bool {
	quoted := false
	for i := 0; i < len(code); i++ {
		c := code[i]
		switch {
		case quoted:
			quoted = c != '"'
		case c == '"':
			quoted = true
		case c == '\\' || c == '_' || c == '*':
			i++
		case c == '[':
			end := strings.IndexByte(code[i:], ']')
			if end < 0 {
				return false
			}
			if tag := strings.ToLower(code[i+1 : i+end]); tag != "" && strings.Trim(tag, "hms") == "" {
				return false
			}
			i += end
		case c == ';':
			return false
		case strings.IndexByte("dmyhsDMYHS", c) >= 0:
			return true
		}
	}
	return false
}

// dateText writes serial number v as Excel shows a date: days since its
// epoch, and the time of day as the fraction.
func dateText(v float64, date1904 bool) (string, bool) {
	if v < 0 || v >= 2958466 { // past 9999-12-31
		return "", false
	}
	days := math.Floor(v)
	secs := int(math.Round((v - days) * 86400))
	if secs == 86400 {
		days, secs = days+1, 0
	}
	t := time.Date(1899, 12, 30, 0, 0, 0, 0, time.UTC)
	switch {
	case date1904:
		t = time.Date(1904, 1, 1, 0, 0, 0, 0, time.UTC)
	case days < 60:
		// Excel counts a 29 February 1900, which never was.
		t = t.AddDate(0, 0, 1)
	}
	t = t.AddDate(0, 0, int(days)).Add(time.Duration(secs) * time.Second)
	clock := "15:04"
	if secs%60 != 0 {
		clock = "15:04:05"
	}
	switch {
	case v < 1:
		return t.Format(clock), true
	case secs == 0:
		return t.Format("2006-01-02"), true
	}
	return t.Format("2006-01-02 " + clock), true
}

type cell struct {
	col int
	val string
}

// colOf is the column of a cell reference such as B7, or 0 if it has none.
func colOf(ref string) int {
	n := 0
	for i := 0; i < len(ref); i++ {
		c := ref[i] | 0x20
		if c < 'a' || c > 'z' {
			break
		}
		n = n*26 + int(c-'a'+1)
		if n > maxCol {
			return 0
		}
	}
	return n
}

// oneLine keeps a value on its row.
var oneLine = strings.NewReplacer("\r\n", " ", "\n", " ", "\r", " ", "\t", " ")

func (b *book) value(typ, raw, inline string, style int) string {
	switch typ {
	case "s":
		if i, err := strconv.Atoi(strings.TrimSpace(raw)); err == nil && i >= 0 && i < len(b.strings) {
			return b.strings[i]
		}
		return ""
	case "inlineStr":
		return inline
	case "b":
		if strings.TrimSpace(raw) == "1" {
			return "TRUE"
		}
		return "FALSE"
	case "str", "e", "d":
		return raw
	}
	v, err := strconv.ParseFloat(strings.TrimSpace(raw), 64)
	if err != nil {
		return raw
	}
	if style >= 0 && style < len(b.dates) && b.dates[style] {
		if s, ok := dateText(v, b.date1904); ok {
			return s
		}
	}
	return strconv.FormatFloat(v, 'g', 15, 64)
}

func (b *book) sheet(name string) (Sheet, error) {
	var (
		s           Sheet
		text        strings.Builder
		inData, inV bool
		row, next   int
		cells       []cell
		col, style  int
		typ         string
		raw         strings.Builder
		inline      *richText
	)
	err := b.Each(name, func(tok xml.Token) {
		if inline != nil {
			inline.token(tok)
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "sheetData":
				inData = true
			case "row":
				if !inData {
					return
				}
				n, err := strconv.Atoi(ooxml.Attr(t, "r"))
				if err != nil || n < 1 {
					n = row + 1
				}
				row, next, cells = n, 1, cells[:0]
			case "c":
				if !inData {
					return
				}
				col = colOf(ooxml.Attr(t, "r"))
				if col == 0 {
					col = next
				}
				typ = ooxml.Attr(t, "t")
				style, _ = strconv.Atoi(ooxml.Attr(t, "s"))
				raw.Reset()
				inline = nil
			case "v":
				inV = inData
			case "is":
				if inData {
					inline = &richText{}
				}
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "sheetData":
				inData = false
			case "v":
				inV = false
			case "c":
				if !inData {
					return
				}
				in := ""
				if inline != nil {
					in = inline.b.String()
				}
				if v := oneLine.Replace(b.value(typ, raw.String(), in, style)); v != "" && col <= maxCol {
					cells = append(cells, cell{col, v})
				}
				next, inline = col+1, nil
			case "row":
				if !inData || len(cells) == 0 {
					return
				}
				n := text.Len()
				writeRow(&text, row, cells)
				b.Text += text.Len() - n
				s.Rows++
				s.Cols = max(s.Cols, cells[len(cells)-1].col)
			}
		case xml.CharData:
			if inV {
				raw.Write(t)
			}
		}
	})
	s.Text = text.String()
	return s, err
}

// writeRow writes a row's line, its cells in the columns they are in.
func writeRow(w *strings.Builder, row int, cells []cell) {
	// Cells come in order; a file that has them otherwise still reads.
	slices.SortStableFunc(cells, func(a, b cell) int { return a.col - b.col })
	w.WriteString(strconv.Itoa(row))
	at := 0
	for i, c := range cells {
		if i+1 < len(cells) && cells[i+1].col == c.col {
			continue
		}
		w.WriteString(strings.Repeat("\t", c.col-at))
		w.WriteString(c.val)
		at = c.col
	}
	w.WriteByte('\n')
}
