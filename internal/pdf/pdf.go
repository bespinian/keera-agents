// Package pdf extracts the text of a PDF, page by page, so an agent can
// read one. It reads what PDFs that hold text are made of: cross-reference
// tables and streams, object streams, the usual compression, fonts'
// encodings and ToUnicode maps, and encryption that needs no password to
// open. It draws nothing: a scanned page has no text to return.
package pdf

import (
	"bytes"
	"errors"
	"fmt"
	"regexp"
	"strconv"
)

var (
	// ErrEncrypted is a PDF that cannot be opened without a password.
	ErrEncrypted = errors.New("the PDF is protected with a password")
	// ErrNotPDF is a file that is not a PDF, or too damaged to read.
	ErrNotPDF = errors.New("the file is not a PDF, or is damaged")
	// ErrTooLarge is a PDF whose content unpacks to more than the
	// extractor reads: maxDecoded.
	ErrTooLarge = errors.New("the PDF unpacks to too much content")
)

const (
	// maxDecoded bounds what one document's streams decompress to, so a
	// small crafted file cannot unpack to gigabytes.
	maxDecoded = 128 << 20
	// maxPages and maxOps bound the work one document can ask for.
	maxPages = 20000
	maxOps   = 20_000_000
)

// catchPanics is off while fuzzing, so a bug shows.
var catchPanics = true

// Pages returns the text of each page, in order. A page without text, such
// as a scanned one, is an empty string.
func Pages(data []byte) (pages []string, err error) {
	// The parser reads untrusted bytes; a bug in it must not take the
	// caller down.
	defer func() {
		if !catchPanics {
			return
		}
		if r := recover(); r != nil {
			pages, err = nil, fmt.Errorf("%w: %v", ErrNotPDF, r)
		}
	}()
	d, err := open(data)
	if err != nil {
		return nil, err
	}
	list, err := d.pageList()
	if err != nil {
		return nil, err
	}
	e := newExtractor(d)
	for _, p := range list {
		text, err := e.page(p)
		if err != nil {
			return nil, err
		}
		pages = append(pages, text)
	}
	return pages, nil
}

// entry is where an object is: at an offset in the file, or in an object
// stream.
type entry struct {
	off      int
	stm, idx int
	inStream bool
}

type doc struct {
	data    []byte
	objs    map[int]entry
	cache   map[int]any
	busy    map[int]bool
	objstms map[int]*objStream
	trailer dict
	crypt   *crypt
	// left is what streams may still decompress to.
	left int
}

type objStream struct {
	data []byte
	offs map[int]int
	nums []int
}

func open(data []byte) (*doc, error) {
	head := data[:min(len(data), 1024)]
	if !bytes.Contains(head, []byte("%PDF-")) {
		return nil, ErrNotPDF
	}
	d := &doc{
		data: data, objs: map[int]entry{}, cache: map[int]any{}, busy: map[int]bool{},
		objstms: map[int]*objStream{}, left: maxDecoded,
	}
	// Scanning for "n g obj" finds the objects of a file whose
	// cross-reference table is wrong, as many are; the table, where it is
	// right, then says which copy of an object counts.
	d.scan()
	xrefOK := d.readXref()
	if d.trailer == nil {
		d.findTrailer()
	}
	if enc, ok := d.trailer["Encrypt"]; ok {
		c, err := newCrypt(d, d.dict(enc), d.trailer)
		if err != nil {
			return nil, err
		}
		d.crypt = c
	}
	if !xrefOK || d.catalog() == nil {
		d.scanObjStreams()
	}
	if d.catalog() == nil {
		d.findCatalog()
	}
	if d.catalog() == nil {
		return nil, ErrNotPDF
	}
	return d, nil
}

var objHeader = regexp.MustCompile(`(\d{1,10})[ \t\r\n\f\x00]+(\d{1,5})[ \t\r\n\f\x00]+obj\b`)

func (d *doc) scan() {
	for _, m := range objHeader.FindAllSubmatchIndex(d.data, -1) {
		if m[0] > 0 && isRegular(d.data[m[0]-1]) {
			continue
		}
		num, _ := strconv.Atoi(string(d.data[m[2]:m[3]]))
		// A later copy is a later edit of the object.
		d.objs[num] = entry{off: m[0]}
	}
}

