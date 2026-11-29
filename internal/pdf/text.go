package pdf

import (
	"errors"
	"math"
	"strings"
	"unicode"
)

// matrix is a PDF transformation matrix [a b c d e f].
type matrix [6]float64

var identity = matrix{1, 0, 0, 1, 0, 0}

// mul is m, then n.
func (m matrix) mul(n matrix) matrix {
	return matrix{
		m[0]*n[0] + m[1]*n[2], m[0]*n[1] + m[1]*n[3],
		m[2]*n[0] + m[3]*n[2], m[2]*n[1] + m[3]*n[3],
		m[4]*n[0] + m[5]*n[2] + n[4], m[4]*n[1] + m[5]*n[3] + n[5],
	}
}

func translate(x, y float64) matrix { return matrix{1, 0, 0, 1, x, y} }

// gstate is the part of the graphics state that places text.
type gstate struct {
	ctm                  matrix
	font                 *font
	size, cspace, wspace float64
	// scale is the horizontal scaling, 1 for 100%.
	scale, lead, rise float64
}

const (
	// maxForms bounds how deeply form XObjects draw each other.
	maxForms = 12
	// maxText bounds a document's text. A font may map one code to a long
	// text, and forms may draw the same text again and again.
	maxText = 32 << 20
)

type extractor struct {
	d        *doc
	fonts    map[int]*font
	forms    map[int][]byte
	fallback *font
	ops      int
	// codes is how many more codes fonts may map: maxCodes.
	codes int
	// written is how much text the document has given so far: maxText.
	written int

	// The page being read: its text so far, where the last text ended,
	// and what goes before the next.
	out          strings.Builder
	last         byte
	have         bool
	lastX, lastY float64
	lastSize     float64
	dirX, dirY   float64
	pending      string
}

func newExtractor(d *doc) *extractor {
	return &extractor{
		d: d, fonts: map[int]*font{}, forms: map[int][]byte{},
		fallback: &font{enc: &winAnsi, scale: 0.001, dw: 500},
		codes:    maxCodes,
	}
}

func (e *extractor) page(p page) (string, error) {
	e.out.Reset()
	e.have, e.pending, e.last = false, "", 0
	err := e.run(e.d.contents(p.dict), p.resources, gstate{ctm: identity, scale: 1}, 0)
	return clean(e.out.String()), err
}

func num(v any) float64 {
	n, _ := number(v)
	return n
}

func matrixOf(ops []any) (matrix, bool) {
	if len(ops) < 6 {
		return matrix{}, false
	}
	var m matrix
	for i := range m {
		m[i] = num(ops[len(ops)-6+i])
	}
	return m, true
}

// run reads a content stream and writes the text it shows.
func (e *extractor) run(content []byte, res dict, gs gstate, depth int) error {
	l := &lexer{b: content}
	var stack []gstate
	var ops []any
	tm, tlm := identity, identity
	arg := func(i int) any {
		if i >= 0 && i < len(ops) {
			return ops[i]
		}
		return nil
	}
	lastArg := func() any { return arg(len(ops) - 1) }
	newLine := func() {
		tlm = translate(0, -gs.lead).mul(tlm)
		tm = tlm
	}
	for {
		v, err := l.object(0)
		if err != nil {
			return nil // the end, or nested too deep
		}
		kw, ok := v.(keyword)
		if !ok {
			// Operands without an operator are junk; keep the stack small.
			if len(ops) >= 64 {
				ops = ops[:0]
			}
			ops = append(ops, v)
			continue
		}
		e.ops++
		if e.ops > maxOps || e.written > maxText {
			return ErrTooLarge
		}
		switch kw {
		case "q":
			if len(stack) < 256 {
				stack = append(stack, gs)
			}
		case "Q":
			if n := len(stack); n > 0 {
				gs, stack = stack[n-1], stack[:n-1]
			}
		case "cm":
			if m, ok := matrixOf(ops); ok {
				gs.ctm = m.mul(gs.ctm)
			}
		case "BT":
			tm, tlm = identity, identity
		case "Tf":
			if n, ok := arg(0).(name); ok {
				gs.font = e.loadFont(e.d.dict(res["Font"])[n])
			}
			gs.size = num(arg(1))
		case "Tc":
			gs.cspace = num(lastArg())
		case "Tw":
			gs.wspace = num(lastArg())
		case "Tz":
			gs.scale = num(lastArg()) / 100
		case "TL":
			gs.lead = num(lastArg())
		case "Ts":
			gs.rise = num(lastArg())
		case "Td", "TD":
			tx, ty := num(arg(0)), num(arg(1))
			if kw == "TD" {
				gs.lead = -ty
			}
			tlm = translate(tx, ty).mul(tlm)
			tm = tlm
		case "Tm":
			if m, ok := matrixOf(ops); ok {
				tlm, tm = m, m
			}
		case "T*":
			newLine()
		case "Tj":
			e.show(lastArg(), &tm, &gs)
		case "'":
			newLine()
			e.show(lastArg(), &tm, &gs)
		case "\"":
			gs.wspace, gs.cspace = num(arg(0)), num(arg(1))
			newLine()
			e.show(arg(2), &tm, &gs)
		case "TJ":
			a, _ := lastArg().(array)
			for _, x := range a {
				if s, ok := x.([]byte); ok {
					e.show(s, &tm, &gs)
				} else {
					tx := -num(x) / 1000 * gs.size * gs.scale
					tm = translate(tx, 0).mul(tm)
				}
			}
		case "Do":
			if n, ok := arg(0).(name); ok && depth < maxForms {
				if err := e.form(e.d.dict(res["XObject"])[n], res, gs, depth); err != nil {
					return err
				}
			}
		case "BI":
			for {
				v, err := l.object(0)
				if err != nil || v == keyword("ID") {
					break
				}
			}
			l.skipInlineImage()
		}
		ops = ops[:0]
	}
}

