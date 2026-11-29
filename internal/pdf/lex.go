package pdf

import (
	"bytes"
	"errors"
	"io"
	"strconv"
)

// The objects of a PDF, as the parser returns them. A string is []byte, a
// number int or float64, true and false bool, and null nil.
type (
	name    string
	keyword string
	dict    map[name]any
	array   []any
	ref     struct{ num int }
	stream  struct {
		dict     dict
		raw      []byte
		num, gen int
	}
)

var errDeep = errors.New("pdf: objects nested too deeply")

// maxDepth bounds how deeply arrays and dictionaries nest, so a crafted
// file cannot exhaust the stack.
const maxDepth = 64

func isSpace(c byte) bool {
	return c == 0 || c == '\t' || c == '\n' || c == '\f' || c == '\r' || c == ' '
}

func isDelim(c byte) bool {
	switch c {
	case '(', ')', '<', '>', '[', ']', '{', '}', '/', '%':
		return true
	}
	return false
}

func isRegular(c byte) bool { return !isSpace(c) && !isDelim(c) }

// lexer reads the tokens and objects of a file or a content stream.
type lexer struct {
	b   []byte
	pos int
	// refs reads "1 0 R" as a reference. Content streams have none.
	refs bool
}

func (l *lexer) skip() {
	for l.pos < len(l.b) {
		c := l.b[l.pos]
		switch {
		case isSpace(c):
			l.pos++
		case c == '%':
			for l.pos < len(l.b) && l.b[l.pos] != '\n' && l.b[l.pos] != '\r' {
				l.pos++
			}
		default:
			return
		}
	}
}

// token reads one token: a number, a string, a name, or a keyword, which
// includes the delimiters << >> [ ] { }.
func (l *lexer) token() (any, error) {
	l.skip()
	if l.pos >= len(l.b) {
		return nil, io.EOF
	}
	c := l.b[l.pos]
	switch {
	case c == '(':
		return l.literal(), nil
	case c == '<' && l.pos+1 < len(l.b) && l.b[l.pos+1] == '<':
		l.pos += 2
		return keyword("<<"), nil
	case c == '>' && l.pos+1 < len(l.b) && l.b[l.pos+1] == '>':
		l.pos += 2
		return keyword(">>"), nil
	case c == '<':
		return l.hex(), nil
	case c == '/':
		return l.name(), nil
	case isDelim(c):
		l.pos++
		return keyword([]byte{c}), nil
	case c >= '0' && c <= '9' || c == '+' || c == '-' || c == '.':
		return l.number(), nil
	}
	start := l.pos
	for l.pos < len(l.b) && isRegular(l.b[l.pos]) {
		l.pos++
	}
	return keyword(l.b[start:l.pos]), nil
}

func (l *lexer) number() any {
	start := l.pos
	for l.pos < len(l.b) && isRegular(l.b[l.pos]) {
		l.pos++
	}
	s := string(l.b[start:l.pos])
	if i, err := strconv.Atoi(s); err == nil {
		return i
	}
	// Writers get numbers wrong in ways readers tolerate, such as --1 or
	// 1.2.3: the longest start of it that is a number counts. It is found
	// in one pass, as a long junk token must not cost a parse per byte.
	for len(s) > 1 && (s[0] == '-' || s[0] == '+') && (s[1] == '-' || s[1] == '+') {
		s = s[1:]
	}
	i := 0
	if i < len(s) && (s[i] == '-' || s[i] == '+') {
		i++
	}
	for dot := false; i < len(s); i++ {
		if s[i] == '.' && !dot {
			dot = true
		} else if s[i] < '0' || s[i] > '9' {
			break
		}
	}
	if f, err := strconv.ParseFloat(s[:i], 64); err == nil {
		return f
	}
	return 0
}

