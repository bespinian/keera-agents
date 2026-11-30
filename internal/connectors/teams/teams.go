// Package teams connects agents to Microsoft Teams through an Azure Bot:
// Bot Framework posts each activity to the webhook, and replies go back
// through the Bot Connector at the activity's service URL.
//
// Files sent in a one-to-one chat come with an address to download them
// from SharePoint, and pictures pasted into a message one on the Bot
// Connector. Files in channels and group chats are links into SharePoint,
// which the bot cannot read.
//
// Endpoints:
//   - "openid": Bot Framework's OpenID configuration, default
//     https://login.botframework.com/v1/.well-known/openidconfiguration
//   - "login": Microsoft Entra, default https://login.microsoftonline.com
//   - "serviceurl": one more service URL base to accept besides
//     Microsoft's hosts, and where messages no one asked for go, for tests
//   - "files": one more host to download files from besides SharePoint,
//     for tests
package teams

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/bespinian/keera-agents/internal/connectors"
	"github.com/bespinian/keera-agents/internal/connectors/internal/jwtverify"
	"github.com/bespinian/keera-agents/internal/connectors/internal/microsoft"
	"github.com/bespinian/keera-agents/internal/connectors/internal/web"
)

const (
	issuer = "https://api.botframework.com"
	scope  = "https://api.botframework.com/.default"
	// leeway is the clock skew Bot Framework's own SDKs allow.
	leeway = 5 * time.Minute
	// defaultTenant issues tokens for multi-tenant bots.
	defaultTenant = "botframework.com"
	lookupTimeout = 5 * time.Second
	lookupTTL     = 10 * time.Minute
	// globalServiceURL is where a message goes that answers no activity,
	// such as a schedule's result: only replies know their service URL.
	globalServiceURL = "https://smba.trafficmanager.net/teams/"
)

// Adapter is the Microsoft Teams chat adapter.
type Adapter struct {
	hc         *http.Client
	keys       *jwtverify.KeySet
	auth       *microsoft.Auth
	extra      string
	extraFiles string
	senders    *web.Cache[connectors.Person]
}

func New(opts connectors.Options) *Adapter {
	hc := web.Client(opts)
	return &Adapter{
		hc:         hc,
		keys:       jwtverify.NewOpenID(hc, web.Endpoint(opts, "openid", "https://login.botframework.com/v1/.well-known/openidconfiguration")),
		auth:       microsoft.NewAuth(opts),
		extra:      web.Endpoint(opts, "serviceurl", ""),
		extraFiles: web.Endpoint(opts, "files", ""),
		senders:    web.NewCache[connectors.Person](lookupTTL, 10000),
	}
}

func (a *Adapter) Descriptor() connectors.Descriptor {
	return connectors.Descriptor{
		Kind:     connectors.Teams,
		Label:    "Microsoft Teams",
		Vendor:   "Microsoft",
		Category: "Chat",
		Summary:  "Agents answer when mentioned in channels and in chats.",
		Fields: []connectors.Field{
			{
				Name: "app_id", Label: "App ID", Required: true,
				Help: "The Microsoft App ID of the Azure Bot, under Settings → Configuration.",
			},
			{
				Name: "tenant_id", Label: "Tenant ID",
				Help: "The bot's App Tenant ID, under Settings → Configuration. Leave empty only for a multi-tenant bot, " +
					"which Azure no longer creates.",
			},
			{
				Name: "allowed_tenants", Label: "Other tenants",
				Help: "Only for an older multi-tenant bot: the Entra tenant IDs whose people may message it, separated by commas. " +
					"Messages from any other tenant are refused.",
			},
			{
				Name: "app_password", Label: "App password", Secret: true, Required: true,
				Help: "A client secret of the bot's app registration.",
			},
		},
		Setup: "1. In the Azure portal, create an **Azure Bot** of the type **Single Tenant**, with a new Microsoft App ID.\n" +
			"2. Under **Settings → Configuration**, copy the **Microsoft App ID** and the **App Tenant ID** here, " +
			"and set the **Messaging endpoint** to {webhook}.\n" +
			"3. Next to the App ID, open **Manage Password** and create a client secret. Copy its value here as the App password.\n" +
			"4. Under **Settings → Channels**, add **Microsoft Teams**.\n" +
			"5. In the [Teams Developer Portal](https://dev.teams.microsoft.com/apps), create a new app. " +
			"Under **App features**, add a **Bot**, choose this bot's App ID, turn on **Upload and download files**, " +
			"and turn on the scopes **Personal**, **Team** and **Group chat**.\n" +
			"6. Choose **Publish → Publish to your org**. A Teams administrator then allows the app in the " +
			"[Teams admin center](https://admin.teams.microsoft.com) under **Teams apps → Manage apps**.\n" +
			"7. People can now chat with the bot, and add it to their teams and chats. In a channel, they mention it.",
		TargetLabel: "Conversation ID",
		TargetHelp:  "A channel's ID, such as 19:…@thread.tacv2, or * for every chat and channel the bot is in.",
	}
}

