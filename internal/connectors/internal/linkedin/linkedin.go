// Package linkedin holds what the LinkedIn adapters share: signing people in,
// calling the API, and reading post ids.
//
// LinkedIn gives refresh tokens only to apps it has approved for its
// marketing products, such as the Community Management API. Other apps get
// an access token that lasts 60 days and nothing to renew it with, so a
// sign-in is kept until it runs out, as oauth.AccountsConfig.KeepAccess does.
//
// Endpoints:
//   - "oauth": LinkedIn's sign-in, default https://www.linkedin.com/oauth/v2
//   - "api": the LinkedIn API, default https://api.linkedin.com
package linkedin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/bespinian/keera-agents/internal/connectors"
	"github.com/bespinian/keera-agents/internal/connectors/internal/oauth"
	"github.com/bespinian/keera-agents/internal/connectors/internal/web"
)

// Version is the version of the versioned API, under /rest, that calls ask
// for. LinkedIn releases one each month and keeps it for a year, so this
// must move forward at least once a year.
const Version = "202610"

// Client calls LinkedIn for one adapter, whose tokens need scopes.
type Client struct {
	hc         *http.Client
	oauth, api string
	scopes     []string
	// Forbidden says what else than a scope LinkedIn may refuse a call
	// for, such as a role on a page.
	Forbidden string
}

func New(opts connectors.Options, scopes ...string) *Client {
	return &Client{
		hc:     web.Client(opts),
		oauth:  web.Endpoint(opts, "oauth", "https://www.linkedin.com/oauth/v2"),
		api:    web.Endpoint(opts, "api", "https://api.linkedin.com"),
		scopes: scopes,
	}
}

// scopeList names the scopes for people, such as "`a`, `b` and `c`".
func (c *Client) scopeList() string {
	quoted := make([]string, len(c.scopes))
	for i, s := range c.scopes {
		quoted[i] = "`" + s + "`"
	}
	last := len(quoted) - 1
	if last < 1 {
		return strings.Join(quoted, "")
	}
	return strings.Join(quoted[:last], ", ") + " and " + quoted[last]
}

// steps numbers setup steps, in Markdown.
func steps(lines ...string) string {
	var b strings.Builder
	for i, l := range lines {
		fmt.Fprintf(&b, "%d. %s\n", i+1, l)
	}
	return strings.TrimSuffix(b.String(), "\n")
}

// Setup is the steps for a connector everyone shares: app, the steps that
// make the LinkedIn app, then making a token as owner.
func (c *Client) Setup(app []string, owner string) string {
	return steps(append(slices.Clone(app),
		"Open the [OAuth token tool](https://www.linkedin.com/developers/tools/oauth/token-generator), choose the app and the scopes "+
			c.scopeList()+", and sign in as "+owner+".",
		"Paste the access token here. It lasts 60 days; then make a new one and paste it again.")...)
}

// TokenField is the setting of a connector everyone shares: an access token
// made in LinkedIn's developer portal.
func TokenField() connectors.Field {
	return connectors.Field{
		Name: "access_token", Label: "Access token", Secret: true, Required: true,
		Help: "An access token from LinkedIn's OAuth token tool. It lasts 60 days.",
	}
}

func clientFields() []connectors.Field {
	return []connectors.Field{
		{Name: "client_id", Label: "Client ID", Required: true, Help: "The app's client ID, under Auth."},
		{Name: "client_secret", Label: "Client secret", Secret: true, Required: true, Help: "The app's primary client secret, under Auth."},
	}
}

// Token is the access token a call carries.
func Token(conn connectors.Connection) (string, error) {
	return oauth.TokenOf(conn, "access_token", "the access token is missing")
}

// Accounts lets people sign in with their own LinkedIn accounts. An adapter
// embeds it to implement connectors.PerUser.
type Accounts struct {
	oauth.Accounts
	c *Client
}

// Accounts signs people in. app is the steps that make the LinkedIn app, as
// for Setup, and last says what else people should know. who may be nil
// when the scopes include openid and email.
func (c *Client) Accounts(app []string, last string, who func(ctx context.Context, conn connectors.Connection, access string) (string, error)) *Accounts {
	setup := steps(append(slices.Clone(app),
		"Under **Auth**, add the redirect URL {callback}, and copy the client ID and primary client secret here.",
		"Each person then connects their own LinkedIn account under Connectors. "+last)...)
	return &Accounts{c: c, Accounts: oauth.NewAccounts(oauth.AccountsConfig{
		Service: "LinkedIn", HTTP: c.hc,
		SignIn: connectors.SignIn{Fields: clientFields(), Setup: setup},
		App:    c.app, Who: who,
		KeepAccess: true,
	})}
}

