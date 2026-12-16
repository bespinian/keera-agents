// Package atlassian holds what the Jira and Confluence adapters share: the
// site and its credentials, signing people in with their own accounts,
// calling the REST API, reading its errors, and keeping a JQL or CQL query
// within a binding's project or space.
//
// A person's token is not for the site itself: calls go through Atlassian's
// API gateway, at api.atlassian.com/ex/{product}/{cloud id}. So do those of a
// scoped API token, the only kind service accounts have: the site refuses
// them.
//
// Endpoints, for people who sign in:
//   - "auth": Atlassian's sign-in, default https://auth.atlassian.com
//   - "api": Atlassian's API gateway, default https://api.atlassian.com
package atlassian

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/bespinian/keera-agents/internal/connectors"
	"github.com/bespinian/keera-agents/internal/connectors/internal/apitool"
	"github.com/bespinian/keera-agents/internal/connectors/internal/oauth"
	"github.com/bespinian/keera-agents/internal/connectors/internal/web"
)

// Fields are the settings of both kinds. product names the service, such as
// Jira, for the help texts.
func Fields(product string) []connectors.Field {
	return []connectors.Field{
		{
			Name: "base_url", Label: "Site URL", Required: true, Endpoint: true,
			Help: "Your Atlassian site, such as https://acme.atlassian.net, or the address of your " + product + " Data Center.",
		},
		{
			// Cloud, which most use, needs it; Data Center does not.
			Name: "email", Label: "Email", Unfolded: true,
			Help: "Only for Atlassian Cloud: the email of the account the API token belongs to. Empty for a Data Center personal access token.",
		},
		{
			Name: "api_token", Label: "API token", Secret: true, Required: true,
			Help: "An API token on Atlassian Cloud, or a personal access token on Data Center.",
		},
	}
}

// Site is a connection's site and credentials.
type Site struct {
	// Base is the site's address as entered, without a trailing slash.
	Base  string
	email string
	token string
	// API is where calls go through Atlassian's gateway, for a person or a
	// scoped API token. It is empty for a token the site itself takes.
	API string
}

// Cloud is a site on Atlassian Cloud. Only Cloud pairs an email with its
// API token, or signs people in; Data Center takes a personal access token
// alone.
func (s Site) Cloud() bool { return s.email != "" || s.API != "" }

// APIBase is where the REST API is called.
func (s Site) APIBase() string {
	if s.API != "" {
		return s.API
	}
	return s.Base
}

// open reads a connection's site and credentials. A connection people sign
// in to also needs the site's cloud id, which Client.Open finds.
func open(conn connectors.Connection) (Site, error) {
	base, ok := web.BaseURL(web.Value(conn, "base_url"))
	if !ok || base == "" {
		return Site{}, errors.New("the site URL must be https://, such as https://acme.atlassian.net")
	}
	if conn.PerUser {
		return Site{Base: base, token: conn.Token}, oauth.NeedToken(conn)
	}
	s := Site{Base: base, email: web.Value(conn, "email"), token: web.Value(conn, "api_token")}
	if s.token == "" {
		return s, errors.New("the API token is missing")
	}
	if s.email == "" && onCloud(base) {
		// Without it, the site would be taken for Data Center.
		return s, errors.New("on Atlassian Cloud, enter the email of the account the API token belongs to")
	}
	return s, nil
}

// onCloud is a site at Atlassian Cloud's own addresses. Cloud on a custom
// domain is known by its email instead.
func onCloud(base string) bool {
	u, err := url.Parse(base)
	return err == nil && strings.HasSuffix(strings.ToLower(u.Hostname()), ".atlassian.net")
}

// origin is the site's scheme and host: Cloud serves everything from there.
func origin(base string) string {
	u, err := url.Parse(base)
	if err != nil {
		return base
	}
	return u.Scheme + "://" + u.Host
}

// TokenSetup tells how to create an API token with the product's scopes.
// It follows "On Atlassian Cloud, ".
func TokenSetup(scopes []string) string {
	return "sign in as that account and create an API token under " +
		"[API tokens](https://id.atlassian.com/manage-profile/security/api-tokens), " +
		"or for a service account, in its settings in Atlassian Administration. " +
		"A token with scopes needs `" + strings.Join(scopes, "`, `") + "`."
}

