package gdocs

import (
	"regexp"
	"strings"
	"unicode/utf16"
)

// para is one paragraph of the Markdown an agent writes, as the Docs API
// inserts it: text without its marks, but with a tab before a list item for
// each level it is nested, which creating the list turns into its level.
type para struct {
	text  string
	style string // a named style, such as HEADING_2
	list  string // a bulletPreset, or empty
	spans []span // offsets in UTF-16 code units, within text
}

type span struct {
	start, end int
	look       look
}

// look is how a run of text differs from the paragraph's style.
type look struct {
	bold, italic, code bool
	link               string
}

const (
	bullets = "BULLET_DISC_CIRCLE_SQUARE"
	numbers = "NUMBERED_DECIMAL_ALPHA_ROMAN"
)

var (
	headingLine = regexp.MustCompile(`^\s{0,3}(#{1,6})\s+(.*?)(\s+#+)?\s*$`)
	listLine    = regexp.MustCompile(`^([ \t]*)([-*+]|\d{1,9}[.)])\s+(.*)$`)
	// One mark at a time, the first that starts leftmost: `code`,
	// [text](url), **bold** or __bold__, and *italic*.
	mark = regexp.MustCompile("`([^`]+)`" + `|\[([^\]]+)\]\(([^)\s]+)\)|\*\*(.+?)\*\*|__(.+?)__|\*([^*\s](?:[^*]*?[^*\s])?)\*`)
	// Links the Docs API takes; it refuses a whole change for one it does
	// not.
	safeLink = regexp.MustCompile(`^(https?://|mailto:)\S+$`)
)

// parse reads Markdown line by line: headings, list items, and within a
// line bold, italic, code and links. Lines in a fenced code block stay as
// they are.
func parse(md string) []para {
	var out []para
	fenced := false
	for line := range strings.SplitSeq(md, "\n") {
		line = strings.TrimRight(line, "\r")
		if strings.HasPrefix(strings.TrimSpace(line), "```") {
			fenced = !fenced
			continue
		}
		p := para{style: "NORMAL_TEXT"}
		switch m := headingLine.FindStringSubmatch(line); {
		case fenced:
			p.add(line, look{code: true})
		case m != nil:
			p.style = "HEADING_" + string(rune('0'+len(m[1])))
			p.inline(m[2], look{})
		default:
			if m := listLine.FindStringSubmatch(line); m != nil {
				p.list = bullets
				if strings.ContainsAny(m[2], "0123456789") {
					p.list = numbers
				}
				indent := len(strings.ReplaceAll(m[1], "\t", "  "))
				p.text = strings.Repeat("\t", min(indent/2, 8))
				line = m[3]
			}
			p.inline(line, look{})
		}
		out = append(out, p)
	}
	return out
}

// inline adds s to the paragraph, its marks taken out and kept as spans.
func (p *para) inline(s string, l look) {
	for s != "" {
		m := mark.FindStringSubmatchIndex(s)
		if m == nil {
			p.add(s, l)
			return
		}
		p.add(s[:m[0]], l)
		group := func(i int) string { return s[m[2*i]:m[2*i+1]] }
		switch {
		case m[2] >= 0:
			c := l
			c.code = true
			p.add(group(1), c)
		case m[4] >= 0 && safeLink.MatchString(group(3)):
			c := l
			c.link = group(3)
			p.inline(group(2), c)
		case m[4] >= 0:
			p.inline(group(2)+" ("+group(3)+")", l)
		case m[8] >= 0 || m[10] >= 0:
			c := l
			c.bold = true
			if m[8] >= 0 {
				p.inline(group(4), c)
			} else {
				p.inline(group(5), c)
			}
		default:
			c := l
			c.italic = true
			p.inline(group(6), c)
		}
		s = s[m[1]:]
	}
}

func (p *para) add(s string, l look) {
	if s == "" {
		return
	}
	start := units(p.text)
	p.text += s
	if l != (look{}) {
		p.spans = append(p.spans, span{start, start + units(s), l})
	}
}