type account struct {
	ID string `json:"id"`
}

type activity struct {
	Type         string  `json:"type"`
	ID           string  `json:"id"`
	ChannelID    string  `json:"channelId"`
	ServiceURL   string  `json:"serviceUrl"`
	Text         string  `json:"text"`
	From         account `json:"from"`
	Recipient    account `json:"recipient"`
	Conversation struct {
		ID               string `json:"id"`
		TenantID         string `json:"tenantId"`
		ConversationType string `json:"conversationType"`
		Name             string `json:"name"`
		IsGroup          bool   `json:"isGroup"`
	} `json:"conversation"`
	Entities []struct {
		Type      string  `json:"type"`
		Text      string  `json:"text"`
		Mentioned account `json:"mentioned"`
	} `json:"entities"`
	ChannelData struct {
		Tenant  struct{ ID string }   `json:"tenant"`
		Team    struct{ Name string } `json:"team"`
		Channel struct{ Name string } `json:"channel"`
	} `json:"channelData"`
	Attachments []struct {
		ContentType string `json:"contentType"`
		ContentURL  string `json:"contentUrl"`
		Name        string `json:"name"`
		// Content is the message's HTML for one, a card for another.
		Content json.RawMessage `json:"content"`
	} `json:"attachments"`
}

// fileDownload is a file sent in a one-to-one chat, with an address to
// download it from.
const fileDownload = "application/vnd.microsoft.teams.file.download.info"

// files are the attachments of a message the bot can download: files sent
// in a one-to-one chat, and pasted pictures. The message's own HTML and
// cards come as attachments too, and are left out.
func files(act activity) []connectors.Attachment {
	var out []connectors.Attachment
	for i, at := range act.Attachments {
		var download struct {
			URL string `json:"downloadUrl"`
		}
		if at.ContentType == fileDownload {
			_ = json.Unmarshal(at.Content, &download)
		}
		switch {
		case download.URL != "":
			out = append(out, connectors.Attachment{Name: cmp.Or(at.Name, "file"), Ref: download.URL})
		case strings.HasPrefix(at.ContentType, "image/") && at.ContentURL != "":
			name := cmp.Or(at.Name, fmt.Sprintf("picture %d", i+1))
			out = append(out, connectors.Attachment{Name: name, MimeType: at.ContentType, Ref: at.ContentURL})
		}
	}
	return out
}