// Client calls one Atlassian product.
type Client struct {
	hc *http.Client
	// service names the product in errors, such as "Jira".
	service   string
	auth, api string
	// clouds are sites' cloud ids, which never change.
	clouds *web.Cache[string]
	// scoped are the API tokens, by fingerprint, that only the gateway
	// takes, so their calls go there first.
	scoped *web.Cache[bool]
}

// New makes a client. The site is the organisation's own setting, so
// redirects are followed only on it.
func New(opts connectors.Options, service string) *Client {
	return &Client{
		hc: web.SameServerClient(opts), service: service,
		auth:   web.Endpoint(opts, "auth", "https://auth.atlassian.com"),
		api:    web.Endpoint(opts, "api", "https://api.atlassian.com"),
		clouds: web.NewCache[string](24*time.Hour, 1000),
		scoped: web.NewCache[bool](24*time.Hour, 1000),
	}
}

// Open reads a connection's site and credentials, and for a connection
// people sign in to, where the person's calls go.
func (c *Client) Open(ctx context.Context, conn connectors.Connection) (Site, error) {
	s, err := open(conn)
	if err != nil {
		return s, err
	}
	if !conn.PerUser {
		if _, ok := c.scoped.Get(s.fingerprint(), time.Now()); ok {
			return c.viaGateway(ctx, s)
		}
		return s, nil
	}
	id, err := c.cloudOf(ctx, s, c.cloudID)
	if err != nil {
		return Site{}, err
	}
	s.API = c.gateway(id)
	return s, nil
}

// cloudOf is the site's cloud id, from the cache or else from lookup.
func (c *Client) cloudOf(ctx context.Context, s Site, lookup func(context.Context, Site) (string, error)) (string, error) {
	if id, ok := c.clouds.Get(s.Base, time.Now()); ok {
		return id, nil
	}
	id, err := lookup(ctx, s)
	if err != nil {
		return "", err
	}
	c.clouds.Put(s.Base, id, time.Now())
	return id, nil
}

func (c *Client) gateway(cloudID string) string {
	return c.api + "/ex/" + strings.ToLower(c.service) + "/" + url.PathEscape(cloudID)
}

func (s Site) fingerprint() string { return web.Fingerprint(s.Base, s.email, s.token) }

// viaGateway is the site with its calls sent through Atlassian's gateway,
// for a scoped API token.
func (c *Client) viaGateway(ctx context.Context, s Site) (Site, error) {
	id, err := c.cloudOf(ctx, s, c.tenantID)
	if err != nil {
		return Site{}, err
	}
	s.API = c.gateway(id)
	return s, nil
}

// tenantID asks the site for its cloud id, which it names to anyone.
func (c *Client) tenantID(ctx context.Context, s Site) (string, error) {
	req, err := web.NewJSONRequest(ctx, http.MethodGet, origin(s.Base)+"/_edge/tenant_info", nil)
	if err != nil {
		return "", err
	}
	var info struct {
		CloudID string `json:"cloudId"`
	}
	if err := web.DoJSON(c.hc, req, c.service, web.MaxJSON, c.fail, &info); err != nil {
		return "", err
	}
	if info.CloudID == "" {
		return "", fmt.Errorf("found no Atlassian Cloud site at %s", s.Base)
	}
	return info.CloudID, nil
}

// cloudID finds the site among those the person let the app reach.
func (c *Client) cloudID(ctx context.Context, s Site) (string, error) {
	var sites []struct {
		ID  string `json:"id"`
		URL string `json:"url"`
	}
	if err := c.Call(ctx, s, http.MethodGet, c.api+"/oauth/token/accessible-resources", nil, &sites); err != nil {
		return "", err
	}
	for _, site := range sites {
		if strings.EqualFold(strings.TrimRight(site.URL, "/"), s.Base) && site.ID != "" {
			return site.ID, nil
		}
	}
	return "", fmt.Errorf("the Atlassian account was not given access to %s; connect it again under Connectors, and pick that site", s.Base)
}

