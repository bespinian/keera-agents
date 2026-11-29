package pdf

import (
	"strings"
	"unicode/utf16"
)

// font is what the extractor needs of a font: how its strings split into
// codes, the text of each code, and how far each advances.
type font struct {
	// space is how codes are cut from a string; nil is one byte each.
	space []codeRange
	// toUni is the ToUnicode map, by code.
	toUni map[int]string
	// enc is a simple font's text by code.
	enc *encoding
	// ucs2 is a composite font whose codes are UTF-16.
	ucs2 bool
	// cids maps a composite font's codes to the CIDs its widths are for.
	cids map[int]int
	// widths is in glyph units, by code for a simple font and by CID for
	// a composite one; dw is the width of any other.
	widths map[int]float64
	dw     float64
	// scale turns glyph units into text space: 1/1000, or a Type 3
	// font's matrix.
	scale float64
}

// codeRange is one of a CMap's code space ranges: codes of len(lo) bytes,
// each byte within the range's.
type codeRange struct{ lo, hi []byte }

// maxCodes bounds how many codes the CMaps and widths of one document may
// map, together: a short range in a small file can name millions, and every
// font may hold its own.
const maxCodes = 1 << 20

func (e *extractor) loadFont(v any) *font {
	r, isRef := v.(ref)
	if isRef {
		if f, ok := e.fonts[r.num]; ok {
			return f
		}
	}
	f := e.newFont(e.d.dict(v))
	if isRef {
		e.fonts[r.num] = f
	}
	return f
}

func (e *extractor) newFont(fd dict) *font {
	d := e.d
	if fd == nil {
		return e.fallback
	}
	f := &font{scale: 0.001, dw: 500}
	var space []codeRange
	if s, ok := d.resolve(fd["ToUnicode"]).(*stream); ok {
		if b, err := d.decode(s); err == nil {
			cm := parseCMap(b, &e.codes)
			f.toUni, space = cm.uni, cm.space
		}
	}
	// Only a composite font's codes may be longer than a byte.
	if fd["Subtype"] == name("Type0") {
		e.compositeFont(f, fd, space)
		return f
	}
	base := standard
	if fd["Subtype"] == name("TrueType") {
		base = winAnsi
	}
	switch enc := d.resolve(fd["Encoding"]).(type) {
	case name:
		if ne, ok := namedEncoding(enc); ok {
			base = ne
		}
	case dict:
		if be, ok := d.resolve(enc["BaseEncoding"]).(name); ok {
			if ne, ok := namedEncoding(be); ok {
				base = ne
			}
		}
		code := 0
		for _, x := range d.array(enc["Differences"]) {
			switch t := d.resolve(x).(type) {
			case int:
				code = t
			case name:
				if code >= 0 && code < 256 {
					base[code] = glyphText(string(t))
				}
				code++
			}
		}
	}
	f.enc = &base
	if fd["Subtype"] == name("Type3") {
		if m := d.array(fd["FontMatrix"]); len(m) > 0 {
			if s, ok := d.number(m[0]); ok && s != 0 {
				f.scale = s
			}
		}
	}
	first, _ := d.number(fd["FirstChar"])
	if ws := d.array(fd["Widths"]); len(ws) > 0 {
		f.widths = map[int]float64{}
		for i, w := range ws {
			if n, ok := d.number(w); ok {
				f.widths[int(first)+i] = n
			}
		}
		f.dw = 0
		if mw, ok := d.number(d.dict(fd["FontDescriptor"])["MissingWidth"]); ok {
			f.dw = mw
		}
	}
	return f
}

// compositeFont reads a Type0 font. space is the code ranges its ToUnicode
// map gives, for when its encoding gives none.
func (e *extractor) compositeFont(f *font, fd dict, space []codeRange) {
	d := e.d
	switch enc := d.resolve(fd["Encoding"]).(type) {
	case name:
		s := string(enc)
		f.ucs2 = strings.Contains(s, "UCS2") || strings.Contains(s, "UTF16")
		if strings.HasPrefix(s, "Identity") || f.ucs2 {
			space = nil
		}
	case *stream:
		if b, err := d.decode(enc); err == nil {
			cm := parseCMap(b, &e.codes)
			if len(cm.space) > 0 {
				space = cm.space
			}
			f.cids = cm.cids
		}
	}
	f.space = space
	if f.space == nil {
		f.space = []codeRange{{lo: []byte{0, 0}, hi: []byte{0xff, 0xff}}} // two bytes each
	}
	desc := d.array(fd["DescendantFonts"])
	if len(desc) == 0 {
		return
	}
	cf := d.dict(desc[0])
	f.dw = 1000
	if dw, ok := d.number(cf["DW"]); ok {
		f.dw = dw
	}
	w := d.array(cf["W"])
	f.widths = map[int]float64{}
	for i := 0; i < len(w); {
		first, ok := d.number(w[i])
		if !ok {
			break
		}
		if i+1 < len(w) {
			if list, ok := d.resolve(w[i+1]).(array); ok {
				for j, x := range list {
					if n, ok := d.number(x); ok {
						f.widths[int(first)+j] = n
					}
				}
				i += 2
				continue
			}
		}
		if i+2 >= len(w) {
			break
		}
		last, _ := d.number(w[i+1])
		n, _ := d.number(w[i+2])
		for c := int(first); c <= int(last) && e.codes > 0; c++ {
			f.widths[c] = n
			e.codes--
		}
		i += 3
	}
}

