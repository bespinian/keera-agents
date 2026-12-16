package dispatch

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/bespinian/keera-agents/internal/connectors"
	"github.com/bespinian/keera-agents/internal/gateway"
	"github.com/bespinian/keera-agents/internal/protocol"
	"github.com/bespinian/keera-agents/internal/store"
)

func TestModelTools(t *testing.T) {
	names := func(a store.Agent, folders string) []string {
		var out []string
		for _, tool := range modelTools(a, folders, gateway.Catalog{}) {
			var v any
			if err := json.Unmarshal(tool.Parameters, &v); err != nil {
				t.Errorf("%s: %v", tool.Name, err)
			}
			out = append(out, tool.Name)
		}
		return out
	}
	if got := names(store.Agent{}, " Your folders: …"); got != nil {
		t.Errorf("without models: %v", got)
	}
	// Audio comes only from folders, so without one there is nothing to transcribe.
	if got := names(store.Agent{TranscriptionModels: []string{"whisper"}}, ""); got != nil {
		t.Errorf("without folders: %v", got)
	}
	a := store.Agent{TranscriptionModels: []string{"whisper"}, AskModels: []string{"keera-think", "keera-vision"}}
	if got := names(a, " Your folders:\n- bnd_1: Calls (onedrive)"); strings.Join(got, ",") != "model_transcribe,model_ask" {
		t.Errorf("tools = %v", got)
	}
	tools := modelTools(a, " Your folders:\n- bnd_1: Calls (onedrive)", gateway.Catalog{})
	if !strings.Contains(tools[0].Description, "bnd_1: Calls") {
		t.Errorf("transcribe does not list the folders: %s", tools[0].Description)
	}
	if !strings.Contains(string(tools[1].Parameters), `"enum":["keera-think","keera-vision"]`) {
		t.Errorf("ask does not list the models: %s", tools[1].Parameters)
	}
	// One transcription model needs no choice; several do.
	if strings.Contains(string(tools[0].Parameters), `"model"`) {
		t.Errorf("transcribe asks for its only model: %s", tools[0].Parameters)
	}
	a.TranscriptionModels = []string{"whisper", "whisper-fast"}
	tools = modelTools(a, " Your folders:\n- bnd_1: Calls (onedrive)", gateway.Catalog{})
	if !strings.Contains(string(tools[0].Parameters), `"enum":["whisper","whisper-fast"]`) ||
		!strings.Contains(string(tools[0].Parameters), `"required":["folder","file_id","model"]`) {
		t.Errorf("transcribe does not ask for one of its models: %s", tools[0].Parameters)
	}
}

// The catalog tells the agent what each model is for and can do, and a
// model that sees images may be shown pictures from its folders.
func TestModelToolsFollowWhatModelsCanDo(t *testing.T) {
	cat := gateway.Catalog{Models: []gateway.CatalogRef{
		{Alias: "keera-think", Description: "Thinks it\nthrough.", Capabilities: []string{"reasoning"}},
		{Alias: "keera-vision", Capabilities: []string{"vision"}},
	}}
	folders := " Your folders:\n- bnd_1: Photos (onedrive)"
	ask := func(a store.Agent, folders string) protocol.ToolSpec {
		t.Helper()
		tools := modelTools(a, folders, cat)
		if len(tools) != 1 || tools[0].Name != "model_ask" {
			t.Fatalf("tools = %+v", tools)
		}
		return tools[0]
	}

	both := ask(store.Agent{AskModels: []string{"keera-think", "keera-vision"}}, folders)
	for _, want := range []string{"- keera-think: Thinks it through. (reasons)", "- keera-vision (sees images)", "bnd_1: Photos"} {
		if !strings.Contains(both.Description, want) {
			t.Errorf("description lacks %q: %s", want, both.Description)
		}
	}
	if !strings.Contains(string(both.Parameters), `"images"`) {
		t.Errorf("no images for a model that sees them: %s", both.Parameters)
	}
	// Without a model that sees images, or without folders to take them
	// from, there are no pictures to send.
	if p := ask(store.Agent{AskModels: []string{"keera-think"}}, folders).Parameters; strings.Contains(string(p), `"images"`) {
		t.Errorf("images for a model that does not see them: %s", p)
	}
	if p := ask(store.Agent{AskModels: []string{"keera-vision"}}, "").Parameters; strings.Contains(string(p), `"images"`) {
		t.Errorf("images without folders: %s", p)
	}
}

func TestTranscriptionModel(t *testing.T) {
	one := store.Agent{TranscriptionModels: []string{"whisper"}}
	two := store.Agent{TranscriptionModels: []string{"whisper", "whisper-fast"}}
	for _, c := range []struct {
		a           store.Agent
		named, want string
		fails       string
	}{
		{store.Agent{}, "", "", "no transcription model"},
		{one, "", "whisper", ""},
		{one, "whisper", "whisper", ""},
		{one, "other", "", "may not transcribe"},
		{two, "", "", "may not transcribe"},
		{two, "whisper-fast", "whisper-fast", ""},
	} {
		got, err := transcriptionModel(c.a, c.named)
		if c.fails != "" {
			if err == nil || !strings.Contains(err.Error(), c.fails) {
				t.Errorf("%v %q: %v, want %q", c.a.TranscriptionModels, c.named, err, c.fails)
			}
			continue
		}
		if err != nil || got != c.want {
			t.Errorf("%v %q = %q, %v; want %q", c.a.TranscriptionModels, c.named, got, err, c.want)
		}
	}
}

func TestIsAudio(t *testing.T) {
	for _, c := range []struct {
		f    connectors.File
		want bool
	}{
		{connectors.File{Name: "call.m4a", MimeType: "audio/mp4"}, true},
		{connectors.File{Name: "meeting.mp4", MimeType: "video/mp4"}, true},
		{connectors.File{Name: "Memo.MP3", MimeType: "application/octet-stream"}, true},
		{connectors.File{Name: "notes.txt", MimeType: "text/plain"}, false},
		{connectors.File{Name: "slides.pdf", MimeType: "application/pdf"}, false},
	} {
		if got := isAudio(c.f); got != c.want {
			t.Errorf("isAudio(%s, %s) = %v", c.f.Name, c.f.MimeType, got)
		}
	}
}
