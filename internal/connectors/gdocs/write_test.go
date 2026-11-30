package gdocs

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestParse(t *testing.T) {
	for _, c := range []struct {
		md   string
		want []para
	}{
		{"## Plan ##", []para{{text: "Plan", style: "HEADING_2"}}},
		{"plain", []para{{text: "plain", style: "NORMAL_TEXT"}}},
		{"- a\n  * b\n\t- c\n2) d", []para{
			{text: "a", style: "NORMAL_TEXT", list: bullets},
			{text: "\tb", style: "NORMAL_TEXT", list: bullets},
			{text: "\tc", style: "NORMAL_TEXT", list: bullets},
			{text: "d", style: "NORMAL_TEXT", list: numbers},
		}},
		{"__b__ *i* **[l](https://x.ch)**", []para{{text: "b i l", style: "NORMAL_TEXT", spans: []span{
			{0, 1, look{bold: true}}, {2, 3, look{italic: true}}, {4, 5, look{bold: true, link: "https://x.ch"}},
		}}}},
		// A link the API would refuse stays as text.
		{"[x](javascript:alert(1))", []para{{text: "x (javascript:alert(1))", style: "NORMAL_TEXT"}}},
		// Marks inside code stay; offsets count UTF-16 units.
		{"😀 `**a**`", []para{{text: "😀 **a**", style: "NORMAL_TEXT", spans: []span{{3, 8, look{code: true}}}}}},
		{"```\n# x\n```\n---", []para{
			{text: "# x", style: "NORMAL_TEXT", spans: []span{{0, 3, look{code: true}}}},
			{text: "---", style: "NORMAL_TEXT"},
		}},
	} {
		if got := parse(c.md); !reflect.DeepEqual(got, c.want) {
			t.Errorf("parse(%q) =\n %+v\nwant\n %+v", c.md, got, c.want)
		}
	}
}

func TestRequests(t *testing.T) {
	md := "# Title\nSome **bold** and [link](https://x.ch) ü😀 `c`\n- one\n  - two\n1. first"
	got, _ := json.Marshal(requests(1, "", parse(md)))
	// Paragraphs start at 1, 7, 32, 36 and 41; the body's final newline is
	// at 46, outside every range. Lists come last, the later one first.
	want := `[
	{"insertText":{"location":{"index":1},"text":"Title\nSome bold and link ü😀 c\none\n\ttwo\nfirst"}},
	{"deleteParagraphBullets":{"range":{"endIndex":46,"startIndex":1}}},
	{"updateTextStyle":{"fields":"bold,italic,link,weightedFontFamily","range":{"endIndex":46,"startIndex":1},"textStyle":{}}},
	{"updateParagraphStyle":{"fields":"namedStyleType","paragraphStyle":{"namedStyleType":"HEADING_1"},"range":{"endIndex":7,"startIndex":1}}},
	{"updateParagraphStyle":{"fields":"namedStyleType","paragraphStyle":{"namedStyleType":"NORMAL_TEXT"},"range":{"endIndex":46,"startIndex":7}}},
	{"updateTextStyle":{"fields":"bold","range":{"endIndex":16,"startIndex":12},"textStyle":{"bold":true}}},
	{"updateTextStyle":{"fields":"link","range":{"endIndex":25,"startIndex":21},"textStyle":{"link":{"url":"https://x.ch"}}}},
	{"updateTextStyle":{"fields":"weightedFontFamily","range":{"endIndex":31,"startIndex":30},"textStyle":{"weightedFontFamily":{"fontFamily":"Roboto Mono"}}}},
	{"createParagraphBullets":{"bulletPreset":"NUMBERED_DECIMAL_ALPHA_ROMAN","range":{"endIndex":46,"startIndex":41}}},
	{"createParagraphBullets":{"bulletPreset":"BULLET_DISC_CIRCLE_SQUARE","range":{"endIndex":41,"startIndex":32}}}]`
	var w any
	if err := json.Unmarshal([]byte(want), &w); err != nil {
		t.Fatal(err)
	}
	wantJSON, _ := json.Marshal(w)
	if string(got) != string(wantJSON) {
		t.Errorf("requests =\n%s\nwant\n%s", got, wantJSON)
	}

	// After a lead newline, the first paragraph starts one later.
	r := requests(11, "\n", parse("Done."))
	if p := r[3].(map[string]any)["updateParagraphStyle"].(map[string]any)["range"]; !reflect.DeepEqual(p, map[string]any{"startIndex": 12, "endIndex": 17}) {
		t.Errorf("appended paragraph at %v", p)
	}
}