// scanObjStreams adds the objects of every object stream found, for files
// whose cross-reference stream could not be read.
func (d *doc) scanObjStreams() {
	nums := make([]int, 0, len(d.objs))
	for n, e := range d.objs {
		if !e.inStream {
			nums = append(nums, n)
		}
	}
	for _, n := range nums {
		s, ok := d.get(n).(*stream)
		if !ok || s.dict["Type"] != name("ObjStm") {
			continue
		}
		os := d.objStream(n)
		if os == nil {
			continue
		}
		for i, num := range os.nums {
			if _, ok := d.objs[num]; !ok {
				d.objs[num] = entry{stm: n, idx: i, inStream: true}
			}
		}
	}
}

// readXref reads the cross-reference sections from the last one back. It
// reports whether they could be read.
func (d *doc) readXref() bool {
	i := bytes.LastIndex(d.data, []byte("startxref"))
	if i < 0 {
		return false
	}
	l := &lexer{b: d.data, pos: i + len("startxref")}
	tok, err := l.token()
	off, ok := tok.(int)
	if err != nil || !ok {
		return false
	}
	found := map[int]entry{}
	seen := map[int]bool{}
	read := false
	for off > 0 && off < len(d.data) && !seen[off] && len(seen) < 1000 {
		seen[off] = true
		trailer, ok := d.xrefSection(off, found)
		if !ok {
			break
		}
		read = true
		if x, ok := trailer["XRefStm"].(int); ok && !seen[x] {
			seen[x] = true
			d.xrefSection(x, found)
		}
		for k, v := range trailer {
			if d.trailer == nil {
				d.trailer = dict{}
			}
			if _, ok := d.trailer[k]; !ok {
				d.trailer[k] = v
			}
		}
		off, _ = trailer["Prev"].(int)
	}
	for num, e := range found {
		if !e.inStream {
			if _, n, _, ok := d.header(e.off); !ok || n != num {
				continue
			}
		}
		d.objs[num] = e
	}
	return read
}

// header reads the "n g obj" an object starts with at off, and returns the
// lexer after it.
func (d *doc) header(off int) (l *lexer, num, gen int, ok bool) {
	if off < 0 || off >= len(d.data) {
		return nil, 0, 0, false
	}
	l = &lexer{b: d.data, pos: off, refs: true}
	n, _ := l.token()
	g, _ := l.token()
	kw, _ := l.token()
	num, isNum := n.(int)
	gen, isGen := g.(int)
	return l, num, gen, isNum && isGen && kw == keyword("obj")
}

// xrefSection reads one table or stream at off into found, keeping what is
// already there: sections are read newest first.
func (d *doc) xrefSection(off int, found map[int]entry) (dict, bool) {
	l := &lexer{b: d.data, pos: off, refs: true}
	tok, err := l.token()
	if err != nil {
		return nil, false
	}
	if tok == keyword("xref") {
		return d.xrefTable(l, found)
	}
	s, ok := d.parseAt(off, -1).(*stream)
	if !ok || s.dict["Type"] != name("XRef") {
		return nil, false
	}
	data, err := d.decode(s)
	if err != nil {
		return nil, false
	}
	w := intArray(s.dict["W"])
	if len(w) < 3 || w[0] < 0 || w[1] < 0 || w[2] < 0 || w[0]+w[1]+w[2] == 0 || w[0] > 8 || w[1] > 8 || w[2] > 8 {
		return nil, false
	}
	index := intArray(s.dict["Index"])
	if len(index) == 0 {
		size, _ := s.dict["Size"].(int)
		index = []int{0, size}
	}
	row := w[0] + w[1] + w[2]
	field := func(b []byte, width, def int) int {
		if width == 0 {
			return def
		}
		return bytesInt(b[:width])
	}
	pos := 0
	for i := 0; i+1 < len(index); i += 2 {
		start, count := index[i], index[i+1]
		for j := 0; j < count && pos+row <= len(data); j++ {
			b := data[pos : pos+row]
			pos += row
			typ := field(b, w[0], 1)
			f2 := field(b[w[0]:], w[1], 0)
			f3 := field(b[w[0]+w[1]:], w[2], 0)
			num := start + j
			if _, ok := found[num]; ok {
				continue
			}
			switch typ {
			case 0:
				found[num] = entry{off: -1}
			case 1:
				found[num] = entry{off: f2}
			case 2:
				found[num] = entry{stm: f2, idx: f3, inStream: true}
			}
		}
	}
	return s.dict, true
}