// codes splits a string into codes and their lengths in bytes.
func (f *font) codes(s []byte, fn func(code, n int)) {
	for i := 0; i < len(s); {
		n := f.codeLen(s[i:])
		fn(bytesInt(s[i:i+n]), n)
		i += n
	}
}

func (f *font) codeLen(s []byte) int {
	if f.space == nil {
		return 1
	}
	shortest := 0
	for _, r := range f.space {
		n := len(r.lo)
		if n == 0 || n > len(s) {
			continue
		}
		if shortest == 0 || n < shortest {
			shortest = n
		}
		match := true
		for i := range n {
			if s[i] < r.lo[i] || s[i] > r.hi[i] {
				match = false
				break
			}
		}
		if match {
			return n
		}
	}
	return max(1, min(shortest, len(s)))
}

func (f *font) text(code int) string {
	if s, ok := f.toUni[code]; ok {
		return s
	}
	switch {
	case f.enc != nil && code < 256:
		return f.enc[code]
	case f.ucs2:
		return string(rune(code))
	}
	return ""
}

// width is how far a code advances, in glyph units.
func (f *font) width(code int) float64 {
	if f.cids != nil {
		if cid, ok := f.cids[code]; ok {
			code = cid
		}
	}
	if w, ok := f.widths[code]; ok {
		return w
	}
	if f.widths == nil && code == ' ' {
		return 250
	}
	return f.dw
}

type cmap struct {
	space []codeRange
	uni   map[int]string
	cids  map[int]int
}

// parseCMap reads the parts of a CMap that matter here: code space ranges,
// the text of codes (bfchar, bfrange) and their CIDs (cidchar, cidrange).
// It maps at most left codes, and takes those it maps from left.
func parseCMap(b []byte, left *int) cmap {
	cm := cmap{uni: map[int]string{}}
	l := &lexer{b: b}
	var ops []any
	for {
		v, err := l.object(0)
		if err != nil {
			break
		}
		kw, ok := v.(keyword)
		if !ok {
			ops = append(ops, v)
			continue
		}
		switch kw {
		case "endcodespacerange":
			for i := 0; i+1 < len(ops); i += 2 {
				lo, ok1 := ops[i].([]byte)
				hi, ok2 := ops[i+1].([]byte)
				if ok1 && ok2 && len(lo) == len(hi) && len(lo) > 0 && len(lo) <= 4 {
					cm.space = append(cm.space, codeRange{lo, hi})
				}
			}
		case "endbfchar":
			for i := 0; i+1 < len(ops) && *left > 0; i += 2 {
				if src, ok := ops[i].([]byte); ok && len(src) <= 4 {
					cm.uni[bytesInt(src)] = dstText(ops[i+1])
					*left--
				}
			}
		case "endbfrange":
			for i := 0; i+2 < len(ops); i += 3 {
				lo, ok1 := ops[i].([]byte)
				hi, ok2 := ops[i+1].([]byte)
				if !ok1 || !ok2 || len(lo) > 4 || len(hi) > 4 {
					continue
				}
				a, z := bytesInt(lo), bytesInt(hi)
				switch dst := ops[i+2].(type) {
				case []byte:
					for c := a; c <= z && c-a < 1<<16 && *left > 0; c++ {
						cm.uni[c] = rangeText(dst, c-a)
						*left--
					}
				case array:
					for c := a; c <= z && c-a < len(dst) && *left > 0; c++ {
						cm.uni[c] = dstText(dst[c-a])
						*left--
					}
				}
			}
		case "endcidchar", "endcidrange":
			if cm.cids == nil {
				cm.cids = map[int]int{}
			}
			step := 2
			if kw == "endcidrange" {
				step = 3
			}
			for i := 0; i+step-1 < len(ops); i += step {
				lo, ok1 := ops[i].([]byte)
				hi := lo
				if step == 3 {
					hi, _ = ops[i+1].([]byte)
				}
				cid, ok2 := ops[i+step-1].(int)
				if !ok1 || !ok2 || len(lo) > 4 || len(hi) > 4 {
					continue
				}
				a, z := bytesInt(lo), bytesInt(hi)
				for c := a; c <= z && c-a < 1<<16 && *left > 0; c++ {
					cm.cids[c] = cid + c - a
					*left--
				}
			}
		}
		ops = ops[:0]
	}
	return cm
}

func bytesInt(b []byte) int {
	v := 0
	for _, c := range b {
		v = v<<8 | int(c)
	}
	return v
}

// dstText is a CMap destination: UTF-16BE, or a glyph name.
func dstText(v any) string {
	switch t := v.(type) {
	case []byte:
		return utf16Text(t)
	case name:
		return glyphText(string(t))
	}
	return ""
}

// rangeText is a bfrange's destination for the code off after its first:
// the destination with its last unit increased by off.
func rangeText(dst []byte, off int) string {
	if len(dst) < 2 {
		if len(dst) == 1 {
			return string(rune(int(dst[0]) + off))
		}
		return ""
	}
	units := toUnits(dst)
	units[len(units)-1] += uint16(off)
	return string(utf16.Decode(units))
}

func utf16Text(b []byte) string {
	if len(b) == 1 {
		return string(rune(b[0]))
	}
	return string(utf16.Decode(toUnits(b)))
}

func toUnits(b []byte) []uint16 {
	units := make([]uint16, 0, (len(b)+1)/2)
	for i := 0; i+1 < len(b); i += 2 {
		units = append(units, uint16(b[i])<<8|uint16(b[i+1]))
	}
	return units
}
