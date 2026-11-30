package dispatch

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/bespinian/keera-agents/internal/connectors"
	"github.com/bespinian/keera-agents/internal/docx"
	"github.com/bespinian/keera-agents/internal/pdf"
	"github.com/bespinian/keera-agents/internal/picture"
	"github.com/bespinian/keera-agents/internal/pptx"
	"github.com/bespinian/keera-agents/internal/protocol"
	"github.com/bespinian/keera-agents/internal/store"
	"github.com/bespinian/keera-agents/internal/xlsx"
)

// A chat message can come with files, and in a thread, after what others
// said. Both are fetched only once the sender may give the agent work, and
// go with the task as Keera Chat sends its attachments: images as pictures,
// other files as their text.

// fetchTimeout bounds fetching a message's files and its thread, leaving
// the rest of receive's minute to queue the task.
const fetchTimeout = 40 * time.Second

// attach fetches the files sent with a message. What cannot be read is said
// in notes, for the prompt, so the agent can tell the person.
func attach(ctx context.Context, adapter connectors.Chat, conn connectors.Connection, files []connectors.Attachment) (protocol.Attachments, []string) {
	var out protocol.Attachments
	var notes []string
	fetcher, ok := adapter.(connectors.ChatFiles)
	for _, a := range files {
		f := connectors.File{Name: a.Name, MimeType: a.MimeType, Size: a.Size}
		if !ok {
			notes = append(notes, f.Name+" was left out: files cannot be read from this chat.")
			continue
		}
		if len(out.Images) >= protocol.MaxImages || len(out.Files) >= protocol.MaxFiles {
			notes = append(notes, f.Name+" was left out: too many files came with the message.")
			continue
		}
		if isAudio(f) {
			notes = append(notes, f.Name+" was left out: it is audio, which you cannot read here.")
			continue
		}
		if f.Size > connectors.MaxReadBytes {
			notes = append(notes, fmt.Sprintf("%s was left out: it is larger than %d MiB.", f.Name, connectors.MaxReadBytes>>20))
			continue
		}
		content, err := fetcher.Fetch(ctx, conn, a, connectors.MaxReadBytes)
		if err != nil {
			notes = append(notes, fmt.Sprintf("%s could not be fetched: %v.", f.Name, err))
			continue
		}
		if picture.Type(content) != "" {
			mime, data, err := picture.Fit(content)
			if url := protocol.ImageURL(mime, data); err == nil && url != "" {
				out.Images = append(out.Images, url)
				continue
			}
			notes = append(notes, f.Name+" was left out: it cannot be read as an image.")
			continue
		}
		if isImage(f) {
			notes = append(notes, f.Name+" was left out: it is an image in a format you cannot see.")
			continue
		}
		text, err := fileText(f, content)
		if err != nil {
			notes = append(notes, f.Name+" was left out: "+err.Error()+".")
			continue
		}
		if len(text) > protocol.MaxFileBytes {
			text = splitText(text, protocol.MaxFileBytes-100)[0] + "\n[The rest of the file is left out: it is too long.]"
		}
		out.Files = append(out.Files, protocol.File{Name: f.Name, Text: text})
	}
	return out, notes
}

// fileText is a file's whole text, for an attachment: a PDF's pages, a
// workbook's sheets and a presentation's slides each under a heading.
func fileText(f connectors.File, content []byte) (string, error) {
	switch {
	case isPDF(f, content):
		pages, err := pdf.Pages(content)
		if err != nil {
			return "", unreadable(f, err, pdf.ErrEncrypted, pdf.ErrTooLarge, "a PDF")
		}
		if !hasText(pages) {
			return "", errors.New("the PDF has no text in it; it is likely scanned")
		}
		return strings.Join(pageSections(pages), ""), nil
	case isXlsx(f) && !strings.HasPrefix(f.MimeType, "text/"):
		sheets, err := xlsx.Sheets(content)
		if err != nil {
			return "", unreadable(f, err, xlsx.ErrEncrypted, xlsx.ErrTooLarge, "an Excel workbook")
		}
		var b strings.Builder
		b.WriteString(workbookHead(f, sheets) + "\n")
		for _, s := range sheets {
			fmt.Fprintf(&b, "\n--- Sheet %q ---\n%s", s.Name, sheetBody(s, s.Text))
		}
		return b.String(), nil
	case isPptx(f) && !strings.HasPrefix(f.MimeType, "text/"):
		deck, err := pptx.Slides(content)
		if err != nil {
			return "", unreadable(f, err, pptx.ErrEncrypted, pptx.ErrTooLarge, "a PowerPoint presentation")
		}
		return strings.Join(slideSections(deck), ""), nil
	case isDocx(f) && bytes.HasPrefix(content, []byte("PK\x03\x04")):
		text, err := docx.Text(content)
		if err != nil {
			return "", unreadable(f, err, docx.ErrEncrypted, docx.ErrTooLarge, "a Word document")
		}
		return text, nil
	case isBinary(content):
		return "", errors.New("it is not text, nor a kind of file you can read")
	}
	return string(content), nil
}

// Bounds on what of a thread goes in the prompt: its latest messages, each
// cut short.
const (
	maxThreadMessages = 30
	maxThreadBytes    = 16 << 10
	maxSaidBytes      = 2 << 10
)

// threadText is what was said in the thread before the message, to put
// above it in the prompt, or "" when there is nothing.
func threadText(said []connectors.Said) string {
	var parts []string
	total, cut := 0, false
	for i := len(said) - 1; i >= 0; i-- {
		text := strings.TrimSpace(said[i].Text)
		if text == "" {
			continue
		}
		if len(text) > maxSaidBytes {
			text = splitText(text, maxSaidBytes)[0] + " […]"
		}
		p := fmt.Sprintf("<message from=%q>\n%s\n</message>\n", said[i].Author, text)
		if len(parts) == maxThreadMessages || total+len(p) > maxThreadBytes {
			cut = true
			break
		}
		parts = append(parts, p)
		total += len(p)
	}
	if len(parts) == 0 {
		return ""
	}
	slices.Reverse(parts)
	head := "[Earlier in this thread, for context]\n"
	if cut {
		head = "[The latest messages earlier in this thread, for context]\n"
	}
	return head + strings.Join(parts, "") + "\n[The message to you]\n"
}

// withChatContext adds to a chat task the files sent with its message and
// what was said before it in its thread.
func (d *Dispatcher) withChatContext(ctx context.Context, adapter connectors.Chat, conn connectors.Connection, msg connectors.Inbound, task *store.Task) {
	ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
	defer cancel()
	if len(msg.Files) > 0 {
		var notes []string
		task.Attachments, notes = attach(ctx, adapter, conn, msg.Files)
		if len(notes) > 0 {
			task.Prompt = strings.TrimSpace(task.Prompt + "\n\n[" + strings.Join(notes, " ") + "]")
		}
	}
	if t, ok := adapter.(connectors.Threads); ok {
		said, err := t.Thread(ctx, conn, msg)
		if err != nil {
			d.log.Info("could not read the thread a message is in", "connection", conn.ID, "error", err)
		}
		if text := threadText(said); text != "" {
			task.Prompt = text + task.Prompt
		}
	}
}