// form draws a form XObject, which may hold text, such as a letterhead.
func (e *extractor) form(v any, res dict, gs gstate, depth int) error {
	// A stream is always an indirect object.
	r, ok := v.(ref)
	if !ok {
		return nil
	}
	s, ok := e.d.resolve(r).(*stream)
	if !ok || s.dict["Subtype"] != name("Form") {
		return nil
	}
	content, cached := e.forms[r.num]
	if !cached {
		b, err := e.d.decode(s)
		if errors.Is(err, ErrTooLarge) {
			return err
		}
		content = b
		e.forms[r.num] = b
	}
	if m, ok := matrixOf(e.d.array(s.dict["Matrix"])); ok {
		gs.ctm = m.mul(gs.ctm)
	}
	if fr := e.d.dict(s.dict["Resources"]); fr != nil {
		res = fr
	}
	return e.run(content, res, gs, depth+1)
}

// show writes a string's text, and moves the text matrix past it.
func (e *extractor) show(v any, tm *matrix, gs *gstate) {
	s, ok := v.([]byte)
	if !ok {
		return
	}
	f := gs.font
	if f == nil {
		f = e.fallback
	}
	start := matrix{gs.size * gs.scale, 0, 0, gs.size, 0, gs.rise}.mul(*tm).mul(gs.ctm)
	size := math.Hypot(start[2], start[3])
	dx, dy := start[0], start[1]
	if n := math.Hypot(dx, dy); n > 0 {
		dx, dy = dx/n, dy/n
	} else {
		dx, dy = 1, 0
	}
	e.place(start[4], start[5], size, dx, dy)
	var text strings.Builder
	f.codes(s, func(code, n int) {
		text.WriteString(f.text(code))
		tx := f.width(code)*f.scale*gs.size + gs.cspace
		if n == 1 && code == ' ' {
			tx += gs.wspace
		}
		*tm = translate(tx*gs.scale, 0).mul(*tm)
	})
	e.write(text.String())
	end := matrix{gs.size * gs.scale, 0, 0, gs.size, 0, gs.rise}.mul(*tm).mul(gs.ctm)
	e.lastX, e.lastY, e.lastSize, e.dirX, e.dirY = end[4], end[5], size, dx, dy
	e.have = true
}

// place decides what goes between the last text and text starting at x, y:
// a new line when it is off the last one's line, a space when there is a
// gap on it.
func (e *extractor) place(x, y, size, dx, dy float64) {
	if !e.have {
		return
	}
	vx, vy := x-e.lastX, y-e.lastY
	along := vx*e.dirX + vy*e.dirY
	across := vy*e.dirX - vx*e.dirY
	sz := max(size, e.lastSize)
	if sz <= 0 {
		sz = 1
	}
	turned := math.Abs(dx-e.dirX)+math.Abs(dy-e.dirY) > 0.1
	switch {
	case turned || math.Abs(across) > 0.5*sz:
		e.pending = "\n"
	case e.pending == "\n":
	case along > 0.15*sz || along < -0.5*sz:
		e.pending = " "
	}
}

func (e *extractor) write(s string) {
	if s == "" {
		return
	}
	switch e.pending {
	case "\n":
		e.out.WriteByte('\n')
	case " ":
		if e.last != ' ' && e.last != '\n' && s[0] != ' ' {
			e.out.WriteByte(' ')
		}
	}
	e.pending = ""
	e.out.WriteString(s)
	e.written += len(s)
	e.last = s[len(s)-1]
}

var normalize = strings.NewReplacer(
	"\ufb00", "ff", "\ufb01", "fi", "\ufb02", "fl", "\ufb03", "ffi", "\ufb04", "ffl", "\ufb05", "st", "\ufb06", "st",
	"\u00a0", " ", "\u00ad", "-", "\u2028", "\n", "\u2029", "\n", "\r\n", "\n", "\r", "\n",
)

// clean tidies a page's text: ligatures as letters, no control or private
// characters, no trailing spaces, at most one empty line in a row.
func clean(s string) string {
	s = normalize.Replace(s)
	s = strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\t':
			return r
		case unicode.IsControl(r), r == unicode.ReplacementChar, r >= 0xE000 && r <= 0xF8FF, r == 0xFFFE, r == 0xFFFF:
			return -1
		}
		return r
	}, s)
	var b strings.Builder
	empty := 0
	for line := range strings.SplitSeq(s, "\n") {
		line = strings.TrimRight(line, " \t")
		if line == "" {
			empty++
			if empty > 1 || b.Len() == 0 {
				continue
			}
		} else {
			empty = 0
		}
		b.WriteString(line)
		b.WriteByte('\n')
	}
	return strings.TrimSpace(b.String())
}
