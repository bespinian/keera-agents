// Package gdocs lets agents find, read and write Google Docs as a service
// account, as a user of the domain through domain-wide delegation, or as
// each person who signs in with their own account.
//
// Endpoints:
//   - "token": Google's token endpoint, default https://oauth2.googleapis.com/token
//   - "auth": where people sign in, default https://accounts.google.com/o/oauth2/v2/auth
//   - "drive": the base of the Drive API, default https://www.googleapis.com
//   - "docs": the base of the Docs API, default https://docs.googleapis.com
package gdocs

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/bespinian/keera-agents/internal/connectors"
	"github.com/bespinian/keera-agents/internal/connectors/internal/apitool"
	"github.com/bespinian/keera-agents/internal/connectors/internal/web"
	"github.com/bespinian/keera-agents/internal/connectors/internal/workspace"
)

const (
	scope    = "https://www.googleapis.com/auth/documents"
	mimeType = "application/vnd.google-apps.document"
	// maxText bounds what read returns, so a long document does not fill
	// the model's context, and fits in the 64 KiB a tool may answer.
	maxText = 50_000
)

// markdown says what the text a tool writes may hold.
const markdown = "Markdown: each line becomes a paragraph; # to ###### start headings, - and 1. list items, " +
	"nested by two spaces; **bold**, *italic*, `code` and [links](https://...) work within a line."

type Adapter struct {
	workspace.Files
	apitool.Set
	workspace.Accounts
}

func New(opts connectors.Options) *Adapter {
	a := &Adapter{
		Files: workspace.Files{
			Client:   workspace.NewClient(opts, scope, workspace.DriveMetadata, workspace.DriveFile),
			MimeType: mimeType, Noun: "document", Arg: "document_id",
			API: web.Endpoint(opts, "docs", "https://docs.googleapis.com") + "/v1/documents",
		},
	}
	a.Set = apitool.Set{
		a.FindTool(),
		{
			Name: "read",
			Description: "Read a Google Doc as text: headings start with #, list items with - or 1., " +
				"and table rows are written | cell | cell |.",
			Parameters: apitool.Schema(`{"type":"object","properties":{
				"document_id":{"type":"string","description":"The document's id or link. Optional when the connector is bound to one document."},
				"part":{"type":"integer","description":"For a long document, which says it has parts: the part to read, from 1."}}}`),
			Run: apitool.Typed(a.read),
		},
		{
			Name:        "append",
			Description: "Add text at the end of a Google Doc, as new paragraphs: of its first tab, or of the tab named.",
			Parameters: apitool.Schema(`{"type":"object","properties":{
				"document_id":{"type":"string","description":"The document's id or link. Optional when the connector is bound to one document."},
				"tab":{"type":"string","description":"The tab's title, as read shows it. The first tab unless given."},
				"text":{"type":"string","description":"` + markdown + `"}},
				"required":["text"]}`),
			Write: true,
			Run:   apitool.Typed(a.append),
		},
		{
			Name:        "replace_text",
			Description: "Replace every occurrence of a text in a Google Doc, and say how many were changed.",
			Parameters: apitool.Schema(`{"type":"object","properties":{
				"document_id":{"type":"string","description":"The document's id or link. Optional when the connector is bound to one document."},
				"find":{"type":"string","description":"The text to find."},
				"replace":{"type":"string","description":"What to put in its place. Empty deletes it."},
				"match_case":{"type":"boolean","description":"Match upper and lower case exactly. True by default."}},
				"required":["find","replace"]}`),
			Write: true,
			Run:   apitool.Typed(a.replaceText),
		},
		{
			Name: "create",
			Description: "Create a Google Doc, in the My Drive of the user the connector acts as. Only for a connector bound to every document. " +
				"A service account on its own has no Drive storage, so it cannot create one.",
			Parameters: apitool.Schema(`{"type":"object","properties":{
				"title":{"type":"string"},
				"text":{"type":"string","description":"Optional: the document's first text. ` + markdown + `"},
				"folder_id":{"type":"string","description":"Optional: the id or link of a folder this connector created. Empty for My Drive."}},
				"required":["title"]}`),
			Write: true,
			Run:   apitool.Typed(a.create),
		},
	}
	a.Accounts = workspace.NewAccounts(a.Client, "Google Docs API and the Google Drive API")
	return a
}

func (a *Adapter) Descriptor() connectors.Descriptor {
	return connectors.Descriptor{
		Kind:     connectors.GoogleDocs,
		Label:    "Google Docs",
		Vendor:   "Google",
		Category: "Documents",
		Summary:  "Agents find, read and write Google Docs: add text with headings and lists, replace text and create documents.",
		Fields:   workspace.Fields("Google Docs API"),
		Setup: workspace.Setup("Google Docs API and the Google Drive API",
			"the documents, or a folder holding them, as Editor for agents that write,",
			"A service account has no storage of its own, so agents can then change documents but not create new ones.",
			scope, workspace.DriveMetadata, workspace.DriveFile),
		TargetLabel: "Document",
		TargetHelp:  "A document's link or ID, or * for every document the connector can see.",
		AnyTarget:   true,
	}
}

type docView struct {
	ID        string `json:"id"`
	Title     string `json:"title"`
	URL       string `json:"url"`
	Text      string `json:"text"`
	Truncated bool   `json:"truncated,omitempty"`
	// Part and Parts say which part of a long document this is.
	Part  int `json:"part,omitempty"`
	Parts int `json:"parts,omitempty"`
}