func (d *doc) xrefTable(l *lexer, found map[int]entry) (dict, bool) {
	for {
		tok, err := l.token()
		if err != nil {
			return nil, false
		}
		if tok == keyword("trailer") {
			t, err := l.object(0)
			td, ok := t.(dict)
			return td, err == nil && ok
		}
		start, ok1 := tok.(int)
		c, _ := l.token()
		count, ok2 := c.(int)
		if !ok1 || !ok2 || count < 0 {
			return nil, false
		}
		for j := range count {
			o, _ := l.token()
			_, _ = l.token()
			kind, _ := l.token()
			off, ok := o.(int)
			if !ok {
				return nil, false
			}
			num := start + j
			if _, ok := found[num]; ok {
				continue
			}
			if kind == keyword("n") {
				found[num] = entry{off: off}
			} else {
				found[num] = entry{off: -1}
			}
		}
	}
}

// findTrailer reads the last trailer dictionary in the file.
func (d *doc) findTrailer() {
	if i := bytes.LastIndex(d.data, []byte("trailer")); i >= 0 {
		l := &lexer{b: d.data, pos: i + len("trailer"), refs: true}
		if t, err := l.object(0); err == nil {
			if td, ok := t.(dict); ok {
				d.trailer = td
				return
			}
		}
	}
	// A file with cross-reference streams keeps its trailer in the last of
	// them. It names the encryption, without which nothing else is read.
	last := -1
	for num, e := range d.objs {
		if e.inStream || e.off <= last {
			continue
		}
		if s, ok := d.get(num).(*stream); ok && s.dict["Type"] == name("XRef") {
			last, d.trailer = e.off, s.dict
		}
	}
}

func (d *doc) catalog() dict {
	c := d.dict(d.trailer["Root"])
	if _, ok := c["Pages"]; !ok {
		return nil
	}
	return c
}

// findCatalog looks through every object for the catalog, for a file whose
// trailer is lost.
func (d *doc) findCatalog() {
	for num := range d.objs {
		if c, ok := d.get(num).(dict); ok && c["Type"] == name("Catalog") {
			if _, ok := c["Pages"]; ok {
				if d.trailer == nil {
					d.trailer = dict{}
				}
				d.trailer["Root"] = ref{num: num}
				return
			}
		}
	}
}

// get returns object num, read once and kept.
func (d *doc) get(num int) any {
	if v, ok := d.cache[num]; ok {
		return v
	}
	e, ok := d.objs[num]
	if !ok || d.busy[num] {
		return nil
	}
	d.busy[num] = true
	defer delete(d.busy, num)
	var v any
	if e.inStream {
		v = d.fromObjStream(e.stm, e.idx, num)
	} else if e.off >= 0 {
		v = d.parseAt(e.off, num)
	}
	d.cache[num] = v
	return v
}

// resolve follows a reference.
func (d *doc) resolve(v any) any {
	for range 8 {
		r, ok := v.(ref)
		if !ok {
			return v
		}
		v = d.get(r.num)
	}
	return nil
}

func (d *doc) dict(v any) dict {
	switch t := d.resolve(v).(type) {
	case dict:
		return t
	case *stream:
		return t.dict
	}
	return nil
}

func (d *doc) array(v any) array {
	a, _ := d.resolve(v).(array)
	return a
}

func (d *doc) number(v any) (float64, bool) { return number(d.resolve(v)) }

func number(v any) (float64, bool) {
	switch t := v.(type) {
	case int:
		return float64(t), true
	case float64:
		return t, true
	}
	return 0, false
}

func intArray(v any) []int {
	a, _ := v.(array)
	out := make([]int, 0, len(a))
	for _, x := range a {
		i, ok := x.(int)
		if !ok {
			return nil
		}
		out = append(out, i)
	}
	return out
}