// Accounts lets people sign in to the product's connectors with their own
// Atlassian accounts. scopes are the product's.
func (c *Client) Accounts(scopes ...string) oauth.Accounts {
	return oauth.NewAccounts(oauth.AccountsConfig{
		Service: "Atlassian",
		HTTP:    c.hc,
		SignIn: connectors.SignIn{
			Fields: []connectors.Field{
				{
					Name: "base_url", Label: "Site URL", Required: true, Endpoint: true,
					Help: "Your Atlassian Cloud site, such as https://acme.atlassian.net.",
				},
				{Name: "client_id", Label: "Client ID", Required: true, Help: "The OAuth 2.0 app's client ID."},
				{Name: "client_secret", Label: "Client secret", Secret: true, Required: true, Help: "The OAuth 2.0 app's secret."},
			},
			Setup: "1. In the [Atlassian developer console](https://developer.atlassian.com/console/myapps/), " +
				"create an **OAuth 2.0 integration**.\n" +
				"2. Under **Permissions**, add the " + c.service + " API with the scopes `" + strings.Join(scopes, "`, `") +
				"`, and the User identity API with `read:me`.\n" +
				"3. Under **Authorization**, set the callback URL to {callback}.\n" +
				"4. Under **Distribution**, turn on sharing, so people other than you can sign in.\n" +
				"5. Enter your site, and the app's client ID and secret from **Settings**, here. " +
				"Then each person connects their own Atlassian account under Connectors. " +
				"Only Atlassian Cloud signs people in.",
		},
		App: func(conn connectors.Connection) (oauth.App, error) {
			id, secret, err := oauth.ClientOf(conn)
			if err != nil {
				return oauth.App{}, err
			}
			return oauth.App{
				AuthURL: c.auth + "/authorize", TokenURL: c.auth + "/oauth/token", ClientID: id, Secret: secret,
				// offline_access gives a refresh token; read:me says who signed in.
				Scopes: append(slices.Clone(scopes), "read:me", "offline_access"),
				Params: url.Values{"audience": {"api.atlassian.com"}, "prompt": {"consent"}},
			}, nil
		},
		Who: func(ctx context.Context, _ connectors.Connection, access string) (string, error) {
			var me struct {
				Email string `json:"email"`
			}
			err := c.Call(ctx, Site{token: access, API: c.api}, http.MethodGet, c.api+"/me", nil, &me)
			return web.Short(me.Email, 200), err
		},
	})
}

// Call sends in as JSON to the full URL u and decodes the answer into out,
// unless out is nil.
//
// When Cloud refuses an API token at the site, the call is made again
// through the gateway, in case the token has scopes. If the gateway takes
// it, the token's later calls go there first.
func (c *Client) Call(ctx context.Context, s Site, method, u string, in, out any) error {
	err := c.call(ctx, s, method, u, in, out)
	if web.Status(err) != http.StatusUnauthorized || s.email == "" || s.API != "" {
		return err
	}
	rest, ok := strings.CutPrefix(u, origin(s.Base))
	if !ok {
		return err
	}
	g, gerr := c.viaGateway(ctx, s)
	if gerr != nil {
		return err
	}
	gerr = c.call(ctx, g, method, g.API+rest, in, out)
	if web.Status(gerr) == http.StatusUnauthorized {
		return err
	}
	c.scoped.Put(s.fingerprint(), true, time.Now())
	return gerr
}

func (c *Client) call(ctx context.Context, s Site, method, u string, in, out any) error {
	req, err := web.NewJSONRequest(ctx, method, u, in)
	if err != nil {
		return err
	}
	// The gateway takes an API token with its email too; a person's token
	// has no email.
	if s.email != "" {
		req.SetBasicAuth(s.email, s.token)
	} else {
		req.Header.Set("Authorization", "Bearer "+s.token)
	}
	err = web.DoJSON(c.hc, req, c.service, web.MaxJSON, c.fail, out)
	if _, ok := errors.AsType[*json.SyntaxError](err); ok {
		// Usually a sign-in page or another server's HTML.
		return fmt.Errorf("%s answered with something other than JSON; check the site URL", c.service)
	}
	return err
}

// fail reads both products' error bodies: Jira's errorMessages and errors
// by field, and Confluence's message.
func (c *Client) fail(status int, b []byte) error {
	var e struct {
		ErrorMessages []string          `json:"errorMessages"`
		Errors        map[string]string `json:"errors"`
		Message       string            `json:"message"`
	}
	_ = json.Unmarshal(b, &e)
	msgs := e.ErrorMessages
	for _, k := range slices.Sorted(maps.Keys(e.Errors)) {
		msgs = append(msgs, k+": "+e.Errors[k])
	}
	if e.Message != "" {
		msgs = append(msgs, e.Message)
	}
	return &web.APIError{Service: c.service, Status: status, Message: strings.Join(msgs, "; ")}
}

