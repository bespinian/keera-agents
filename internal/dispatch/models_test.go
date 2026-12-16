package dispatch

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/bespinian/keera-agents/internal/connectors"
	"github.com/bespinian/keera-agents/internal/store"
)

func TestModelTools(t *testing.T) {
	names := func(a store.Agent, folders string) []string {
		var out []string
		for _, tool := range modelTools(a, folders) {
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
	tools := modelTools(a, " Your folders:\n- bnd_1: Calls (onedrive)")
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
	tools = modelTools(a, " Your folders:\n- bnd_1: Calls (onedrive)")
	if !strings.Contains(string(tools[0].Parameters), `"enum":["whisper","whisper-fast"]`) ||
		!strings.Contains(string(tools[0].Parameters), `"required":["folder","file_id","model"]`) {
		t.Errorf("transcribe does not ask for one of its models: %s", tools[0].Parameters)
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
