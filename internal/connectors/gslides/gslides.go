// Package gslides lets agents find, read and change Google Slides
// presentations as a service account, as a user of the domain through
// domain-wide delegation, or as each person who signs in with their own
// account.
//
// Endpoints:
//   - "token": Google's token endpoint, default https://oauth2.googleapis.com/token
//   - "auth": where people sign in, default https://accounts.google.com/o/oauth2/v2/auth
//   - "drive": the base of the Drive API, default https://www.googleapis.com
//   - "slides": the base of the Slides API, default https://slides.googleapis.com
package gslides

import (
	"context"
	"crypto/rand"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/bespinian/keera-agents/internal/connectors"
	"github.com/bespinian/keera-agents/internal/connectors/internal/apitool"
	"github.com/bespinian/keera-agents/internal/connectors/internal/web"
	"github.com/bespinian/keera-agents/internal/connectors/internal/workspace"
)

const (
	scope    = "https://www.googleapis.com/auth/presentations"
	mimeType = "application/vnd.google-apps.presentation"
	// maxText bounds what read returns, so a long deck does not fill the
	// model's context, and fits in the 64 KiB a tool may answer.
	maxText = 50_000
)

// validObjectID is the Slides API's alphabet for a page or shape.
var validObjectID = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_:-]{0,49}$`)

type Adapter struct {
	workspace.Files
	apitool.Set
	workspace.Accounts
}

const idParam = `"presentation_id":{"type":"string","description":"The presentation's id or link. Optional when the connector is bound to one presentation."}`

func New(opts connectors.Options) *Adapter {
	a := &Adapter{
		Files: workspace.Files{
			Client:   workspace.NewClient(opts, scope, workspace.DriveMetadata, workspace.DriveFile),
			MimeType: mimeType, Noun: "presentation", Arg: "presentation_id",
			API: web.Endpoint(opts, "slides", "https://slides.googleapis.com") + "/v1/presentations",
		},
	}
	a.Set = apitool.Set{
		a.FindTool(),
		{
			Name:        "read",
			Description: "Read a Google Slides presentation: each slide's number, id, title, text and speaker notes.",
			Parameters: apitool.Schema(`{"type":"object","properties":{` + idParam + `,
				"from_slide":{"type":"integer","description":"For a long presentation, which says not all slides fit: the slide to read from."}}}`),
			Run: apitool.Typed(a.read),
		},
		{
			Name:        "replace_text",
			Description: "Replace every occurrence of a text in a presentation, or only on some slides, and say how many were changed.",
			Parameters: apitool.Schema(`{"type":"object","properties":{` + idParam + `,
				"find":{"type":"string","description":"The text to find."},
				"replace":{"type":"string","description":"What to put in its place. Empty deletes it."},
				"match_case":{"type":"boolean","description":"Match upper and lower case exactly. True by default."},
				"slide_ids":{"type":"array","items":{"type":"string"},"description":"Only on these slides, by the ids read returns. Empty is every slide."}},
				"required":["find","replace"]}`),
			Write: true,
			Run:   apitool.Typed(a.replaceText),
		},
		{
			Name:        "add_slide",
			Description: "Add a slide with a title and a body, in the presentation's title and body layout.",
			Parameters: apitool.Schema(`{"type":"object","properties":{` + idParam + `,
				"title":{"type":"string"},
				"body":{"type":"string","description":"Plain text. Each line becomes a paragraph."},
				"position":{"type":"integer","description":"The slide's number once added, 1 for the first. Empty adds it at the end."}}}`),
			Write: true,
			Run:   apitool.Typed(a.addSlide),
		},
		{
			Name:        "delete_slide",
			Description: "Delete a slide.",
			Parameters: apitool.Schema(`{"type":"object","properties":{` + idParam + `,
				"slide_id":{"type":"string","description":"The slide's id, as read returns it."}},
				"required":["slide_id"]}`),
			Write: true,
			Run:   apitool.Typed(a.deleteSlide),
		},
		{
			Name: "create",
			Description: "Create a Google Slides presentation with a title slide, in the My Drive of the user the connector acts as. " +
				"Only for a connector bound to every presentation. A service account on its own has no Drive storage, so it cannot create one.",
			Parameters: apitool.Schema(`{"type":"object","properties":{
				"title":{"type":"string","description":"The presentation's name, also put on its title slide."},
				"subtitle":{"type":"string","description":"Optional: the title slide's subtitle."},
				"folder_id":{"type":"string","description":"Optional: the id or link of a folder this connector created. Empty for My Drive."}},
				"required":["title"]}`),
			Write: true,
			Run:   apitool.Typed(a.create),
		},
	}
	a.Accounts = workspace.NewAccounts(a.Client, "Google Slides API and the Google Drive API")
	return a
}

func (a *Adapter) Descriptor() connectors.Descriptor {
	return connectors.Descriptor{
		Kind:     connectors.GoogleSlides,
		Label:    "Google Slides",
		Vendor:   "Google",
		Category: "Documents",
		Summary:  "Agents find, read and create Google Slides presentations, replace their text, and add and delete slides.",
		Fields:   workspace.Fields("Google Slides API"),
		Setup: workspace.Setup("Google Slides API and the Google Drive API",
			"the presentations, or a folder holding them, as Editor for agents that write,",
			"A service account has no storage of its own, so agents can then change presentations but not create new ones.",
			scope, workspace.DriveMetadata, workspace.DriveFile),
		TargetLabel: "Presentation",
		TargetHelp:  "A presentation's link or ID, or * for every presentation the connector can see.",
		AnyTarget:   true,
	}
}

type presentation struct {
	PresentationID string `json:"presentationId"`
	Title          string `json:"title"`
	Slides         []page `json:"slides"`
}

type page struct {
	ObjectID        string    `json:"objectId"`
	PageElements    []element `json:"pageElements"`
	SlideProperties struct {
		NotesPage *page `json:"notesPage"`
	} `json:"slideProperties"`
	NotesProperties struct {
		SpeakerNotesObjectID string `json:"speakerNotesObjectId"`
	} `json:"notesProperties"`
}

type element struct {
	ObjectID string `json:"objectId"`
	Shape    *struct {
		Text        *text `json:"text"`
		Placeholder *struct {
			Type string `json:"type"`
		} `json:"placeholder"`
	} `json:"shape"`
	Table *struct {
		TableRows []struct {
			TableCells []struct {
				Text *text `json:"text"`
			} `json:"tableCells"`
		} `json:"tableRows"`
	} `json:"table"`
	ElementGroup *struct {
		Children []element `json:"children"`
	} `json:"elementGroup"`
}

type text struct {
	TextElements []struct {
		TextRun *struct {
			Content string `json:"content"`
		} `json:"textRun"`
	} `json:"textElements"`
}

func (t *text) String() string {
	if t == nil {
		return ""
	}
	var b strings.Builder
	for _, e := range t.TextElements {
		if e.TextRun != nil {
			b.WriteString(e.TextRun.Content)
		}
	}
	// A vertical tab is a line break within a paragraph.
	return strings.TrimSpace(strings.ReplaceAll(b.String(), "\v", "\n"))
}

// collect adds the text of e and what it holds to lines, and a title
// placeholder's to title.
func collect(e element, title *string, lines *[]string) {
	add := func(s string) {
		if s != "" {
			*lines = append(*lines, s)
		}
	}
	switch {
	case e.Shape != nil:
		s := e.Shape.Text.String()
		if p := e.Shape.Placeholder; p != nil && (p.Type == "TITLE" || p.Type == "CENTERED_TITLE") && *title == "" {
			*title = s
			return
		}
		add(s)
	case e.Table != nil:
		for _, row := range e.Table.TableRows {
			var cells []string
			for _, c := range row.TableCells {
				cells = append(cells, strings.Join(strings.Fields(c.Text.String()), " "))
			}
			add("| " + strings.Join(cells, " | ") + " |")
		}
	case e.ElementGroup != nil:
		for _, c := range e.ElementGroup.Children {
			collect(c, title, lines)
		}
	}
}

// notes are a slide's speaker notes: the text of the shape its notes page
// names.
func (p page) notes() string {
	n := p.SlideProperties.NotesPage
	if n == nil {
		return ""
	}
	for _, e := range n.PageElements {
		if e.ObjectID == n.NotesProperties.SpeakerNotesObjectID && e.Shape != nil {
			return e.Shape.Text.String()
		}
	}
	return ""
}

type slideView struct {
	Number int    `json:"number"`
	ID     string `json:"id"`
	Title  string `json:"title,omitempty"`
	Text   string `json:"text,omitempty"`
	Notes  string `json:"notes,omitempty"`
}

func (a *Adapter) read(ctx context.Context, conn connectors.Connection, target string, in struct {
	PresentationID string `json:"presentation_id"`
	FromSlide      int    `json:"from_slide"`
},
) (any, error) {
	s, id, err := a.Open(conn, target, in.PresentationID)
	if err != nil {
		return nil, err
	}
	var p presentation
	if err := a.Do(ctx, s, http.MethodGet, a.API+"/"+id, nil, &p); err != nil {
		return nil, fmt.Errorf("reading the presentation: %w", err)
	}
	slides, size := []slideView{}, 0
	out := map[string]any{"id": p.PresentationID, "title": p.Title, "url": slidesURL(p.PresentationID)}
	from := max(in.FromSlide, 1)
	if from > len(p.Slides) && from > 1 {
		return nil, fmt.Errorf("the presentation has %d slides", len(p.Slides))
	}
	for i, sl := range p.Slides {
		if i+1 < from {
			continue
		}
		v := slideView{Number: i + 1, ID: sl.ObjectID, Notes: sl.notes()}
		var lines []string
		for _, e := range sl.PageElements {
			collect(e, &v.Title, &lines)
		}
		v.Text = strings.Join(lines, "\n")
		// At least one slide, however long, so reading on always moves.
		if size += len(v.Title) + len(v.Text) + len(v.Notes); size > maxText && len(slides) > 0 {
			out["truncated"] = fmt.Sprintf("only slides %d to %d of %d fit; read on with from_slide %d", from, i, len(p.Slides), i+1)
			break
		}
		slides = append(slides, v)
	}
	out["slides"] = slides
	return out, nil
}

func slidesURL(id string) string {
	return "https://docs.google.com/presentation/d/" + id + "/edit"
}

func (a *Adapter) replaceText(ctx context.Context, conn connectors.Connection, target string, in struct {
	PresentationID string   `json:"presentation_id"`
	Find           string   `json:"find"`
	Replace        string   `json:"replace"`
	MatchCase      *bool    `json:"match_case"`
	SlideIDs       []string `json:"slide_ids"`
},
) (any, error) {
	if in.Find == "" {
		return nil, apitool.Need("find", in.Find)
	}
	for _, p := range in.SlideIDs {
		if !validObjectID.MatchString(p) {
			return nil, fmt.Errorf("%q is not a slide id; read the presentation for them", web.Short(p, 60))
		}
	}
	s, id, err := a.Open(conn, target, in.PresentationID)
	if err != nil {
		return nil, err
	}
	n, err := a.ReplaceAll(ctx, s, id, in.Find, in.Replace, in.MatchCase, in.SlideIDs)
	if err != nil {
		return nil, err
	}
	return map[string]any{"id": id, "occurrences_changed": n}, nil
}

func (a *Adapter) addSlide(ctx context.Context, conn connectors.Connection, target string, in struct {
	PresentationID string `json:"presentation_id"`
	Title          string `json:"title"`
	Body           string `json:"body"`
	Position       int    `json:"position"`
},
) (any, error) {
	s, id, err := a.Open(conn, target, in.PresentationID)
	if err != nil {
		return nil, err
	}
	// Choosing the ids lets the same call fill the layout's placeholders.
	slide, title, body := newObjectID(), newObjectID(), newObjectID()
	create := map[string]any{
		"objectId":             slide,
		"slideLayoutReference": map[string]any{"predefinedLayout": "TITLE_AND_BODY"},
		"placeholderIdMappings": []any{
			map[string]any{"layoutPlaceholder": map[string]any{"type": "TITLE", "index": 0}, "objectId": title},
			map[string]any{"layoutPlaceholder": map[string]any{"type": "BODY", "index": 0}, "objectId": body},
		},
	}
	if in.Position > 0 {
		create["insertionIndex"] = in.Position - 1
	}
	requests := []any{map[string]any{"createSlide": create}}
	// The API refuses to insert empty text.
	for _, f := range [][2]string{{title, in.Title}, {body, in.Body}} {
		if t := strings.TrimSpace(f[1]); t != "" {
			requests = append(requests, map[string]any{"insertText": map[string]any{"objectId": f[0], "text": t, "insertionIndex": 0}})
		}
	}
	if err := a.BatchUpdate(ctx, s, id, requests...); err != nil {
		return nil, fmt.Errorf("adding the slide: %w", err)
	}
	return map[string]any{"id": id, "slide_id": slide, "url": slidesURL(id) + "#slide=id." + slide}, nil
}

// newObjectID is a fresh id for a page or shape, in the API's alphabet.
func newObjectID() string {
	return "keera_" + strings.ToLower(rand.Text())
}

func (a *Adapter) deleteSlide(ctx context.Context, conn connectors.Connection, target string, in struct {
	PresentationID string `json:"presentation_id"`
	SlideID        string `json:"slide_id"`
},
) (any, error) {
	if err := apitool.Need("slide_id", in.SlideID); err != nil {
		return nil, err
	}
	s, id, err := a.Open(conn, target, in.PresentationID)
	if err != nil {
		return nil, err
	}
	// deleteObject deletes a shape as readily as a slide, so the id must
	// be one of the slides.
	var p presentation
	if err := a.Do(ctx, s, http.MethodGet, a.API+"/"+id+"?fields=slides.objectId", nil, &p); err != nil {
		return nil, fmt.Errorf("reading the presentation: %w", err)
	}
	if !slices.ContainsFunc(p.Slides, func(sl page) bool { return sl.ObjectID == in.SlideID }) {
		return nil, fmt.Errorf("there is no slide %q; read the presentation for its slides' ids", web.Short(in.SlideID, 60))
	}
	if err := a.BatchUpdate(ctx, s, id, map[string]any{"deleteObject": map[string]any{"objectId": in.SlideID}}); err != nil {
		return nil, fmt.Errorf("deleting the slide: %w", err)
	}
	return map[string]any{"id": id, "deleted": in.SlideID}, nil
}

func (a *Adapter) create(ctx context.Context, conn connectors.Connection, target string, in struct {
	Title    string `json:"title"`
	Subtitle string `json:"subtitle"`
	FolderID string `json:"folder_id"`
},
) (any, error) {
	s, err := workspace.SettingsOf(conn)
	if err != nil {
		return nil, err
	}
	f, err := a.Create(ctx, s, target, in.Title, in.FolderID)
	if err != nil {
		return nil, err
	}
	// A new presentation has one slide, with empty title and subtitle
	// placeholders.
	var p presentation
	if err := a.Do(ctx, s, http.MethodGet, a.API+"/"+f.ID, nil, &p); err != nil {
		return nil, fmt.Errorf("created %s, but reading it failed: %w", f.ID, err)
	}
	if len(p.Slides) == 0 {
		return f, nil
	}
	var requests []any
	for _, e := range p.Slides[0].PageElements {
		if e.Shape == nil || e.Shape.Placeholder == nil {
			continue
		}
		var t string
		switch e.Shape.Placeholder.Type {
		case "TITLE", "CENTERED_TITLE":
			t = in.Title
		case "SUBTITLE":
			t = in.Subtitle
		}
		// The API refuses to insert empty text.
		if t = strings.TrimSpace(t); t != "" {
			requests = append(requests, map[string]any{"insertText": map[string]any{"objectId": e.ObjectID, "text": t, "insertionIndex": 0}})
		}
	}
	if len(requests) > 0 {
		if err := a.BatchUpdate(ctx, s, f.ID, requests...); err != nil {
			return nil, fmt.Errorf("created %s, but filling its title slide failed: %w", f.ID, err)
		}
	}
	return f, nil
}