// parseAt reads the object at off; num, when not -1, is the number it
// must have.
func (d *doc) parseAt(off, num int) any {
	l, got, gen, ok := d.header(off)
	if !ok || (num >= 0 && got != num) {
		return nil
	}
	v, err := l.object(0)
	if err != nil {
		return nil
	}
	sd, ok := v.(dict)
	if !ok {
		return v
	}
	save := l.pos
	if tok, _ := l.token(); tok != keyword("stream") {
		l.pos = save
		return v
	}
	start := l.pos
	if start < len(d.data) && d.data[start] == '\r' {
		start++
	}
	if start < len(d.data) && d.data[start] == '\n' {
		start++
	}
	s := &stream{dict: sd, num: got, gen: gen}
	if length, ok := d.resolve(sd["Length"]).(int); ok && length >= 0 && start+length <= len(d.data) && endsStream(d.data[start+length:]) {
		s.raw = d.data[start : start+length]
		return s
	}
	// The length is missing or wrong: the data ends where endstream is.
	end := bytes.Index(d.data[start:], []byte("endstream"))
	if end < 0 {
		end = len(d.data) - start
	}
	raw := d.data[start : start+end]
	raw = bytes.TrimSuffix(raw, []byte("\n"))
	raw = bytes.TrimSuffix(raw, []byte("\r"))
	s.raw = raw
	return s
}

func endsStream(b []byte) bool {
	i := 0
	for i < len(b) && isSpace(b[i]) {
		i++
	}
	return bytes.HasPrefix(b[i:], []byte("endstream"))
}

func (d *doc) objStream(num int) *objStream {
	if os, ok := d.objstms[num]; ok {
		return os
	}
	d.objstms[num] = nil
	s, ok := d.get(num).(*stream)
	if !ok {
		return nil
	}
	data, err := d.decode(s)
	if err != nil {
		return nil
	}
	n, _ := s.dict["N"].(int)
	first, _ := s.dict["First"].(int)
	if n <= 0 || first < 0 || first > len(data) {
		return nil
	}
	os := &objStream{data: data, offs: map[int]int{}}
	l := &lexer{b: data[:first]}
	for range n {
		a, _ := l.token()
		b, _ := l.token()
		on, ok1 := a.(int)
		oo, ok2 := b.(int)
		if !ok1 || !ok2 {
			break
		}
		os.offs[on] = first + oo
		os.nums = append(os.nums, on)
	}
	d.objstms[num] = os
	return os
}

func (d *doc) fromObjStream(stm, idx, num int) any {
	os := d.objStream(stm)
	if os == nil {
		return nil
	}
	off, ok := os.offs[num]
	if !ok && idx < len(os.nums) {
		off, ok = os.offs[os.nums[idx]]
	}
	if !ok || off >= len(os.data) {
		return nil
	}
	l := &lexer{b: os.data, pos: off, refs: true}
	v, err := l.object(0)
	if err != nil {
		return nil
	}
	return v
}

// page is a page with the resources it inherits.
type page struct {
	dict      dict
	resources dict
}

func (d *doc) pageList() ([]page, error) {
	var out []page
	seen := map[int]bool{}
	var walk func(node any, res dict, depth int)
	walk = func(node any, res dict, depth int) {
		if depth > maxDepth || len(out) >= maxPages {
			return
		}
		if r, ok := node.(ref); ok {
			if seen[r.num] {
				return
			}
			seen[r.num] = true
		}
		n := d.dict(node)
		if n == nil {
			return
		}
		if r := d.dict(n["Resources"]); r != nil {
			res = r
		}
		if kids, ok := d.resolve(n["Kids"]).(array); ok && n["Type"] != name("Page") {
			for _, k := range kids {
				walk(k, res, depth+1)
			}
			return
		}
		out = append(out, page{dict: n, resources: res})
	}
	walk(d.catalog()["Pages"], nil, 0)
	if len(out) == 0 {
		return nil, ErrNotPDF
	}
	return out, nil
}

// contents returns a page's content streams, decoded and joined.
func (d *doc) contents(p dict) []byte {
	var parts [][]byte
	add := func(v any) {
		if s, ok := d.resolve(v).(*stream); ok {
			if b, err := d.decode(s); err == nil {
				parts = append(parts, b)
			}
		}
	}
	switch c := d.resolve(p["Contents"]).(type) {
	case *stream:
		add(c)
	case array:
		for _, v := range c {
			add(v)
		}
	}
	return bytes.Join(parts, []byte("\n"))
}
