package confluence

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/bespinian/keera-agents/internal/connectors"
	"github.com/bespinian/keera-agents/internal/connectors/internal/apitool"
	"github.com/bespinian/keera-agents/internal/connectors/internal/atlassian"
	"github.com/bespinian/keera-agents/internal/connectors/internal/web"
)

func (a *Adapter) toolSet() apitool.Set {
	return apitool.Set{
		{
			Name: "search",
			Description: "Search pages and blog posts by text, or anything with CQL. " +
				"A connector limited to one space searches only that space.",
			Parameters: apitool.Schema(`{"type":"object","properties":{
				"text":{"type":"string","description":"Words to look for in pages and blog posts"},
				"cql":{"type":"string","description":"A CQL query instead, such as type = page AND title ~ \"onboarding\""},
				"limit":{"type":"integer","description":"At most this many results; default 25, up to 100"},
				"start":{"type":"integer","description":"To read on: the next_start a search with the same query returned"}}}`),
			Run: atlassian.Run(a.c, a.search),
		},
		{
			Name: "get_page",
			Description: "Read a page or blog post, with its title, version and address. " +
				"As plain text by default; in storage format to change it with update_page.",
			Parameters: apitool.Schema(`{"type":"object","properties":{
				"id":{"type":"string","description":"The page's id, a number"},
				"format":{"type":"string","enum":["text","storage"],"description":"text, the default, to read it; storage, the page's XHTML, to change it"}},"required":["id"]}`),
			Run: atlassian.Run(a.c, a.getPage),
		},
		{
			Name:        "list_spaces",
			Description: "List the spaces this connector may use.",
			Parameters: apitool.Schema(`{"type":"object","properties":{
				"limit":{"type":"integer","description":"At most this many spaces; default 25, up to 100"}}}`),
			Run: atlassian.Run(a.c, a.listSpaces),
		},
		{
			Name:        "create_page",
			Description: "Create a page.",
			Parameters: apitool.Schema(`{"type":"object","properties":{
				"space":{"type":"string","description":"The space's key; only needed when the connector may use every space"},
				"title":{"type":"string"},
				"body":{"type":"string","description":"The content in Confluence storage format, which is XHTML such as <h2>Goals</h2><p>Text</p><ul><li>Item</li></ul>. Plain text becomes paragraphs."},
				"parent_id":{"type":"string","description":"The id of the page to put it under; empty for the top of the space"}},"required":["title","body"]}`),
			Write: true,
			Run:   atlassian.Run(a.c, a.createPage),
		},
		{
			Name: "update_page",
			Description: "Replace a page's body, its title, or both. To change part of a page, read it with get_page in " +
				"storage format, change only that part, and send the whole body back with the version get_page gave, " +
				"so tables, macros and images stay.",
			Parameters: apitool.Schema(`{"type":"object","properties":{
				"id":{"type":"string","description":"The page's id"},
				"title":{"type":"string","description":"A new title; leave out to keep it"},
				"body":{"type":"string","description":"The whole new content in Confluence storage format (XHTML); leave out to keep it"},
				"version":{"type":"integer","description":"The version get_page gave. Needed with body: if someone changed the page since, nothing is changed."}},"required":["id"]}`),
			Write: true,
			Run:   atlassian.Run(a.c, a.updatePage),
		},
		{
			Name:        "comment",
			Description: "Comment on a page or blog post.",
			Parameters: apitool.Schema(`{"type":"object","properties":{
				"page_id":{"type":"string","description":"The page's id"},
				"body":{"type":"string","description":"Plain text, or Confluence storage format (XHTML)"}},"required":["page_id","body"]}`),
			Write: true,
			Run:   atlassian.Run(a.c, a.comment),
		},
	}
}

// Hit is one search result.
type Hit struct {
	ID       string `json:"id"`
	Type     string `json:"type"`
	Title    string `json:"title"`
	Space    string `json:"space,omitempty"`
	URL      string `json:"url"`
	Excerpt  string `json:"excerpt,omitempty"`
	Modified string `json:"modified,omitempty"`
}

type searchIn struct {
	Text  string `json:"text"`
	CQL   string `json:"cql"`
	Limit int    `json:"limit"`
	Start int    `json:"start"`
}

// highlight is how the search marks the words found.
var highlight = strings.NewReplacer("@@@hl@@@", "", "@@@endhl@@@", "")