func (c *Client) app(conn connectors.Connection) (oauth.App, error) {
	id, secret, err := oauth.ClientOf(conn)
	if err != nil {
		return oauth.App{}, err
	}
	return oauth.App{
		AuthURL: c.oauth + "/authorization", TokenURL: c.oauth + "/accessToken",
		ClientID: id, Secret: secret, Scopes: c.scopes,
	}, nil
}

// CheckClient proves LinkedIn knows the client by refreshing a made-up
// token. LinkedIn's answer to a known client depends on whether the app may
// have refresh tokens at all, so anything but a refused client passes.
func (s *Accounts) CheckClient(ctx context.Context, conn connectors.Connection) error {
	app, err := s.c.app(conn)
	if err != nil {
		return err
	}
	_, err = app.Refresh(ctx, s.c.hc, "keera-agents-check")
	oe, ok := errors.AsType[*oauth.Error](err)
	if err == nil || ok && oe.Code != "invalid_client" && oe.Status != http.StatusUnauthorized {
		return nil
	}
	return fmt.Errorf("%w; check the app's client ID and secret", oauth.Describe("LinkedIn", err))
}

// Call sends a request to the API with the connection's token and decodes
// the answer into out, unless out is nil. path starts with /v2 or /rest; the
// versioned API under /rest gets Version. It returns the id LinkedIn gives
// what the request created, if any. A refused token's error says what to do.
func (c *Client) Call(ctx context.Context, conn connectors.Connection, method, path string, in, out any) (string, error) {
	return c.do(ctx, conn, method, path, in, out, "")
}

// Find calls one of the versioned API's finders, such as the posts by an
// author: a GET with q naming it.
func (c *Client) Find(ctx context.Context, conn connectors.Connection, path string, q url.Values, out any) error {
	_, err := c.do(ctx, conn, http.MethodGet, web.WithQuery(path, q), nil, out, "FINDER")
	return err
}

func (c *Client) do(ctx context.Context, conn connectors.Connection, method, path string, in, out any, restliMethod string) (string, error) {
	tok, err := Token(conn)
	if err != nil {
		return "", err
	}
	req, err := web.NewJSONRequest(ctx, method, c.api+path, in)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("X-Restli-Protocol-Version", "2.0.0")
	if strings.HasPrefix(path, "/rest/") {
		req.Header.Set("LinkedIn-Version", Version)
	}
	if restliMethod != "" {
		req.Header.Set("X-RestLi-Method", restliMethod)
	}
	resp, err := web.Send(c.hc, req, "LinkedIn", func(status int, b []byte) error {
		return c.refused(conn, fail(status, b))
	})
	if err != nil {
		return "", err
	}
	b, err := web.ReadBody(resp, 8<<20)
	if err != nil {
		return "", err
	}
	return resp.Header.Get("X-RestLi-Id"), web.Decode(b, "LinkedIn", out)
}

func fail(status int, b []byte) error {
	var e struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	}
	_ = json.Unmarshal(b, &e)
	return &web.APIError{Service: "LinkedIn", Status: status, Code: e.Code, Message: e.Message}
}

// refused turns a refused token into words that say what to do.
func (c *Client) refused(conn connectors.Connection, err error) error {
	switch web.Status(err) {
	case http.StatusUnauthorized:
		if conn.PerUser {
			return fmt.Errorf("LinkedIn does not accept %s's sign-in; it may have run out, so connect again (%w)",
				conn.Who("the connector"), err)
		}
		return fmt.Errorf("LinkedIn does not accept the access token; it lasts 60 days, so make a new one (%w)", err)
	case http.StatusForbidden:
		if c.Forbidden != "" {
			return fmt.Errorf("LinkedIn does not let the token do this. %s; it also needs the scopes %s (%w)", c.Forbidden, c.scopeList(), err)
		}
		return fmt.Errorf("LinkedIn does not let the token do this; it needs the scopes %s (%w)", c.scopeList(), err)
	}
	return err
}

// validPost is a post's id: a share's or a UGC post's URN.
var validPost = regexp.MustCompile(`urn:li:(share|ugcPost):[0-9]{1,25}`)