func (a *Adapter) Receive(ctx context.Context, conn connectors.Connection, r *http.Request, body []byte) (connectors.Receipt, error) {
	appID := web.Value(conn, "app_id")
	token := jwtverify.Bearer(r)
	if appID == "" || token == "" {
		return connectors.Receipt{}, connectors.ErrUnverified
	}
	var claims struct {
		ServiceURL string `json:"serviceurl"`
	}
	err := jwtverify.Verify(ctx, a.keys, token, jwtverify.Expected{
		Issuers: []string{issuer}, Audience: appID, Leeway: leeway,
	}, &claims)
	if err != nil {
		return connectors.Receipt{}, fmt.Errorf("%w: %v", connectors.ErrUnverified, err)
	}
	var act activity
	if err := json.Unmarshal(body, &act); err != nil {
		return connectors.Receipt{}, fmt.Errorf("teams: reading the activity: %w", err)
	}
	// The token names the service URL it was issued for; an activity that
	// points elsewhere would have us send the bot's token there.
	if claims.ServiceURL != "" && !sameURL(claims.ServiceURL, act.ServiceURL) {
		return connectors.Receipt{}, fmt.Errorf("%w: the service URL does not match the token", connectors.ErrUnverified)
	}
	if act.Type != "message" {
		return connectors.Receipt{}, nil
	}
	// The bot's other channels, such as Web Chat and Direct Line, sign their
	// activities too, but their clients say themselves who sends them and
	// from which tenant.
	if act.ChannelID != "msteams" {
		return connectors.Receipt{}, fmt.Errorf("%w: the message does not come from Microsoft Teams", connectors.ErrUnverified)
	}
	if !a.allowed(act.ServiceURL) {
		return connectors.Receipt{}, fmt.Errorf("%w: the service URL is not a Microsoft address", connectors.ErrUnverified)
	}
	// Anyone can add a bot to their own tenant, and set their account's
	// email there to whatever they like. So only the business's tenants are
	// trusted to say who someone is.
	if !fromTenant(act, tenants(conn)) {
		return connectors.Receipt{}, fmt.Errorf("%w: the message comes from a tenant the connector does not allow", connectors.ErrUnverified)
	}
	in, ok := parse(act, appID)
	if !ok {
		return connectors.Receipt{}, nil
	}
	ctx, cancel := context.WithTimeout(ctx, lookupTimeout)
	defer cancel()
	in.Sender = a.sender(ctx, conn, in, act.From.ID)
	return connectors.Receipt{Messages: []connectors.Inbound{in}}, nil
}

var atTag = regexp.MustCompile(`(?s)<at>(.*?)</at>`)

func parse(act activity, appID string) (connectors.Inbound, bool) {
	ct := act.Conversation.ConversationType
	direct := ct == "personal" || (ct == "" && !act.Conversation.IsGroup)
	text := act.Text
	mentioned := false
	for _, e := range act.Entities {
		if e.Type == "mention" && (e.Mentioned.ID == act.Recipient.ID || e.Mentioned.ID == "28:"+appID) {
			mentioned = true
			if e.Text != "" {
				text = strings.ReplaceAll(text, e.Text, "")
			}
		}
	}
	if !direct && !mentioned {
		return connectors.Inbound{}, false
	}
	// Other people's mentions keep their names.
	text = strings.TrimSpace(html.UnescapeString(atTag.ReplaceAllString(text, "$1")))
	attached := files(act)
	if (text == "" && len(attached) == 0) || act.Conversation.ID == "" {
		return connectors.Inbound{}, false
	}
	conv, root, _ := strings.Cut(act.Conversation.ID, ";messageid=")
	in := connectors.Inbound{
		Target: connectors.Target{
			Conversation: conv,
			Extra:        map[string]string{"serviceUrl": act.ServiceURL},
		},
		Text:      text,
		MessageID: conv + "/" + act.ID,
		Direct:    direct,
		Files:     attached,
	}
	switch {
	case ct == "channel":
		// A post in a channel without a messageid is the thread's root.
		in.Target.Thread = cmp.Or(root, act.ID)
		channel := cmp.Or(act.ChannelData.Channel.Name, "General")
		in.ConversationLabel = strings.TrimPrefix(act.ChannelData.Team.Name+" / "+channel, " / ")
	case !direct:
		in.ConversationLabel = act.Conversation.Name
	}
	return in, true
}