func (a *Adapter) search(ctx context.Context, s atlassian.Site, target string, in searchIn) (any, error) {
	query := strings.TrimSpace(in.CQL)
	if text := strings.TrimSpace(in.Text); text != "" {
		if query != "" {
			return nil, errors.New("give text or cql, not both")
		}
		// siteSearch ranks like Cloud's search box; Data Center has only text.
		field := "text"
		if s.Cloud() {
			field = "siteSearch"
		}
		query = "type in (page, blogpost) AND " + field + " ~ " + atlassian.Quote(text)
	}
	if query == "" {
		return nil, errors.New("give text or cql")
	}
	clause := ""
	if target != connectors.AnyTarget {
		clause = "space = " + atlassian.Quote(target)
	}
	cql, err := atlassian.Scope(clause, query, "")
	if err != nil {
		return nil, err
	}
	q := url.Values{
		"cql":    {cql},
		"limit":  {strconv.Itoa(apitool.Limit(in.Limit, 25, 100))},
		"expand": {"content.space"},
	}
	if in.Start < 0 {
		return nil, errors.New("start is how many results to skip, from 0")
	}
	if in.Start > 0 {
		q.Set("start", strconv.Itoa(in.Start))
	}
	var res struct {
		Results []struct {
			Content *struct {
				ID    string `json:"id"`
				Type  string `json:"type"`
				Space *space `json:"space"`
			} `json:"content"`
			Title        string `json:"title"`
			Excerpt      string `json:"excerpt"`
			URL          string `json:"url"`
			LastModified string `json:"lastModified"`
		} `json:"results"`
		TotalSize int `json:"totalSize"`
	}
	if err := a.call(ctx, s, http.MethodGet, web.WithQuery("/search", q), nil, &res); err != nil {
		return nil, err
	}
	out := []Hit{}
	for _, r := range res.Results {
		// Spaces and people come up in searches too; agents read content.
		if r.Content == nil || r.Content.ID == "" {
			continue
		}
		h := Hit{
			ID: r.Content.ID, Type: r.Content.Type, URL: base(s) + r.URL, Modified: r.LastModified,
			Title:   highlight.Replace(r.Title),
			Excerpt: web.Cut(strings.Join(strings.Fields(html.UnescapeString(highlight.Replace(r.Excerpt))), " "), 500, "…"),
		}
		if r.Content.Space != nil {
			h.Space = r.Content.Space.Key
		}
		if target != connectors.AnyTarget && h.Space != "" && !strings.EqualFold(h.Space, target) {
			continue
		}
		out = append(out, h)
	}
	result := map[string]any{"results": out, "more": false}
	if next := in.Start + len(res.Results); res.TotalSize > next {
		result["more"], result["next_start"] = true, next
	}
	return result, nil
}

// Page is a page in full.
type Page struct {
	ID        string `json:"id"`
	Type      string `json:"type"`
	Title     string `json:"title"`
	Space     string `json:"space"`
	Version   int    `json:"version"`
	Updated   string `json:"updated,omitempty"`
	UpdatedBy string `json:"updated_by,omitempty"`
	URL       string `json:"url"`
	Body      string `json:"body"`
}

type getIn struct {
	ID     string `json:"id"`
	Format string `json:"format"`
}

func (a *Adapter) getPage(ctx context.Context, s atlassian.Site, target string, in getIn) (any, error) {
	format := cmp.Or(strings.TrimSpace(in.Format), "text")
	if format != "text" && format != "storage" {
		return nil, fmt.Errorf("format is text or storage, not %q", web.Short(format, 40))
	}
	c, err := a.page(ctx, s, target, in.ID, "version,body.storage")
	if err != nil {
		return nil, err
	}
	body := web.Cut(a.names(ctx, s, plainText(c.Body.Storage.Value)), maxBody, atlassian.More)
	if format == "storage" {
		// Cut XHTML sent back whole would lose the rest of the page.
		if len(c.Body.Storage.Value) > maxBody {
			return nil, fmt.Errorf("the page is too long to change here: its storage format has more than %d characters", maxBody)
		}
		body = c.Body.Storage.Value
	}
	return Page{
		ID: c.ID, Type: c.Type, Title: c.Title, Space: c.Space.Key, Version: c.Version.Number,
		Updated: c.Version.When, UpdatedBy: c.Version.By.DisplayName, URL: base(s) + c.Links.WebUI,
		Body: body,
	}, nil
}

// maxNames bounds the people one page's mentions are looked up for.
const maxNames = 20

// names puts people's names in place of the account ids plainText marked.
// Someone who cannot be looked up stays "user".
func (a *Adapter) names(ctx context.Context, s atlassian.Site, text string) string {
	found := map[string]string{}
	return mentioned.ReplaceAllStringFunc(text, func(m string) string {
		id := mentioned.FindStringSubmatch(m)[1]
		if name, ok := found[id]; ok {
			return name
		}
		name := "user"
		if len(found) < maxNames {
			var u struct {
				DisplayName string `json:"displayName"`
			}
			if a.call(ctx, s, http.MethodGet, web.WithQuery("/user", url.Values{"accountId": {id}}), nil, &u) == nil && u.DisplayName != "" {
				name = u.DisplayName
			}
		}
		found[id] = name
		return name
	})
}

// Space is a space in a list.
type Space struct {
	Key  string `json:"key"`
	Name string `json:"name"`
	Type string `json:"type,omitempty"`
	URL  string `json:"url,omitempty"`
}

func (sp space) view(s atlassian.Site) Space {
	return Space{Key: sp.Key, Name: sp.Name, Type: sp.Type, URL: base(s) + sp.Links.WebUI}
}

type listIn struct {
	Limit int `json:"limit"`
}

