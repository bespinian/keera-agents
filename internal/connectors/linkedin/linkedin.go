// Package linkedin lets agents post to LinkedIn as a person, and delete
// those posts. It uses the products any LinkedIn app may add without review:
// Share on LinkedIn, and Sign In with LinkedIn using OpenID Connect. Neither
// lets an app read the feed, comments or messages.
//
// Endpoints are those of package internal/linkedin.
package linkedin

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/bespinian/keera-agents/internal/connectors"
	"github.com/bespinian/keera-agents/internal/connectors/internal/apitool"
	li "github.com/bespinian/keera-agents/internal/connectors/internal/linkedin"
	"github.com/bespinian/keera-agents/internal/connectors/internal/web"
)

// app is the steps that make the LinkedIn app.
var app = []string{
	"In the [LinkedIn Developer Portal](https://www.linkedin.com/developers/apps), create an app for your company page.",
	"Under **Products**, add **Share on LinkedIn** and **Sign In with LinkedIn using OpenID Connect**.",
}

type Adapter struct {
	c *li.Client
	apitool.Set
	*li.Accounts
}

func New(opts connectors.Options) *Adapter {
	// Who the person is, and posting as them.
	a := &Adapter{c: li.New(opts, "openid", "profile", "email", "w_member_social")}
	a.Set = a.toolSet()
	a.Accounts = a.c.Accounts(app, "LinkedIn ends the sign-in after 60 days, and they connect again.", nil)
	return a
}

func (a *Adapter) Descriptor() connectors.Descriptor {
	return connectors.Descriptor{
		Kind:     connectors.LinkedIn,
		Label:    "LinkedIn",
		Vendor:   "LinkedIn",
		Category: "Social",
		Summary:  "Agents post to LinkedIn as a person, with text and a link, and delete those posts.",
		Fields:   []connectors.Field{li.TokenField()},
		Setup:    a.c.Setup(app, "the person agents post as"),
	}
}

func (a *Adapter) Check(ctx context.Context, conn connectors.Connection) error {
	_, err := a.me(ctx, conn)
	return err
}

// Target is always everything: posts are the person's own.
func (a *Adapter) Target(context.Context, connectors.Connection, string) (string, error) {
	return connectors.AnyTarget, nil
}

func (a *Adapter) toolSet() apitool.Set {
	return apitool.Set{
		{
			Name:        "profile",
			Description: "Say whose LinkedIn account the posts come from.",
			Parameters:  apitool.Schema(`{"type": "object", "properties": {}}`),
			Run:         apitool.Typed(a.profile),
		},
		{
			Name: "create_post",
			Description: "Post to LinkedIn as the person, at once and for everyone to see unless visibility says otherwise. " +
				"Plain text; #hashtags work. With a link or an image from your workspace, not both. Returns the post's id and address.",
			Parameters: apitool.Schema(`{"type": "object", "properties": {
				"text": {"type": "string", "description": "The post, at most 3000 characters."},
				"link": {"type": "string", "description": "A web page to share with the post."},
				"link_title": {"type": "string", "description": "The link's title, shown under the post."},
				"link_description": {"type": "string", "description": "A line about the link."},
				"visibility": {"type": "string", "enum": ["PUBLIC", "CONNECTIONS"],
					"description": "PUBLIC, the default, is anyone on LinkedIn; CONNECTIONS is only the person's connections."},
				` + li.ImageParams + `
			}, "required": ["text"]}`),
			Write: true,
			Files: "image",
			Run:   apitool.Typed(a.createPost),
		},
		{
			Name:        "delete_post",
			Description: "Delete one of the person's posts.",
			Parameters: apitool.Schema(`{"type": "object", "properties": {
				"post": {"type": "string", "description": "The post's id, such as urn:li:share:7123, or its address."}
			}, "required": ["post"]}`),
			Write: true,
			Run:   apitool.Typed(a.deletePost),
		},
	}
}