func (l *lexer) literal() []byte {
	l.pos++
	depth := 1
	var out []byte
	for l.pos < len(l.b) {
		c := l.b[l.pos]
		l.pos++
		switch c {
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return out
			}
		case '\r':
			// An end of line in a string is a newline, however written.
			if l.pos < len(l.b) && l.b[l.pos] == '\n' {
				l.pos++
			}
			c = '\n'
		case '\\':
			if l.pos >= len(l.b) {
				return out
			}
			c = l.b[l.pos]
			l.pos++
			switch c {
			case 'n':
				c = '\n'
			case 'r':
				c = '\r'
			case 't':
				c = '\t'
			case 'b':
				c = '\b'
			case 'f':
				c = '\f'
			case '\r':
				if l.pos < len(l.b) && l.b[l.pos] == '\n' {
					l.pos++
				}
				continue
			case '\n':
				continue
			default:
				if c >= '0' && c <= '7' {
					v := int(c - '0')
					for i := 0; i < 2 && l.pos < len(l.b) && l.b[l.pos] >= '0' && l.b[l.pos] <= '7'; i++ {
						v = v*8 + int(l.b[l.pos]-'0')
						l.pos++
					}
					c = byte(v)
				}
			}
		}
		out = append(out, c)
	}
	return out
}

func unhex(c byte) (byte, bool) {
	switch {
	case c >= '0' && c <= '9':
		return c - '0', true
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10, true
	case c >= 'A' && c <= 'F':
		return c - 'A' + 10, true
	}
	return 0, false
}

func (l *lexer) hex() []byte {
	l.pos++
	var out []byte
	var hi byte
	half := false
	for l.pos < len(l.b) && l.b[l.pos] != '>' {
		v, ok := unhex(l.b[l.pos])
		l.pos++
		if !ok {
			continue
		}
		if half {
			out = append(out, hi<<4|v)
		} else {
			hi = v
		}
		half = !half
	}
	if l.pos < len(l.b) {
		l.pos++ // past >
	}
	if half {
		out = append(out, hi<<4)
	}
	return out
}

func (l *lexer) name() name {
	l.pos++
	var out []byte
	for l.pos < len(l.b) && isRegular(l.b[l.pos]) {
		c := l.b[l.pos]
		l.pos++
		if c == '#' && l.pos+1 < len(l.b) {
			hi, ok1 := unhex(l.b[l.pos])
			lo, ok2 := unhex(l.b[l.pos+1])
			if ok1 && ok2 {
				c = hi<<4 | lo
				l.pos += 2
			}
		}
		out = append(out, c)
	}
	return name(out)
}

// object reads one object. A keyword other than true, false and null, such
// as an operator or a closing delimiter, is returned as it is.
func (l *lexer) object(depth int) (any, error) {
	if depth > maxDepth {
		return nil, errDeep
	}
	tok, err := l.token()
	if err != nil {
		return nil, err
	}
	switch t := tok.(type) {
	case keyword:
		switch t {
		case "<<":
			return l.dict(depth)
		case "[":
			return l.array(depth)
		case "true":
			return true, nil
		case "false":
			return false, nil
		case "null":
			return nil, nil
		}
	case int:
		if l.refs && t >= 0 {
			save := l.pos
			if g, err := l.token(); err == nil {
				if _, ok := g.(int); ok {
					if r, err := l.token(); err == nil && r == keyword("R") {
						return ref{t}, nil
					}
				}
			}
			l.pos = save
		}
	}
	return tok, nil
}

func (l *lexer) dict(depth int) (dict, error) {
	d := dict{}
	for {
		k, err := l.object(depth + 1)
		if err != nil {
			return d, err
		}
		if k == keyword(">>") {
			return d, nil
		}
		key, ok := k.(name)
		if !ok {
			// A stray token where a key belongs; skip it.
			continue
		}
		v, err := l.object(depth + 1)
		if err != nil {
			return d, err
		}
		if v == keyword(">>") {
			return d, nil
		}
		d[key] = v
	}
}

func (l *lexer) array(depth int) (array, error) {
	var a array
	for {
		v, err := l.object(depth + 1)
		if err != nil {
			return a, err
		}
		if v == keyword("]") {
			return a, nil
		}
		a = append(a, v)
	}
}

// skipInlineImage moves past an inline image's data, which follows ID and
// ends at EI between white space.
func (l *lexer) skipInlineImage() {
	if l.pos < len(l.b) && isSpace(l.b[l.pos]) {
		l.pos++
	}
	for {
		i := bytes.Index(l.b[l.pos:], []byte("EI"))
		if i < 0 {
			l.pos = len(l.b)
			return
		}
		at := l.pos + i
		l.pos = at + 2
		before := at == 0 || isSpace(l.b[at-1])
		after := l.pos >= len(l.b) || isSpace(l.b[l.pos])
		if before && after {
			return
		}
	}
}