func (a *Adapter) listSpaces(ctx context.Context, s atlassian.Site, target string, in listIn) (any, error) {
	if target != connectors.AnyTarget {
		sp, err := a.space(ctx, s, target)
		if err != nil {
			return nil, err
		}
		return []Space{sp.view(s)}, nil
	}
	var res struct {
		Results []space `json:"results"`
	}
	q := url.Values{"limit": {strconv.Itoa(apitool.Limit(in.Limit, 25, 100))}}
	if err := a.call(ctx, s, http.MethodGet, web.WithQuery("/space", q), nil, &res); err != nil {
		return nil, err
	}
	out := []Space{}
	for _, sp := range res.Results {
		out = append(out, sp.view(s))
	}
	return out, nil
}

// storage returns body in storage format. Plain text, which models often
// write for a comment, becomes paragraphs instead of failing to parse.
func storage(body string) map[string]any {
	if !strings.Contains(body, "<") {
		var ps []string
		for p := range strings.SplitSeq(strings.TrimSpace(body), "\n\n") {
			ps = append(ps, "<p>"+strings.ReplaceAll(html.EscapeString(strings.TrimSpace(p)), "\n", "<br/>")+"</p>")
		}
		body = strings.Join(ps, "")
	}
	return map[string]any{"storage": map[string]string{"value": body, "representation": "storage"}}
}

// written is what the write tools return.
type written struct {
	ID      string `json:"id"`
	Title   string `json:"title,omitempty"`
	Version int    `json:"version,omitempty"`
	URL     string `json:"url,omitempty"`
}

func (c content) written(s atlassian.Site) written {
	w := written{ID: c.ID, Title: c.Title, Version: c.Version.Number}
	if c.Links.WebUI != "" {
		w.URL = base(s) + c.Links.WebUI
	}
	return w
}

type createIn struct {
	Space    string `json:"space"`
	Title    string `json:"title"`
	Body     string `json:"body"`
	ParentID string `json:"parent_id"`
}

func (a *Adapter) createPage(ctx context.Context, s atlassian.Site, target string, in createIn) (any, error) {
	key, err := spaceFor(target, in.Space)
	if err != nil {
		return nil, err
	}
	if err := apitool.Need("title", in.Title); err != nil {
		return nil, err
	}
	page := map[string]any{
		"type":  "page",
		"title": strings.TrimSpace(in.Title),
		"space": map[string]string{"key": key},
		"body":  storage(in.Body),
	}
	if strings.TrimSpace(in.ParentID) != "" {
		// Checked against the page's space, too, when the binding is to
		// every space, so the error says why.
		parent, err := a.page(ctx, s, key, in.ParentID, "")
		if err != nil {
			return nil, err
		}
		page["ancestors"] = []map[string]string{{"id": parent.ID}}
	}
	var c content
	if err := a.call(ctx, s, http.MethodPost, "/content", page, &c); err != nil {
		return nil, err
	}
	return c.written(s), nil
}

type updateIn struct {
	ID      string  `json:"id"`
	Title   *string `json:"title"`
	Body    *string `json:"body"`
	Version int     `json:"version"`
}

func (a *Adapter) updatePage(ctx context.Context, s atlassian.Site, target string, in updateIn) (any, error) {
	if in.Title == nil && in.Body == nil {
		return nil, errors.New("give a new title, body or both")
	}
	cur, err := a.page(ctx, s, target, in.ID, "version,body.storage")
	if err != nil {
		return nil, err
	}
	title, body := cur.Title, cur.Body.Storage.Value
	if in.Title != nil {
		if err := apitool.Need("title", *in.Title); err != nil {
			return nil, err
		}
		title = strings.TrimSpace(*in.Title)
	}
	if in.Body != nil {
		// A body made from an older read would undo what others changed
		// since.
		switch {
		case in.Version == 0:
			return nil, errors.New("give the version get_page gave with the body")
		case in.Version != cur.Version.Number:
			return nil, fmt.Errorf("the page changed since version %d and is now at %d; read it again with get_page", in.Version, cur.Version.Number)
		}
		body = *in.Body
	}
	var c content
	err = a.call(ctx, s, http.MethodPut, "/content/"+cur.ID, map[string]any{
		"id":      cur.ID,
		"type":    cur.Type,
		"title":   title,
		"space":   map[string]string{"key": cur.Space.Key},
		"version": map[string]int{"number": cur.Version.Number + 1},
		"body":    storage(body),
	}, &c)
	if err != nil {
		return nil, err
	}
	return c.written(s), nil
}

type commentIn struct {
	PageID string `json:"page_id"`
	Body   string `json:"body"`
}

func (a *Adapter) comment(ctx context.Context, s atlassian.Site, target string, in commentIn) (any, error) {
	if err := apitool.Need("body", in.Body); err != nil {
		return nil, err
	}
	page, err := a.page(ctx, s, target, in.PageID, "")
	if err != nil {
		return nil, err
	}
	var c content
	err = a.call(ctx, s, http.MethodPost, "/content", map[string]any{
		"type":      "comment",
		"container": map[string]string{"id": page.ID, "type": page.Type},
		"body":      storage(in.Body),
	}, &c)
	if err != nil {
		return nil, err
	}
	return map[string]string{"id": c.ID, "page_id": page.ID}, nil
}
