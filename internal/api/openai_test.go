package api

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/bespinian/keera-agents/internal/protocol"
)

func msg(role, content string) chatMessage {
	return chatMessage{Role: role, Content: json.RawMessage(content)}
}

// A message is text, or parts of text and images. A part agents cannot read
// is refused, so nothing the person sent is quietly lost.
func TestReadsAChatMessage(t *testing.T) {
	for name, tc := range map[string]struct {
		content    string
		text       string
		images     int
		refusedFor string
	}{
		"text":            {content: `"hi"`, text: "hi"},
		"null":            {content: `null`},
		"parts":           {content: `[{"type":"text","text":"a"},{"type":"image_url","image_url":{"url":"data:image/png;base64,AA=="}},{"type":"text","text":"b"}]`, text: "a\n\nb", images: 1},
		"audio":           {content: `[{"type":"input_audio","input_audio":{"data":"x"}}]`, refusedFor: "input_audio"},
		"not text at all": {content: `42`, refusedFor: "text or a list"},
	} {
		text, images, err := msg("user", tc.content).read()
		if tc.refusedFor != "" {
			if err == nil || !strings.Contains(err.Error(), tc.refusedFor) {
				t.Errorf("%s: %v, want it refused for %q", name, err, tc.refusedFor)
			}
			continue
		}
		if err != nil || text != tc.text || len(images) != tc.images {
			t.Errorf("%s: %q, %d images, %v", name, text, len(images), err)
		}
	}
}

// The history keeps the people's messages and the answers, newest first
// within the limits, and says where images were left out.
func TestChatHistory(t *testing.T) {
	got, err := chatHistory([]chatMessage{
		msg("system", `"Be brief."`),
		msg("user", `[{"type":"text","text":"look"},{"type":"image_url","image_url":{"url":"data:image/png;base64,AA=="}}]`),
		msg("assistant", `"A cat."`),
		msg("tool", `"tool output"`),
	})
	want := []protocol.Turn{
		{Role: "user", Content: "look\n\n[1 images, not kept in the history]"},
		{Role: "assistant", Content: "A cat."},
	}
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("history = %+v, %v", got, err)
	}

	var long []chatMessage
	for range protocol.MaxHistoryTurns + 5 {
		long = append(long, msg("user", `"q"`), msg("assistant", `"a"`))
	}
	long = append(long, msg("user", `"newest"`))
	got, _ = chatHistory(long)
	if len(got) != protocol.MaxHistoryTurns || got[len(got)-1].Content != "newest" {
		t.Errorf("%d turns ending %+v, want the newest %d", len(got), got[len(got)-1], protocol.MaxHistoryTurns)
	}

	big, _ := json.Marshal(strings.Repeat("x", protocol.MaxHistoryBytes-10))
	got, _ = chatHistory([]chatMessage{msg("user", `"oldest"`), msg("user", string(big)), msg("assistant", `"newest"`)})
	if len(got) != 2 || got[1].Content != "newest" {
		t.Errorf("over the size: %d turns, want the newest two, which fit", len(got))
	}
}

// System messages are kept, as Open WebUI may put the text of attached files
// there, and cut to the size of a file.
func TestSystemText(t *testing.T) {
	got, err := systemText([]chatMessage{
		msg("system", `"Be brief."`),
		msg("user", `"hi"`),
		msg("system", `[{"type":"text","text":"<context>the PDF</context>"}]`),
	})
	if err != nil || got != "Be brief.\n\n<context>the PDF</context>" {
		t.Errorf("system text = %q, %v", got, err)
	}

	if got, _ := systemText([]chatMessage{msg("user", `"hi"`)}); got != "" {
		t.Errorf("without system messages: %q", got)
	}

	big, _ := json.Marshal(strings.Repeat("ä", protocol.MaxFileBytes))
	got, _ = systemText([]chatMessage{msg("system", string(big))})
	if len(got) > protocol.MaxFileBytes || !utf8.ValidString(got) || !strings.HasSuffix(got, "too long]") {
		t.Errorf("too long: %d bytes, valid %v", len(got), utf8.ValidString(got))
	}
}