// Profile is who signed in.
type Profile struct {
	ID    string `json:"id"`
	Name  string `json:"name,omitempty"`
	Email string `json:"email,omitempty"`
}

func (a *Adapter) me(ctx context.Context, conn connectors.Connection) (Profile, error) {
	var me struct {
		Sub   string `json:"sub"`
		Name  string `json:"name"`
		Email string `json:"email"`
	}
	if _, err := a.c.Call(ctx, conn, http.MethodGet, "/v2/userinfo", nil, &me); err != nil {
		return Profile{}, err
	}
	if me.Sub == "" {
		return Profile{}, errors.New("LinkedIn did not say who signed in")
	}
	return Profile{ID: "urn:li:person:" + me.Sub, Name: me.Name, Email: me.Email}, nil
}

func (a *Adapter) profile(ctx context.Context, conn connectors.Connection, _ string, _ struct{}) (any, error) {
	return a.me(ctx, conn)
}

// Post is a post agents made.
type Post struct {
	ID     string `json:"id"`
	WebURL string `json:"web_url"`
}

func (a *Adapter) createPost(ctx context.Context, conn connectors.Connection, _ string, in struct {
	Text       string `json:"text"`
	Visibility string `json:"visibility"`
	li.Link
	li.Image
},
) (any, error) {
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
	visibility := cmp.Or(in.Visibility, "PUBLIC")
	if visibility != "PUBLIC" && visibility != "CONNECTIONS" {
		return nil, fmt.Errorf("visibility is PUBLIC or CONNECTIONS, not %q", in.Visibility)
	}
	me, err := a.me(ctx, conn)
	if err != nil {
		return nil, err
	}
	content := map[string]any{
		"shareCommentary":    map[string]string{"text": text},
		"shareMediaCategory": "NONE",
	}
	if in.URL != "" {
		media := map[string]any{"status": "READY", "originalUrl": in.URL}
		if in.Title != "" {
			media["title"] = map[string]string{"text": in.Title}
		}
		if in.Description != "" {
			media["description"] = map[string]string{"text": in.Description}
		}
		content["shareMediaCategory"] = "ARTICLE"
		content["media"] = []any{media}
	}
	if img != nil {
		asset, err := a.c.RegisterImage(ctx, conn, me.ID, *img)
		if err != nil {
			return nil, err
		}
		media := map[string]any{"status": "READY", "media": asset}
		if alt := strings.TrimSpace(in.Alt); alt != "" {
			media["description"] = map[string]string{"text": alt}
		}
		content["shareMediaCategory"] = "IMAGE"
		content["media"] = []any{media}
	}
	post := map[string]any{
		"author":          me.ID,
		"lifecycleState":  "PUBLISHED",
		"specificContent": map[string]any{"com.linkedin.ugc.ShareContent": content},
		"visibility":      map[string]string{"com.linkedin.ugc.MemberNetworkVisibility": visibility},
	}
	id, err := a.c.Call(ctx, conn, http.MethodPost, "/v2/ugcPosts", post, nil)
	if err != nil {
		return nil, err
	}
	if id == "" {
		return nil, errors.New("LinkedIn took the post but did not say its id")
	}
	return Post{ID: id, WebURL: li.PostURL(id)}, nil
}

func (a *Adapter) deletePost(ctx context.Context, conn connectors.Connection, _ string, in struct {
	Post string `json:"post"`
},
) (any, error) {
	urn, err := li.PostOf(in.Post)
	if err != nil {
		return nil, err
	}
	_, err = a.c.Call(ctx, conn, http.MethodDelete, "/v2/ugcPosts/"+li.Escape(urn), nil, nil)
	if web.Status(err) == http.StatusNotFound {
		return nil, fmt.Errorf("there is no post %s, or it is not %s's", urn, conn.Who("the connector's account"))
	}
	if err != nil {
		return nil, err
	}
	return map[string]string{"deleted": urn}, nil
}
