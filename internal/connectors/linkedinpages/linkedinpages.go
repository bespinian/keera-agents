// Package linkedinpages lets agents work on a LinkedIn company page: post
// as the page, read its posts and their comments, reply as the page, and see
// its followers and reach. It needs LinkedIn's Community Management API,
// which LinkedIn grants each business's app after a review. A binding names
// one page, which the person signed in, or the token's owner, must be an
// admin of.
//
// Endpoints are those of package internal/linkedin.
package linkedinpages

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/bespinian/keera-agents/internal/connectors"
	"github.com/bespinian/keera-agents/internal/connectors/internal/apitool"
	li "github.com/bespinian/keera-agents/internal/connectors/internal/linkedin"
	"github.com/bespinian/keera-agents/internal/connectors/internal/web"
)

// maxComment is the most a comment's text may hold.
const maxComment = 1250

var (
	validID      = regexp.MustCompile(`^[0-9]{1,20}$`)
	validVanity  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,99}$`)
	validComment = regexp.MustCompile(`^urn:li:comment:\(urn:li:(activity|share|ugcPost):[0-9]{1,25},[0-9]{1,25}\)$`)
)

// app is the steps that make the LinkedIn app.
var app = []string{
	"In the [LinkedIn Developer Portal](https://www.linkedin.com/developers/apps), create an app for your company page, " +
		"and have a super admin of the page verify it.",
	"Under **Products**, request the **Community Management API**. It must be the app's only product, " +
		"and LinkedIn reviews the request before the app may use it.",
}

type Adapter struct {
	c *li.Client
	apitool.Set
	*li.Accounts
}

func New(opts connectors.Options) *Adapter {
	a := &Adapter{c: li.New(opts, "r_basicprofile", "r_organization_social", "w_organization_social", "rw_organization_admin")}
	// A page's analysts may be connected, to read, but not post.
	a.c.Forbidden = "To post, comment or delete as the page, whoever signed in must be its super admin or content admin"
	a.Set = a.toolSet()
	a.Accounts = a.c.Accounts(app, "To add the connector to an agent with a page, they must be its super admin or content admin.", a.who)
	return a
}

func (a *Adapter) Descriptor() connectors.Descriptor {
	return connectors.Descriptor{
		Kind:        connectors.LinkedInPages,
		Label:       "LinkedIn Pages",
		Vendor:      "LinkedIn",
		Category:    "Social",
		Summary:     "Agents post as a company page, read its posts and comments, reply as the page, and see its followers and reach.",
		Fields:      []connectors.Field{li.TokenField()},
		Setup:       a.c.Setup(app, "a super admin or content admin of the page"),
		TargetLabel: "Company page",
		TargetHelp:  "The page's address, such as https://www.linkedin.com/company/acme, or its ID.",
	}
}

func (a *Adapter) who(ctx context.Context, _ connectors.Connection, access string) (string, error) {
	var me struct {
		First string `json:"localizedFirstName"`
		Last  string `json:"localizedLastName"`
	}
	_, err := a.c.Call(ctx, connectors.Connection{PerUser: true, Token: access}, http.MethodGet, "/v2/me", nil, &me)
	return strings.TrimSpace(me.First + " " + me.Last), err
}

func (a *Adapter) Check(ctx context.Context, conn connectors.Connection) error {
	_, err := a.pages(ctx, conn)
	return err
}

// pages are the ids of the pages the token's owner has a role on.
func (a *Adapter) pages(ctx context.Context, conn connectors.Connection) (map[string]bool, error) {
	var r struct {
		Elements []struct {
			Organization string `json:"organization"`
			// The older name of the same field.
			Target string `json:"organizationalTarget"`
		} `json:"elements"`
	}
	q := url.Values{"q": {"roleAssignee"}, "state": {"APPROVED"}, "count": {"100"}}
	if err := a.c.Find(ctx, conn, "/rest/organizationAcls", q, &r); err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for _, e := range r.Elements {
		if id, ok := strings.CutPrefix(cmp.Or(e.Organization, e.Target), "urn:li:organization:"); ok {
			out[id] = true
		}
	}
	return out, nil
}

// Target finds the page a binding names, by its address, vanity name or id,
// and checks the token's owner has a role on it.
func (a *Adapter) Target(ctx context.Context, conn connectors.Connection, target string) (string, error) {
	id, vanity, err := pageOf(target)
	if err != nil {
		return "", err
	}
	if vanity != "" {
		var r struct {
			Elements []struct {
				ID json.Number `json:"id"`
			} `json:"elements"`
		}
		err := a.c.Find(ctx, conn, "/rest/organizations", url.Values{"q": {"vanityName"}, "vanityName": {vanity}}, &r)
		if err != nil {
			return "", err
		}
		if len(r.Elements) == 0 || !validID.MatchString(r.Elements[0].ID.String()) {
			return "", fmt.Errorf("LinkedIn has no company page called %s", vanity)
		}
		id = r.Elements[0].ID.String()
	}
	mine, err := a.pages(ctx, conn)
	if err != nil {
		return "", err
	}
	if !mine[id] {
		return "", fmt.Errorf("%s is not an admin of the company page %s; "+
			"a super admin can give them a role under the page's Settings → Manage admins", conn.Who("the token's owner"), id)
	}
	return id, nil
}

// pageOf reads a page's id or vanity name from what people paste: an
// address, a URN, an id or a vanity name.
func pageOf(s string) (id, vanity string, err error) {
	s = strings.TrimSpace(s)
	if rest, ok := strings.CutPrefix(s, "urn:li:organization:"); ok {
		s = rest
	} else if u, perr := url.Parse(s); perr == nil && u.Host != "" {
		parts := strings.Split(strings.Trim(u.Path, "/"), "/")
		if !strings.HasSuffix(u.Hostname(), "linkedin.com") || len(parts) < 2 || parts[0] != "company" {
			return "", "", errors.New("give the page's address, such as https://www.linkedin.com/company/acme")
		}
		s = parts[1]
	}
	switch {
	case validID.MatchString(s):
		return s, "", nil
	case validVanity.MatchString(s):
		return "", s, nil
	}
	return "", "", fmt.Errorf("%q is not a LinkedIn company page", web.Short(s, 60))
}

// page is the URN of the binding's page.
func page(target string) (string, error) {
	if !validID.MatchString(target) {
		return "", errors.New("no company page is named; add the connector to the agent with one")
	}
	return "urn:li:organization:" + target, nil
}

const postArg = `"post": {"type": "string", "description": "The post's id, such as urn:li:share:7123, as list_posts returns it, or its address."}`

const pageArgs = `"limit": {"type": "integer", "minimum": 1, "maximum": 100, "description": "How many, 10 by default."},
	"start": {"type": "integer", "minimum": 0, "description": "The next value of an earlier call, for the following page."}`

func (a *Adapter) toolSet() apitool.Set {
	return apitool.Set{
		{
			Name:        "get_page",
			Description: "Read the company page: its name, address, website and description.",
			Parameters:  apitool.Schema(`{"type": "object", "properties": {}}`),
			Run:         apitool.Typed(a.getPage),
		},
		{
			Name:        "page_stats",
			Description: "See the page's followers, and the reach and engagement of all its posts: impressions, clicks, likes, comments and shares.",
			Parameters:  apitool.Schema(`{"type": "object", "properties": {}}`),
			Run:         apitool.Typed(a.pageStats),
		},
		{
			Name:        "list_posts",
			Description: "List the page's posts, newest change first.",
			Parameters:  apitool.Schema(`{"type": "object", "properties": {` + pageArgs + `}}`),
			Run:         apitool.Typed(a.listPosts),
		},
		{
			Name: "create_post",
			Description: "Post as the page, at once and for everyone to see. Plain text; #hashtags work. " +
				"With a link or an image from your workspace, not both. Returns the post's id and address.",
			Parameters: apitool.Schema(`{"type": "object", "properties": {
				"text": {"type": "string", "description": "The post, at most 3000 characters."},
				"link": {"type": "string", "description": "A web page to share with the post."},
				"link_title": {"type": "string", "description": "The link's title, shown under the post."},
				"link_description": {"type": "string", "description": "A line about the link."},
				` + li.ImageParams + `
			}, "required": ["text"]}`),
			Write: true,
			Files: "image",
			Run:   apitool.Typed(a.createPost),
		},
		{
			Name:        "delete_post",
			Description: "Delete one of the page's posts.",
			Parameters:  apitool.Schema(`{"type": "object", "properties": {` + postArg + `}, "required": ["post"]}`),
			Write:       true,
			Run:         apitool.Typed(a.deletePost),
		},
		{
			Name:        "list_comments",
			Description: "List the comments on one of the page's posts, oldest first, with the id to reply to each.",
			Parameters:  apitool.Schema(`{"type": "object", "properties": {` + postArg + `, ` + pageArgs + `}, "required": ["post"]}`),
			Run:         apitool.Typed(a.listComments),
		},
		{
			Name:        "comment",
			Description: "Comment as the page on one of its posts, or reply to a comment there.",
			Parameters: apitool.Schema(`{"type": "object", "properties": {` + postArg + `,
				"text": {"type": "string", "description": "The comment, at most 1250 characters."},
				"reply_to": {"type": "string", "description": "The id of the comment to reply to, as list_comments returns it. Empty comments on the post."}
			}, "required": ["post", "text"]}`),
			Write: true,
			Run:   apitool.Typed(a.comment),
		},
	}
}

// Page is the company page.
type Page struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	WebURL      string `json:"web_url,omitempty"`
	Website     string `json:"website,omitempty"`
	Description string `json:"description,omitempty"`
}

func (a *Adapter) getPage(ctx context.Context, conn connectors.Connection, target string, _ struct{}) (any, error) {
	if _, err := page(target); err != nil {
		return nil, err
	}
	var o struct {
		Name        string `json:"localizedName"`
		Vanity      string `json:"vanityName"`
		Website     string `json:"localizedWebsite"`
		Description string `json:"localizedDescription"`
	}
	if _, err := a.c.Call(ctx, conn, http.MethodGet, "/rest/organizations/"+target, nil, &o); err != nil {
		return nil, err
	}
	out := Page{ID: target, Name: o.Name, Website: o.Website, Description: web.Cut(o.Description, 2000, "…")}
	if o.Vanity != "" {
		out.WebURL = "https://www.linkedin.com/company/" + o.Vanity + "/"
	}
	return out, nil
}

// Stats are the page's followers, and the totals of all its posts.
type Stats struct {
	Followers         int64   `json:"followers"`
	Impressions       int64   `json:"impressions"`
	UniqueImpressions int64   `json:"unique_impressions"`
	Clicks            int64   `json:"clicks"`
	Likes             int64   `json:"likes"`
	Comments          int64   `json:"comments"`
	Shares            int64   `json:"shares"`
	Engagement        float64 `json:"engagement"`
}

func (a *Adapter) pageStats(ctx context.Context, conn connectors.Connection, target string, _ struct{}) (any, error) {
	org, err := page(target)
	if err != nil {
		return nil, err
	}
	var size struct {
		Followers int64 `json:"firstDegreeSize"`
	}
	path := "/rest/networkSizes/" + li.Escape(org) + "?edgeType=COMPANY_FOLLOWED_BY_MEMBER"
	if _, err := a.c.Call(ctx, conn, http.MethodGet, path, nil, &size); err != nil {
		return nil, err
	}
	var r struct {
		Elements []struct {
			Total struct {
				Impressions       int64   `json:"impressionCount"`
				UniqueImpressions int64   `json:"uniqueImpressionsCount"`
				Clicks            int64   `json:"clickCount"`
				Likes             int64   `json:"likeCount"`
				Comments          int64   `json:"commentCount"`
				Shares            int64   `json:"shareCount"`
				Engagement        float64 `json:"engagement"`
			} `json:"totalShareStatistics"`
		} `json:"elements"`
	}
	q := url.Values{"q": {"organizationalEntity"}, "organizationalEntity": {org}}
	if err := a.c.Find(ctx, conn, "/rest/organizationalEntityShareStatistics", q, &r); err != nil {
		return nil, err
	}
	out := Stats{Followers: size.Followers}
	if len(r.Elements) > 0 {
		t := r.Elements[0].Total
		out.Impressions, out.UniqueImpressions, out.Clicks = t.Impressions, t.UniqueImpressions, t.Clicks
		out.Likes, out.Comments, out.Shares, out.Engagement = t.Likes, t.Comments, t.Shares, t.Engagement
	}
	return out, nil
}

// Post is one of the page's posts.
type Post struct {
	ID        string    `json:"id"`
	Text      string    `json:"text,omitempty"`
	Link      string    `json:"link,omitempty"`
	State     string    `json:"state,omitempty"`
	Published time.Time `json:"published,omitzero"`
	Modified  time.Time `json:"modified,omitzero"`
	WebURL    string    `json:"web_url"`
}

// Posts is one page of posts. Next asks for the following page, as start.
type Posts struct {
	Posts []Post `json:"posts"`
	Next  int    `json:"next,omitempty"`
}

type post struct {
	ID         string `json:"id"`
	Author     string `json:"author"`
	Commentary string `json:"commentary"`
	State      string `json:"lifecycleState"`
	Published  int64  `json:"publishedAt"`
	Modified   int64  `json:"lastModifiedAt"`
	Content    struct {
		Article *struct {
			Source string `json:"source"`
		} `json:"article"`
	} `json:"content"`
}

func millis(ms int64) time.Time {
	if ms <= 0 {
		return time.Time{}
	}
	return time.UnixMilli(ms).UTC()
}

func (p post) view() Post {
	out := Post{
		ID: p.ID, Text: li.Plain(p.Commentary), State: p.State,
		Published: millis(p.Published), Modified: millis(p.Modified), WebURL: li.PostURL(p.ID),
	}
	if p.Content.Article != nil {
		out.Link = p.Content.Article.Source
	}
	return out
}

type paging struct {
	Limit int `json:"limit"`
	Start int `json:"start"`
}

func (p paging) count() int { return apitool.Limit(p.Limit, 10, 100) }

func (p paging) start() int { return max(p.Start, 0) }

func (p paging) query() url.Values {
	return url.Values{"count": {strconv.Itoa(p.count())}, "start": {strconv.Itoa(p.start())}}
}

// next is the start of the following page, or 0 when this one was the last.
func (p paging) next(got int) int {
	if got < p.count() {
		return 0
	}
	return p.start() + got
}

func (a *Adapter) listPosts(ctx context.Context, conn connectors.Connection, target string, in paging) (any, error) {
	org, err := page(target)
	if err != nil {
		return nil, err
	}
	q := in.query()
	q.Set("q", "author")
	q.Set("author", org)
	q.Set("sortBy", "LAST_MODIFIED")
	var r struct {
		Elements []post `json:"elements"`
	}
	if err := a.c.Find(ctx, conn, "/rest/posts", q, &r); err != nil {
		return nil, err
	}
	out := Posts{Posts: []Post{}, Next: in.next(len(r.Elements))}
	for _, p := range r.Elements {
		out.Posts = append(out.Posts, p.view())
	}
	return out, nil
}

func (a *Adapter) createPost(ctx context.Context, conn connectors.Connection, target string, in struct {
	Text string `json:"text"`
	li.Link
	li.Image
},
) (any, error) {
	org, err := page(target)
	if err != nil {
		return nil, err
	}
	text, err := li.Text(in.Text, li.MaxText)
	if err != nil {
		return nil, err
	}
	if err := in.Check(); err != nil {
		return nil, err
	}
	img, err := in.One()
	if err != nil {
		return nil, err
	}
	if img != nil && in.URL != "" {
		return nil, errors.New("a post takes a link or an image, not both")
	}
	body := map[string]any{
		"author":     org,
		"commentary": li.Little(text),
		"visibility": "PUBLIC",
		"distribution": map[string]any{
			"feedDistribution": "MAIN_FEED", "targetEntities": []any{}, "thirdPartyDistributionChannels": []any{},
		},
		"lifecycleState":            "PUBLISHED",
		"isReshareDisabledByAuthor": false,
	}
	if in.URL != "" {
		article := map[string]string{"source": in.URL}
		if in.Title != "" {
			article["title"] = in.Title
		}
		if in.Description != "" {
			article["description"] = in.Description
		}
		body["content"] = map[string]any{"article": article}
	}
	if img != nil {
		urn, err := a.c.UploadImage(ctx, conn, org, *img)
		if err != nil {
			return nil, err
		}
		media := map[string]string{"id": urn}
		if alt := strings.TrimSpace(in.Alt); alt != "" {
			media["altText"] = alt
		}
		body["content"] = map[string]any{"media": media}
	}
	id, err := a.c.Call(ctx, conn, http.MethodPost, "/rest/posts", body, nil)
	if err != nil {
		return nil, err
	}
	if id == "" {
		return nil, errors.New("LinkedIn took the post but did not say its id")
	}
	return Post{ID: id, WebURL: li.PostURL(id)}, nil
}

// pagePost reads a post and checks it is the page's, so a binding reaches
// no other page's posts.
func (a *Adapter) pagePost(ctx context.Context, conn connectors.Connection, target, raw string) (string, string, error) {
	org, err := page(target)
	if err != nil {
		return "", "", err
	}
	urn, err := li.PostOf(raw)
	if err != nil {
		return "", "", err
	}
	var p post
	_, err = a.c.Call(ctx, conn, http.MethodGet, "/rest/posts/"+li.Escape(urn), nil, &p)
	if web.Status(err) == http.StatusNotFound {
		return "", "", fmt.Errorf("there is no post %s", urn)
	}
	if err != nil {
		return "", "", err
	}
	if p.Author != org {
		return "", "", fmt.Errorf("%s is not a post of the page this connector is bound to", urn)
	}
	return org, urn, nil
}

func (a *Adapter) deletePost(ctx context.Context, conn connectors.Connection, target string, in struct {
	Post string `json:"post"`
},
) (any, error) {
	_, urn, err := a.pagePost(ctx, conn, target, in.Post)
	if err != nil {
		return nil, err
	}
	if _, err := a.c.Call(ctx, conn, http.MethodDelete, "/rest/posts/"+li.Escape(urn), nil, nil); err != nil {
		return nil, err
	}
	return map[string]string{"deleted": urn}, nil
}

// Comment is a comment on a post.
type Comment struct {
	ID string `json:"id"`
	// Author is a person's or a page's URN. FromPage is the page itself.
	Author   string    `json:"author"`
	FromPage bool      `json:"from_page,omitempty"`
	Text     string    `json:"text"`
	At       time.Time `json:"at,omitzero"`
	ReplyTo  string    `json:"reply_to,omitempty"`
}

// Comments is one page of comments. Next asks for the following page, as
// start.
type Comments struct {
	Comments []Comment `json:"comments"`
	Next     int       `json:"next,omitempty"`
}

func (a *Adapter) listComments(ctx context.Context, conn connectors.Connection, target string, in struct {
	Post string `json:"post"`
	paging
},
) (any, error) {
	org, urn, err := a.pagePost(ctx, conn, target, in.Post)
	if err != nil {
		return nil, err
	}
	top, err := a.comments(ctx, conn, urn, in.query())
	if err != nil {
		return nil, err
	}
	out := Comments{Comments: []Comment{}, Next: in.next(len(top))}
	threads := 0
	for _, c := range top {
		out.Comments = append(out.Comments, c.view(org))
		// LinkedIn lists a post's replies under the comment they answer,
		// so a customer's answer to the page would be missed.
		if c.Summary.Replies == 0 || threads == maxThreads {
			continue
		}
		threads++
		replies, err := a.comments(ctx, conn, c.URN, url.Values{"count": {strconv.Itoa(maxReplies)}})
		if err != nil {
			return nil, err
		}
		for _, r := range replies {
			v := r.view(org)
			v.ReplyTo = cmp.Or(v.ReplyTo, c.URN)
			out.Comments = append(out.Comments, v)
		}
	}
	return out, nil
}

// maxThreads bounds the comments whose replies one call reads, and
// maxReplies the replies read for each.
const (
	maxThreads = 10
	maxReplies = 20
)

type comment struct {
	URN     string `json:"commentUrn"`
	Actor   string `json:"actor"`
	Parent  string `json:"parentComment"`
	Message struct {
		Text string `json:"text"`
	} `json:"message"`
	Created struct {
		Time int64 `json:"time"`
	} `json:"created"`
	Summary struct {
		Replies int `json:"aggregatedTotalComments"`
	} `json:"commentsSummary"`
}

func (c comment) view(org string) Comment {
	return Comment{
		ID: c.URN, Author: c.Actor, FromPage: c.Actor == org,
		Text: web.Cut(c.Message.Text, 2000, "…"), At: millis(c.Created.Time), ReplyTo: c.Parent,
	}
}

// comments lists the comments on a post or a comment.
func (a *Adapter) comments(ctx context.Context, conn connectors.Connection, on string, q url.Values) ([]comment, error) {
	var r struct {
		Elements []comment `json:"elements"`
	}
	path := web.WithQuery("/rest/socialActions/"+li.Escape(on)+"/comments", q)
	if _, err := a.c.Call(ctx, conn, http.MethodGet, path, nil, &r); err != nil {
		return nil, err
	}
	return r.Elements, nil
}

func (a *Adapter) comment(ctx context.Context, conn connectors.Connection, target string, in struct {
	Post    string `json:"post"`
	Text    string `json:"text"`
	ReplyTo string `json:"reply_to"`
},
) (any, error) {
	text, err := li.Text(in.Text, maxComment)
	if err != nil {
		return nil, err
	}
	reply := strings.TrimSpace(in.ReplyTo)
	if reply != "" && !validComment.MatchString(reply) {
		return nil, fmt.Errorf("%q is not a comment id, such as urn:li:comment:(urn:li:activity:7,8), as list_comments returns", web.Short(reply, 80))
	}
	org, urn, err := a.pagePost(ctx, conn, target, in.Post)
	if err != nil {
		return nil, err
	}
	body := map[string]any{"actor": org, "object": urn, "message": map[string]string{"text": text}}
	// A reply goes to the comment it answers, and names it.
	on := urn
	if reply != "" {
		on = reply
		body["parentComment"] = reply
	}
	id, err := a.c.Call(ctx, conn, http.MethodPost, "/rest/socialActions/"+li.Escape(on)+"/comments", body, nil)
	if err != nil {
		return nil, err
	}
	return map[string]string{"id": id, "post": urn}, nil
}
