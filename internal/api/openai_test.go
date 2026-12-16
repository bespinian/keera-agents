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
		{Role: "assistant", Content: json.RawMessage(`null`), ToolCalls: json.RawMessage(`[{"id":"c1"}]`)},
		msg("tool", `"tool output"`),
		msg("assistant", `"A cat."`),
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

// Open WebUI may add its own tool calls and their results after the
// person's message. The agent answers the message before them.
func TestPersonsMessage(t *testing.T) {
	call := chatMessage{Role: "assistant", Content: json.RawMessage(`null`), ToolCalls: json.RawMessage(`[{"id":"c1"}]`)}
	for name, tc := range map[string]struct {
		msgs    []chatMessage
		want    int
		refused string
	}{
		"plain":           {msgs: []chatMessage{msg("system", `"x"`), msg("user", `"hi"`)}, want: 1},
		"hidden context":  {msgs: []chatMessage{msg("user", `"hi"`), call, msg("tool", `"memories"`), call, msg("tool", `"skills"`)}, want: 0},
		"none":            {refused: "no messages"},
		"an answer last":  {msgs: []chatMessage{msg("user", `"hi"`), msg("assistant", `"Hel"`)}, refused: `role is "assistant"`},
		"only tool calls": {msgs: []chatMessage{call, msg("tool", `"x"`)}, refused: `role is "tool"`},
		"system last":     {msgs: []chatMessage{msg("user", `"hi"`), msg("system", `"x"`)}, refused: `role is "system"`},
	} {
		got, err := personsMessage(tc.msgs)
		if tc.refused != "" {
			if err == nil || !strings.Contains(err.Error(), tc.refused) {
				t.Errorf("%s: %v, want it refused for %q", name, err, tc.refused)
			}
			continue
		}
		if err != nil || got != tc.want {
			t.Errorf("%s: %d, %v; want %d", name, got, err, tc.want)
		}
	}
	if got := roles([]chatMessage{msg("user", `"hi"`), call, msg("tool", `"x"`)}); got != "user,assistant+tool_calls,tool" {
		t.Errorf("roles = %q", got)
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