// CheckError explains why a site refused the "who am I" call made when a
// connector is saved.
func (c *Client) CheckError(s Site, err error) error {
	switch web.Status(err) {
	case http.StatusUnauthorized:
		if s.Cloud() {
			return fmt.Errorf("%s does not accept the email and API token; check both, that the token has not expired, "+
				"and that a token with scopes has those the setup names (%w)", c.service, err)
		}
		return fmt.Errorf("%s does not accept the personal access token; check it has not expired, or enter the email if this is Atlassian Cloud (%w)", c.service, err)
	case http.StatusForbidden:
		return fmt.Errorf("%s refused the account; check it may use %s, and sign in once in a browser in case it must solve a CAPTCHA (%w)", c.service, c.service, err)
	case http.StatusNotFound:
		return fmt.Errorf("found no %s at %s; check the site URL (%w)", c.service, s.Base, err)
	}
	return err
}

// Run makes a tool's function from one that takes the site and the
// decoded arguments.
func Run[T any](c *Client, f func(ctx context.Context, s Site, target string, in T) (any, error)) apitool.Run {
	return apitool.Typed(func(ctx context.Context, conn connectors.Connection, target string, in T) (any, error) {
		s, err := c.Open(ctx, conn)
		if err != nil {
			return nil, err
		}
		return f(ctx, s, target, in)
	})
}

// Quote makes s a string in JQL or CQL.
func Quote(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`
}

var orderBy = regexp.MustCompile(`(?i)\border\s+by\b`)

// Scope narrows a JQL or CQL query to clause, such as project = "WEB": the
// query goes in parentheses after "clause AND", and its ORDER BY after
// them. order is the ORDER BY for a query that has none, or empty. An
// empty clause leaves the query as it is.
//
// The query's quotes and parentheses must balance, or "x) OR (y" would
// close the parentheses and reach past clause.
func Scope(clause, query, order string) (string, error) {
	query = strings.TrimSpace(query)
	top, err := topLevel(query)
	if err != nil {
		return "", err
	}
	where := query
	ms := orderBy.FindAllStringIndex(query, -1)
	for _, m := range slices.Backward(ms) {
		if top[m[0]] {
			where, order = strings.TrimSpace(query[:m[0]]), query[m[0]:]
			break
		}
	}
	var parts []string
	switch {
	case clause == "":
		parts = append(parts, where)
	case where == "":
		parts = append(parts, clause)
	default:
		parts = append(parts, clause+" AND ("+where+")")
	}
	if order != "" {
		parts = append(parts, order)
	}
	return strings.TrimSpace(strings.Join(parts, " ")), nil
}

// topLevel says, for each byte of q, whether it is outside quotes and
// parentheses. JQL takes a backslash outside quotes as escaping the next
// character, so x\" is a word, not a quote; a backslash there is refused
// rather than read the way each service might.
func topLevel(q string) ([]bool, error) {
	top := make([]bool, len(q))
	var quote byte
	depth := 0
	for i := 0; i < len(q); i++ {
		ch := q[i]
		switch {
		case quote != 0:
			switch ch {
			case '\\':
				i++
			case quote:
				quote = 0
			}
			continue
		case ch == '"' || ch == '\'':
			quote = ch
		case ch == '\\':
			return nil, errors.New("the query has a backslash outside quotes; put the text in quotes")
		case ch == '(':
			depth++
		case ch == ')':
			depth--
			if depth < 0 {
				return nil, errors.New("the query closes a parenthesis it did not open")
			}
		}
		top[i] = quote == 0 && depth == 0
	}
	if quote != 0 {
		return nil, errors.New("the query has a quote that is not closed")
	}
	if depth != 0 {
		return nil, errors.New("the query has a parenthesis that is not closed")
	}
	return top, nil
}

// More ends a text cut with web.Cut, so the model knows there is more.
const More = "\n[… cut; the rest is longer than this tool returns]"