func (a *Adapter) read(ctx context.Context, conn connectors.Connection, target string, in struct {
	DocumentID string `json:"document_id"`
	Part       int    `json:"part"`
},
) (any, error) {
	s, id, err := a.Open(conn, target, in.DocumentID)
	if err != nil {
		return nil, err
	}
	// Without suggestions, the text is what the document says now; with
	// them, a suggested change reads as both the old and the new words.
	var d document
	if err := a.Do(ctx, s, http.MethodGet, a.API+"/"+id+"?includeTabsContent=true&suggestionsViewMode=PREVIEW_WITHOUT_SUGGESTIONS", nil, &d); err != nil {
		return nil, fmt.Errorf("reading the document: %w", err)
	}
	parts := split(d.text(), maxText)
	n := max(in.Part, 1)
	if n > len(parts) {
		return nil, fmt.Errorf("the document has %d parts", len(parts))
	}
	v := docView{ID: d.DocumentID, Title: d.Title, URL: docURL(d.DocumentID), Text: parts[n-1], Truncated: n < len(parts)}
	if len(parts) > 1 {
		v.Part, v.Parts = n, len(parts)
	}
	return v, nil
}

// split cuts text into parts of at most size bytes, at a line's end where
// one is near, and never inside a character.
func split(text string, size int) []string {
	var parts []string
	for len(text) > size {
		cut := strings.LastIndexByte(text[:size], '\n') + 1
		if cut < size/2 {
			cut = size
			for !utf8.RuneStart(text[cut]) {
				cut--
			}
		}
		parts = append(parts, text[:cut])
		text = text[cut:]
	}
	return append(parts, text)
}

func docURL(id string) string {
	return "https://docs.google.com/document/d/" + id + "/edit"
}

func (a *Adapter) append(ctx context.Context, conn connectors.Connection, target string, in struct {
	DocumentID string `json:"document_id"`
	Tab        string `json:"tab"`
	Text       string `json:"text"`
},
) (any, error) {
	if err := apitool.Need("text", in.Text); err != nil {
		return nil, err
	}
	s, id, err := a.Open(conn, target, in.DocumentID)
	if err != nil {
		return nil, err
	}
	var d struct {
		RevisionID string `json:"revisionId"`
		Body       body   `json:"body"`
		Tabs       []tab  `json:"tabs"`
	}
	fields := "revisionId,body.content.endIndex"
	if in.Tab != "" {
		fields = "revisionId,tabs"
	}
	if err := a.Do(ctx, s, http.MethodGet, a.API+"/"+id+"?includeTabsContent="+strconv.FormatBool(in.Tab != "")+"&fields="+fields, nil, &d); err != nil {
		return nil, fmt.Errorf("reading the document: %w", err)
	}
	content, tabID := d.Body.Content, ""
	if in.Tab != "" {
		t, ok := findTab(d.Tabs, in.Tab)
		if !ok {
			return nil, fmt.Errorf("the document has no tab %q; read shows its tabs", web.Short(in.Tab, 80))
		}
		content, tabID = t.DocumentTab.Body.Content, t.TabProperties.TabID
	}
	// The body ends in its last paragraph's newline. Text goes before it,
	// after a newline that starts a paragraph of its own, unless the body
	// is that one empty paragraph.
	end, lead := 1, ""
	if n := len(content); n > 0 && content[n-1].EndIndex > 2 {
		end, lead = content[n-1].EndIndex-1, "\n"
	}
	reqs := requests(end, lead, parse(strings.TrimRight(in.Text, "\n")))
	if tabID != "" {
		reqs = inTab(reqs, tabID)
	}
	if err := a.write(ctx, s, id, d.RevisionID, reqs); err != nil {
		return nil, fmt.Errorf("adding the text: %w", err)
	}
	return map[string]any{"id": id, "url": docURL(id), "appended": true}, nil
}

// write changes a document with requests. With a revision, the change
// fails if someone changed the document since, as its indexes would be off.
func (a *Adapter) write(ctx context.Context, s workspace.Settings, id, revision string, requests []any) error {
	body := map[string]any{"requests": requests}
	if revision != "" {
		body["writeControl"] = map[string]any{"requiredRevisionId": revision}
	}
	return a.Do(ctx, s, http.MethodPost, a.API+"/"+id+":batchUpdate", body, nil)
}

func (a *Adapter) replaceText(ctx context.Context, conn connectors.Connection, target string, in struct {
	DocumentID string `json:"document_id"`
	Find       string `json:"find"`
	Replace    string `json:"replace"`
	MatchCase  *bool  `json:"match_case"`
},
) (any, error) {
	if in.Find == "" {
		return nil, apitool.Need("find", in.Find)
	}
	s, id, err := a.Open(conn, target, in.DocumentID)
	if err != nil {
		return nil, err
	}
	n, err := a.ReplaceAll(ctx, s, id, in.Find, in.Replace, in.MatchCase, nil)
	if err != nil {
		return nil, err
	}
	return map[string]any{"id": id, "occurrences_changed": n}, nil
}

func (a *Adapter) create(ctx context.Context, conn connectors.Connection, target string, in struct {
	Title    string `json:"title"`
	Text     string `json:"text"`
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
	if text := strings.Trim(in.Text, "\n"); text != "" {
		if err := a.write(ctx, s, f.ID, "", requests(1, "", parse(text))); err != nil {
			return nil, fmt.Errorf("created %s, but adding its text failed: %w", f.ID, err)
		}
	}
	return f, nil
}