// units is the length of s in UTF-16 code units, as the Docs API counts
// indexes.
func units(s string) int {
	n := 0
	for _, r := range s {
		n += utf16.RuneLen(r)
	}
	return n
}

// inTab makes requests, which work on the first tab, work on another.
func inTab(reqs []any, tabID string) []any {
	for _, r := range reqs {
		for _, op := range r.(map[string]any) {
			for _, k := range []string{"location", "range"} {
				if at, ok := op.(map[string]any)[k].(map[string]any); ok {
					at["tabId"] = tabID
				}
			}
		}
	}
	return reqs
}

// requests insert paras at index, after lead, and give them their styles.
// They must end the body, as the paragraphs added at its end or to an empty
// document do: the last uses the body's final newline, which no range may
// include.
func requests(index int, lead string, paras []para) []any {
	texts := make([]string, len(paras))
	for i, p := range paras {
		texts[i] = p.text
	}
	reqs := []any{map[string]any{"insertText": map[string]any{
		"text": lead + strings.Join(texts, "\n"), "location": map[string]any{"index": index},
	}}}

	// starts[i] is where paragraph i begins; starts[len] is the body's
	// final newline.
	starts := make([]int, len(paras)+1)
	at := index + units(lead)
	for i, p := range paras {
		starts[i] = at
		at += units(p.text) + 1
	}
	last := at - 1
	starts[len(paras)] = last
	rng := func(from, to int) map[string]any {
		return map[string]any{"startIndex": from, "endIndex": min(to, last)}
	}
	ok := func(from, to int) bool { return from < min(to, last) }

	// A new paragraph takes the style of the one it was split from, so
	// every one is set: its named style, no bullet and no marks of its own.
	if ok(starts[0], last) {
		reqs = append(reqs,
			map[string]any{"deleteParagraphBullets": map[string]any{"range": rng(starts[0], last)}},
			map[string]any{"updateTextStyle": map[string]any{
				"range": rng(starts[0], last), "textStyle": map[string]any{}, "fields": "bold,italic,link,weightedFontFamily",
			}})
	}
	for i := 0; i < len(paras); {
		j := i + 1
		for j < len(paras) && paras[j].style == paras[i].style {
			j++
		}
		if ok(starts[i], starts[j]) {
			reqs = append(reqs, map[string]any{"updateParagraphStyle": map[string]any{
				"range": rng(starts[i], starts[j]), "paragraphStyle": map[string]any{"namedStyleType": paras[i].style},
				"fields": "namedStyleType",
			}})
		}
		i = j
	}
	for i, p := range paras {
		for _, s := range p.spans {
			style, fields := map[string]any{}, []string{}
			if s.look.bold {
				style["bold"] = true
				fields = append(fields, "bold")
			}
			if s.look.italic {
				style["italic"] = true
				fields = append(fields, "italic")
			}
			if s.look.code {
				style["weightedFontFamily"] = map[string]any{"fontFamily": "Roboto Mono"}
				fields = append(fields, "weightedFontFamily")
			}
			if s.look.link != "" {
				style["link"] = map[string]any{"url": s.look.link}
				fields = append(fields, "link")
			}
			from, to := starts[i]+s.start, starts[i]+s.end
			if ok(from, to) {
				reqs = append(reqs, map[string]any{"updateTextStyle": map[string]any{
					"range": rng(from, to), "textStyle": style, "fields": strings.Join(fields, ","),
				}})
			}
		}
	}

	// Lists last, and from the end: creating one takes out the tabs that
	// set its levels, which moves what follows.
	var lists []any
	for i := 0; i < len(paras); {
		if paras[i].list == "" {
			i++
			continue
		}
		j := i + 1
		for j < len(paras) && paras[j].list != "" && (paras[j].list == paras[i].list || strings.HasPrefix(paras[j].text, "\t")) {
			j++
		}
		if ok(starts[i], starts[j]) {
			lists = append([]any{map[string]any{"createParagraphBullets": map[string]any{
				"range": rng(starts[i], starts[j]), "bulletPreset": paras[i].list,
			}}}, lists...)
		}
		i = j
	}
	return append(reqs, lists...)
}