// sender asks the Bot Connector who sent a message, since activities leave
// out the email. The activity's tenant is the conversation's host, so in a
// shared channel or a chat with people of another tenant the sender can be
// from elsewhere, with an email their own admins chose: they are Outside.
func (a *Adapter) sender(ctx context.Context, conn connectors.Connection, in connectors.Inbound, user string) connectors.Person {
	key := conn.ID + "/" + user
	if p, ok := a.senders.Get(key, time.Now()); ok {
		return p
	}
	u := strings.TrimRight(in.Target.Extra["serviceUrl"], "/") + "/v3/conversations/" + component(in.Target.Conversation) +
		"/members/" + component(user)
	var m struct {
		Email             string `json:"email"`
		UserPrincipalName string `json:"userPrincipalName"`
		TenantID          string `json:"tenantId"`
		UserRole          string `json:"userRole"`
	}
	if err := a.do(ctx, conn, http.MethodGet, u, nil, &m); err != nil {
		return connectors.Person{}
	}
	p := connectors.Person{
		Email: cmp.Or(m.Email, m.UserPrincipalName),
		Outside: m.UserRole == "anonymous" ||
			(m.TenantID != "" && !slices.ContainsFunc(tenants(conn), func(t string) bool { return strings.EqualFold(t, m.TenantID) })),
	}
	a.senders.Put(key, p, time.Now())
	return p
}

func (a *Adapter) Send(ctx context.Context, conn connectors.Connection, to connectors.Target, text string) (string, error) {
	serviceURL := cmp.Or(to.Extra["serviceUrl"], a.extra, globalServiceURL)
	if !a.allowed(serviceURL) {
		return "", errors.New("teams: the reply has no Microsoft service URL")
	}
	if to.Conversation == "" || to.Conversation == connectors.AnyTarget {
		return "", errors.New("teams: no conversation to post to")
	}
	u := strings.TrimRight(serviceURL, "/") + "/v3/conversations/"
	if to.Thread != "" {
		// A reply in a channel thread goes to the thread's conversation, as
		// a reply to its root post.
		u += component(to.Conversation+";messageid="+to.Thread) + "/activities/" + component(to.Thread)
	} else {
		u += component(to.Conversation) + "/activities"
	}
	var first string
	for _, part := range connectors.Split(text, maxMessage) {
		msg := map[string]any{"type": "message", "text": part, "textFormat": "markdown"}
		if to.Thread != "" {
			msg["replyToId"] = to.Thread
		}
		var r struct {
			ID string `json:"id"`
		}
		if err := a.do(ctx, conn, http.MethodPost, u, msg, &r); err != nil {
			return first, fmt.Errorf("teams: posting the message: %w", err)
		}
		first = cmp.Or(first, r.ID)
	}
	return first, nil
}