// PostOf reads a post's id from its URN, or from its address, which
// people paste, such as https://www.linkedin.com/feed/update/urn:li:share:7/.
func PostOf(s string) (string, error) {
	s = strings.TrimSpace(s)
	if u, err := url.PathUnescape(s); err == nil {
		s = u
	}
	if p := validPost.FindString(s); p != "" {
		return p, nil
	}
	if strings.Contains(s, "urn:li:activity:") {
		return "", errors.New("that is the post's activity id; give its urn:li:share or urn:li:ugcPost id, as listing or creating the post returns")
	}
	return "", fmt.Errorf("%q is not a LinkedIn post id, such as urn:li:share:7123", web.Short(s, 60))
}

// Escape makes a URN fit in a URL's path, as Rest.li needs: its colons,
// commas and brackets encoded.
func Escape(urn string) string { return url.QueryEscape(urn) }

// PostURL is where people see a post.
func PostURL(urn string) string { return "https://www.linkedin.com/feed/update/" + urn + "/" }

// MaxText is the most a post's text may hold.
const MaxText = 3000

// Text checks a post's or comment's text.
func Text(s string, limit int) (string, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", errors.New("give text")
	}
	if n := len([]rune(s)); n > limit {
		return "", fmt.Errorf("the text has %d characters; LinkedIn takes at most %d", n, limit)
	}
	return s, nil
}

// little are the characters the versioned API's post text reserves for
// mentions and hashtags, in what LinkedIn calls little text format.
const little = `\|{}@[]()<>#*_~`

// Little escapes text for the versioned API's posts, so it shows as
// written. Unescaped, LinkedIn cuts the post off at the first such
// character it cannot read. A #hashtag becomes LinkedIn's hashtag template,
// as an escaped # is only text.
func Little(s string) string {
	var b strings.Builder
	escape := func(s string) {
		for _, r := range s {
			if strings.ContainsRune(little, r) {
				b.WriteByte('\\')
			}
			b.WriteRune(r)
		}
	}
	rs := []rune(s)
	for i := 0; i < len(rs); i++ {
		if rs[i] == '#' && (i == 0 || !tagRune(rs[i-1])) {
			j := i + 1
			for j < len(rs) && tagRune(rs[j]) {
				j++
			}
			if j > i+1 {
				b.WriteString(`{hashtag|\#|`)
				escape(string(rs[i+1 : j]))
				b.WriteString("}")
				i = j - 1
				continue
			}
		}
		escape(string(rs[i]))
	}
	return b.String()
}

// tagRune is a letter, digit or underscore, which a hashtag is made of.
func tagRune(r rune) bool { return r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r) }

var (
	hashtagTemplate = regexp.MustCompile(`\{hashtag\|\\?#\|([^}]*)\}`)
	mentionTemplate = regexp.MustCompile(`@\[([^\]]*)\]\([^)]*\)`)
	escaped         = regexp.MustCompile(`\\(.)`)
)

// Plain reads a post's text in little text format as people see it.
func Plain(s string) string {
	s = hashtagTemplate.ReplaceAllString(s, "#$1")
	s = mentionTemplate.ReplaceAllString(s, "@$1")
	return escaped.ReplaceAllString(s, "$1")
}

// Link is an article a post shares.
type Link struct {
	URL         string `json:"link"`
	Title       string `json:"link_title"`
	Description string `json:"link_description"`
}

// Check checks a link's address, if there is one.
func (l Link) Check() error {
	if l.URL == "" {
		if l.Title != "" || l.Description != "" {
			return errors.New("give the link the title and description are for")
		}
		return nil
	}
	u, err := url.Parse(l.URL)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return fmt.Errorf("%q is not a web address", web.Short(l.URL, 80))
	}
	return nil
}

// Draft is a new post: its text, and a link or an image.
type Draft struct {
	Text string `json:"text"`
	Link
	Image
}

// Check checks a draft, and returns its text and its image, if it has one.
func (d Draft) Check() (string, *connectors.Upload, error) {
	text, err := Text(d.Text, MaxText)
	if err != nil {
		return "", nil, err
	}
	if err := d.Link.Check(); err != nil {
		return "", nil, err
	}
	img, err := d.One()
	if err != nil {
		return "", nil, err
	}
	if img != nil && d.URL != "" {
		return "", nil, errors.New("a post takes a link or an image, not both")
	}
	return text, img, nil
}
