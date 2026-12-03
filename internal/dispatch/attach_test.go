package dispatch

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/png"
	"net/http"
	"strings"
	"testing"

	"github.com/bespinian/keera-agents/internal/connectors"
)

// plainChat is a chat service whose messages carry no files.
type plainChat struct{}

func (plainChat) Descriptor() connectors.Descriptor                  { return connectors.Descriptor{Kind: "plainchat"} }
func (plainChat) Check(context.Context, connectors.Connection) error { return nil }

func (plainChat) Receive(context.Context, connectors.Connection, *http.Request, []byte) (connectors.Receipt, error) {
	return connectors.Receipt{}, nil
}

func (plainChat) Send(context.Context, connectors.Connection, connectors.Target, string) (string, error) {
	return "", nil
}

// filesChat is a chat service that hands over files by their Ref.
type filesChat struct {
	plainChat
	files map[string][]byte
}

func (c filesChat) Fetch(_ context.Context, _ connectors.Connection, f connectors.Attachment, limit int64) ([]byte, error) {
	b, ok := c.files[f.Ref]
	if !ok {
		return nil, errors.New("gone")
	}
	return b[:min(int64(len(b)), limit)], nil
}

func TestAttach(t *testing.T) {
	var pic bytes.Buffer
	_ = png.Encode(&pic, image.NewRGBA(image.Rect(0, 0, 2, 2)))
	chat := filesChat{files: map[string][]byte{
		"notes":  []byte("buy milk"),
		"pic":    pic.Bytes(),
		"binary": {0, 1, 2},
		"long":   bytes.Repeat([]byte("line\n"), 200<<10),
	}}
	files := []connectors.Attachment{
		{Name: "notes.txt", Ref: "notes"},
		{Name: "screenshot", Ref: "pic"},
		{Name: "data.bin", Ref: "binary"},
		{Name: "call.mp3", MimeType: "audio/mpeg", Ref: "notes"},
		{Name: "huge.pdf", Size: connectors.MaxReadBytes + 1, Ref: "notes"},
		{Name: "lost.txt", Ref: "nowhere"},
		{Name: "log.txt", Ref: "long"},
		{Name: "plan.xlsx", Skipped: "it is in SharePoint"},
	}
	got, notes := attach(context.Background(), chat, connectors.Connection{}, files)
	if len(got.Images) != 1 || !strings.HasPrefix(got.Images[0], "data:image/png;base64,") {
		t.Errorf("images = %d", len(got.Images))
	}
	if len(got.Files) != 2 || got.Files[0].Name != "notes.txt" || got.Files[0].Text != "buy milk" {
		t.Fatalf("files = %+v", got.Files)
	}
	if long := got.Files[1].Text; len(long) > 512<<10 || !strings.HasSuffix(long, "it is too long.]") {
		t.Errorf("a long file is %d bytes, ending %q", len(long), long[len(long)-40:])
	}
	all := strings.Join(notes, "\n")
	for _, want := range []string{
		"data.bin was left out: data.bin (of an unknown type) is not text", "call.mp3 was left out: it is audio",
		"huge.pdf was left out: it is larger than", "lost.txt could not be fetched: gone",
		"plan.xlsx was left out: it is in SharePoint.",
	} {
		if !strings.Contains(all, want) {
			t.Errorf("notes lack %q:\n%s", want, all)
		}
	}
	if len(notes) != 5 {
		t.Errorf("%d notes:\n%s", len(notes), all)
	}

	// A chat that cannot fetch files says so.
	_, notes = attach(context.Background(), plainChat{}, connectors.Connection{}, files[:1])
	if len(notes) != 1 || !strings.Contains(notes[0], "cannot be read from this chat") {
		t.Errorf("notes = %q", notes)
	}
}

func TestThreadText(t *testing.T) {
	if got := threadText(nil); got != "" {
		t.Errorf("no thread = %q", got)
	}
	got := threadText([]connectors.Said{{Author: "Alerts", Text: "disk full"}, {Author: "Ana", Text: " "}, {Author: "Ana", Text: "look"}})
	want := "[Earlier in this thread, for context]\n" +
		"<message from=\"Alerts\">\ndisk full\n</message>\n" +
		"<message from=\"Ana\">\nlook\n</message>\n" +
		"\n[The message to you]\n"
	if got != want {
		t.Errorf("threadText = %q\nwant %q", got, want)
	}
	// A long thread keeps its latest messages, each cut short.
	var said []connectors.Said
	for range 100 {
		said = append(said, connectors.Said{Author: "Ana", Text: strings.Repeat("x", 5000)})
	}
	said = append(said, connectors.Said{Author: "Bob", Text: "the latest"})
	got = threadText(said)
	if len(got) > maxThreadBytes+200 || !strings.HasPrefix(got, "[The latest messages") || !strings.Contains(got, "the latest") ||
		!strings.Contains(got, "x […]") {
		t.Errorf("a long thread: %d bytes, %q…", len(got), got[:80])
	}
}