// Fetch downloads a file sent with a message. A file sent in a chat comes
// from SharePoint at an address that holds its own short-lived key, so it
// is fetched without the bot's token. A pasted picture is on the Bot
// Connector, which wants it.
func (a *Adapter) Fetch(ctx context.Context, conn connectors.Connection, f connectors.Attachment, limit int64) ([]byte, error) {
	u, err := url.Parse(f.Ref)
	if err != nil {
		return nil, errors.New("teams: the file has no address")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	var b []byte
	switch {
	case a.sharePoint(u):
		b, err = web.Do(a.hc, req, "SharePoint", limit, func(status int, _ []byte) error {
			return fmt.Errorf("SharePoint answered %d %s", status, http.StatusText(status))
		})
	case a.allowed(f.Ref) || botFiles(u):
		app, cerr := credentials(conn)
		if cerr != nil {
			return nil, cerr
		}
		b, err = a.auth.Do(req, app, "the Bot Connector", limit)
	default:
		return nil, errors.New("teams: the file is not on a Microsoft address")
	}
	if errors.Is(err, web.ErrTooLarge) {
		return nil, web.FileTooLarge("teams", f.Name, limit)
	}
	return b, err
}

// sharePoint reports whether u is on SharePoint, where Teams keeps the
// files people send.
func (a *Adapter) sharePoint(u *url.URL) bool {
	if u.User != nil {
		return false
	}
	if a.extraFiles != "" {
		if e, err := url.Parse(a.extraFiles); err == nil && e.Scheme == u.Scheme && e.Host == u.Host {
			return true
		}
	}
	host := strings.ToLower(u.Hostname())
	return u.Scheme == "https" && (u.Port() == "" || u.Port() == "443") &&
		(strings.HasSuffix(host, ".sharepoint.com") || strings.HasSuffix(host, ".sharepoint.us"))
}

// botFiles reports whether u is where the Bot Connector keeps pasted
// pictures, besides the service URL.
func botFiles(u *url.URL) bool {
	return u.User == nil && u.Scheme == "https" && (u.Port() == "" || u.Port() == "443") &&
		strings.HasSuffix(strings.ToLower(u.Hostname()), ".asm.skype.com")
}

// maxMessage is the most of an answer one message takes. Teams refuses an
// activity over about 100 KB, counted in UTF-16.
const maxMessage = 12000

// do calls the Bot Connector with the bot's token.
func (a *Adapter) do(ctx context.Context, conn connectors.Connection, method, u string, in, out any) error {
	app, err := credentials(conn)
	if err != nil {
		return err
	}
	req, err := web.NewJSONRequest(ctx, method, u, in)
	if err != nil {
		return err
	}
	return a.auth.DoJSON(req, app, "the Bot Connector", 1<<20, out)
}

func credentials(conn connectors.Connection) (microsoft.App, error) {
	app := microsoft.App{
		Tenant:   cmp.Or(web.Value(conn, "tenant_id"), defaultTenant),
		ClientID: web.Value(conn, "app_id"),
		Secret:   web.Value(conn, "app_password"),
		Scope:    scope,
	}
	if app.ClientID == "" || app.Secret == "" {
		return app, errors.New("the app ID or app password is missing")
	}
	return app, nil
}

// tenants lists the tenants whose people may message the bot.
func tenants(conn connectors.Connection) []string {
	var out []string
	if t := web.Value(conn, "tenant_id"); t != "" {
		out = append(out, t)
	}
	for t := range strings.SplitSeq(web.Value(conn, "allowed_tenants"), ",") {
		if t = strings.TrimSpace(t); t != "" {
			out = append(out, t)
		}
	}
	return out
}

// fromTenant says whether an activity names a tenant, and only allowed ones.
// Teams puts it in two places; both must agree.
func fromTenant(act activity, allowed []string) bool {
	named := false
	for _, t := range []string{act.ChannelData.Tenant.ID, act.Conversation.TenantID} {
		if t == "" {
			continue
		}
		if !slices.ContainsFunc(allowed, func(a string) bool { return strings.EqualFold(a, t) }) {
			return false
		}
		named = true
	}
	return named
}

func (a *Adapter) Check(ctx context.Context, conn connectors.Connection) error {
	app, err := credentials(conn)
	if err != nil {
		return err
	}
	if len(tenants(conn)) == 0 {
		return errors.New("a multi-tenant bot needs the tenants whose people may message it, under Other tenants")
	}
	return a.auth.Check(ctx, app)
}

// allowed says whether a service URL is one of Microsoft's, so the bot's
// token is never sent anywhere else.
func (a *Adapter) allowed(s string) bool {
	u, err := url.Parse(s)
	if err != nil || u.User != nil || u.Host == "" {
		return false
	}
	if a.extra != "" {
		if e, err := url.Parse(a.extra); err == nil && e.Scheme == u.Scheme && e.Host == u.Host {
			return true
		}
	}
	if u.Scheme != "https" || (u.Port() != "" && u.Port() != "443") {
		return false
	}
	host := strings.ToLower(u.Hostname())
	if host == "smba.trafficmanager.net" {
		return true
	}
	for _, suffix := range []string{".botframework.com", ".botframework.us", ".botframework.azure.us", ".teams.microsoft.com", ".teams.microsoft.us"} {
		if strings.HasSuffix(host, suffix) {
			return true
		}
	}
	return false
}

func sameURL(a, b string) bool {
	return strings.EqualFold(strings.TrimRight(a, "/"), strings.TrimRight(b, "/"))
}

// component escapes a path segment as Bot Framework's SDKs do, since
// conversation ids hold characters such as ':' and ';'.
func component(s string) string {
	return strings.ReplaceAll(url.QueryEscape(s), "+", "%20")
}
