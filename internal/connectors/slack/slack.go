// Package slack connects agents to Slack through a Slack app: messages
// arrive through the Events API and replies go out with chat.postMessage.
// Files sent with a message are fetched with the bot token, and a thread's
// earlier messages read with conversations.replies.
//
// Endpoints:
//   - "api": the Web API base, default https://slack.com/api
//   - "files": where files are downloaded from, default https://files.slack.com
package slack

import (
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/bespinian/keera-agents/internal/connectors"
	"github.com/bespinian/keera-agents/internal/connectors/internal/markup"
	"github.com/bespinian/keera-agents/internal/connectors/internal/web"
)

const (
	// maxAge is how old a signed request may be, against replays. Slack
	// recommends five minutes.
	maxAge = 5 * time.Minute
	// lookupTimeout bounds the user and channel lookups in Receive: Slack
	// wants its answer within three seconds, or it retries.
	lookupTimeout = 2 * time.Second
	lookupTTL     = 10 * time.Minute
)

// setup creates the app from a manifest. The manifest leaves out the events:
// Slack wants a request URL with them, which exists only once the connector
// is saved, and Slack checks it with a signed request that passes only once
// the signing secret is stored.
const setup = "1. At [api.slack.com/apps](https://api.slack.com/apps), choose **Create an App**, then **Paste a manifest**.\n" +
	"2. Pick your workspace and paste this manifest. Change the name if you like.\n" +
	"   ```yaml\n" +
	"   display_information:\n" +
	"     name: Keera Agent\n" +
	"   features:\n" +
	"     app_home:\n" +
	"       messages_tab_enabled: true\n" +
	"       messages_tab_read_only_enabled: false\n" +
	"     bot_user:\n" +
	"       display_name: Keera Agent\n" +
	"       always_online: true\n" +
	"   oauth_config:\n" +
	"     scopes:\n" +
	"       bot:\n" +
	"         - app_mentions:read\n" +
	"         - channels:read\n" +
	"         - channels:history\n" +
	"         - chat:write\n" +
	"         - files:read\n" +
	"         - groups:history\n" +
	"         - groups:read\n" +
	"         - im:history\n" +
	"         - mpim:history\n" +
	"         - users:read\n" +
	"         - users:read.email\n" +
	"   ```\n" +
	"3. Under **Install App**, install it to your workspace, and copy the **Bot User OAuth Token** into Bot token.\n" +
	"4. Under **Basic Information**, copy the **Signing Secret** into Signing secret. Save this connector.\n" +
	"5. Under **Event Subscriptions**, turn events on and set the **Request URL** to {webhook}. " +
	"Under **Subscribe to bot events**, add `app_mention` and `message.im`. Save, and reinstall the app if Slack asks.\n" +
	"6. In each channel the bot should answer in, type `/invite @` and the app's name.\n\n" +
	"An app made from an older version of this manifest may lack `channels:history`, `groups:history`, `mpim:history` and `files:read`. " +
	"Add them under **OAuth & Permissions** and reinstall the app, so agents see the files sent to them and what was said in a thread before they were asked."

// Adapter is the Slack chat adapter.
type Adapter struct {
	hc     *http.Client
	api    string
	files  string
	people *web.Cache[connectors.Person]
	labels *web.Cache[string]
	names  *web.Cache[string]
	bots   *web.Cache[identity]
}

func New(opts connectors.Options) *Adapter {
	return &Adapter{
		hc:     web.Client(opts),
		api:    web.Endpoint(opts, "api", "https://slack.com/api"),
		files:  web.Endpoint(opts, "files", "https://files.slack.com"),
		people: web.NewCache[connectors.Person](lookupTTL, 10000),
		labels: web.NewCache[string](lookupTTL, 10000),
		names:  web.NewCache[string](lookupTTL, 10000),
		bots:   web.NewCache[identity](lookupTTL, 1000),
	}
}

func (a *Adapter) Descriptor() connectors.Descriptor {
	return connectors.Descriptor{
		Kind:     connectors.Slack,
		Label:    "Slack",
		Vendor:   "Slack",
		Category: "Chat",
		Summary:  "Agents answer when mentioned in channels and in direct messages.",
		Fields: []connectors.Field{
			{
				Name: "bot_token", Label: "Bot token", Secret: true, Required: true,
				Help: "The Bot User OAuth Token, under Install App, starting with xoxb-.",
			},
			{
				Name: "signing_secret", Label: "Signing secret", Secret: true, Required: true,
				Help: "From Basic Information, under App Credentials. It proves events come from Slack.",
			},
		},
		Setup:       setup,
		TargetLabel: "Channel ID",
		TargetHelp:  "C0123… for a channel, a person's U0123… for their direct messages with the bot, or * for every channel the bot is in and its direct messages.",
	}
}

// result is the envelope every Web API answer has.
type result struct {
	OK    bool   `json:"ok"`
	Error string `json:"error"`
}

// call calls a Web API method: a GET with query when body is nil, a JSON
// POST otherwise. A Slack error comes back as *apiError.
func (a *Adapter) call(ctx context.Context, token, method string, query url.Values, body, out any) error {
	u := web.WithQuery(a.api+"/"+method, query)
	verb := http.MethodGet
	if body != nil {
		verb = http.MethodPost
	}
	req, err := web.NewJSONRequest(ctx, verb, u, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	b, err := web.Do(a.hc, req, "Slack", 4<<20, func(status int, _ []byte) error {
		return &apiError{Method: method, Code: fmt.Sprintf("%d %s", status, http.StatusText(status))}
	})
	if err != nil {
		return err
	}
	var r result
	if err := json.Unmarshal(b, &r); err != nil {
		return fmt.Errorf("slack: %s: unreadable answer: %w", method, err)
	}
	if !r.OK {
		return &apiError{Method: method, Code: r.Error}
	}
	if out != nil {
		return json.Unmarshal(b, out)
	}
	return nil
}

type apiError struct {
	Method string
	Code   string
}

func (e *apiError) Error() string { return "slack: " + e.Method + ": " + e.Code }

func (a *Adapter) Check(ctx context.Context, conn connectors.Connection) error {
	token := web.Value(conn, "bot_token")
	switch {
	case token == "":
		return errors.New("the bot token is missing")
	case !strings.HasPrefix(token, "xoxb-"):
		return errors.New("the bot token must start with xoxb-")
	case web.Value(conn, "signing_secret") == "":
		return errors.New("the signing secret is missing")
	}
	var r struct {
		User string `json:"user"`
	}
	err := a.call(ctx, token, "auth.test", nil, struct{}{}, &r)
	if ae, ok := errors.AsType[*apiError](err); ok {
		// These are sentences for the administrator, so they start with
		// the service's name.
		switch ae.Code {
		case "invalid_auth", "not_authed":
			return fmt.Errorf("Slack says the bot token is invalid (%s)", ae.Code) //nolint:staticcheck
		case "token_revoked", "token_expired":
			return fmt.Errorf("Slack says the bot token is no longer valid; reinstall the app (%s)", ae.Code) //nolint:staticcheck
		case "account_inactive":
			return fmt.Errorf("Slack says the app was uninstalled or its account deactivated (%s)", ae.Code) //nolint:staticcheck
		default:
			return fmt.Errorf("Slack refused the bot token (%s)", ae.Code) //nolint:staticcheck
		}
	}
	return err
}

type envelope struct {
	Type           string          `json:"type"`
	Challenge      string          `json:"challenge"`
	EventID        string          `json:"event_id"`
	TeamID         string          `json:"team_id"`
	EnterpriseID   string          `json:"enterprise_id"`
	Event          event           `json:"event"`
	Authorizations []authorization `json:"authorizations"`
}

type authorization struct {
	UserID       string `json:"user_id"`
	IsBot        bool   `json:"is_bot"`
	TeamID       string `json:"team_id"`
	EnterpriseID string `json:"enterprise_id"`
}

// bot is the app's bot user the event was delivered for, or zero if Slack
// named none.
func (env envelope) bot() authorization {
	for _, au := range env.Authorizations {
		if au.IsBot {
			return au
		}
	}
	return authorization{}
}

// workspace is the Slack workspace the app is installed in, and its
// Enterprise Grid organisation if it has one.
type workspace struct{ team, enterprise string }

func workspaceOf(env envelope) workspace {
	bot := env.bot()
	return workspace{team: cmp.Or(bot.TeamID, env.TeamID), enterprise: cmp.Or(bot.EnterpriseID, env.EnterpriseID)}
}

type event struct {
	Type        string `json:"type"`
	Subtype     string `json:"subtype"`
	User        string `json:"user"`
	BotID       string `json:"bot_id"`
	Text        string `json:"text"`
	Channel     string `json:"channel"`
	ChannelType string `json:"channel_type"`
	TS          string `json:"ts"`
	ThreadTS    string `json:"thread_ts"`
	Files       []file `json:"files"`
}

type file struct {
	Name     string `json:"name"`
	Title    string `json:"title"`
	Mimetype string `json:"mimetype"`
	Size     int64  `json:"size"`
	// Mode is "hosted" for a file uploaded to Slack. Others, such as
	// "external" for a link to Google Drive or "tombstone" for a deleted
	// one, have nothing to download.
	Mode               string `json:"mode"`
	URLPrivateDownload string `json:"url_private_download"`
	URLPrivate         string `json:"url_private"`
}

// attachments are the files of a message. Those with nothing to download
// are only named, so the agent can say why it did not read them; a deleted
// one is left out.
func attachments(files []file) []connectors.Attachment {
	var out []connectors.Attachment
	for _, f := range files {
		a := connectors.Attachment{Name: cmp.Or(f.Name, f.Title, "file"), MimeType: f.Mimetype, Size: f.Size}
		a.Ref = cmp.Or(f.URLPrivateDownload, f.URLPrivate)
		switch {
		case f.Mode == "tombstone":
			continue
		case f.Mode == "external":
			a.Ref, a.Skipped = "", "it is a link to a file kept elsewhere, such as Google Drive, which the bot cannot read; ask for it to be uploaded to Slack instead"
		case f.Mode != "" && f.Mode != "hosted" && f.Mode != "snippet" && f.Mode != "post":
			a.Ref, a.Skipped = "", "Slack does not let the bot download this kind of file"
		case a.Ref == "":
			a.Skipped = "Slack gave no address to download it from"
		}
		out = append(out, a)
	}
	return out
}

func (a *Adapter) Receive(ctx context.Context, conn connectors.Connection, r *http.Request, body []byte) (connectors.Receipt, error) {
	if !a.verify(web.Value(conn, "signing_secret"), r.Header, body) {
		return connectors.Receipt{}, connectors.ErrUnverified
	}
	var env envelope
	if err := json.Unmarshal(body, &env); err != nil {
		return connectors.Receipt{}, fmt.Errorf("slack: reading the event: %w", err)
	}
	switch env.Type {
	case "url_verification":
		b, _ := json.Marshal(map[string]string{"challenge": env.Challenge})
		return connectors.Receipt{Response: connectors.Response{Status: http.StatusOK, ContentType: "application/json", Body: b}}, nil
	case "event_callback":
	default:
		return connectors.Receipt{}, nil
	}
	in, ok := parse(env)
	if !ok {
		return connectors.Receipt{}, nil
	}
	a.lookup(ctx, conn, &in, env.Event.User, workspaceOf(env))
	in.Sender.ID = env.Event.User
	return connectors.Receipt{Messages: []connectors.Inbound{in}}, nil
}

// verify checks Slack's v0 signature, an HMAC of the timestamp and body.
func (a *Adapter) verify(secret string, h http.Header, body []byte) bool {
	ts := h.Get("X-Slack-Request-Timestamp")
	sig := h.Get("X-Slack-Signature")
	if secret == "" || ts == "" || !strings.HasPrefix(sig, "v0=") {
		return false
	}
	sec, err := strconv.ParseInt(ts, 10, 64)
	if err != nil {
		return false
	}
	if age := time.Since(time.Unix(sec, 0)); age > maxAge || age < -maxAge {
		return false
	}
	got, err := hex.DecodeString(sig[3:])
	if err != nil {
		return false
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte("v0:" + ts + ":"))
	mac.Write(body)
	return hmac.Equal(got, mac.Sum(nil))
}

var (
	mention  = regexp.MustCompile(`<@([A-Z0-9]+)(\|[^>]*)?>`)
	entities = strings.NewReplacer("&lt;", "<", "&gt;", ">", "&amp;", "&")
)

// parse picks the messages meant for the bot: mentions in channels and
// anything in its direct messages, never its own or another bot's.
func parse(env envelope) (connectors.Inbound, bool) {
	ev := env.Event
	botUser := env.bot().UserID
	direct := ev.ChannelType == "im" || strings.HasPrefix(ev.Channel, "D")
	switch {
	case ev.Type == "app_mention":
	case ev.Type == "message" && ev.ChannelType == "im":
	default:
		return connectors.Inbound{}, false
	}
	// Edits, deletions, joins and bot posts arrive as subtypes. A file with
	// a caption and a reply also sent to the channel are still a person
	// talking to the bot.
	if ev.Subtype != "" && ev.Subtype != "file_share" && ev.Subtype != "thread_broadcast" {
		return connectors.Inbound{}, false
	}
	if ev.BotID != "" || ev.User == "" || (botUser != "" && ev.User == botUser) || ev.Channel == "" {
		return connectors.Inbound{}, false
	}
	text := mention.ReplaceAllStringFunc(ev.Text, func(m string) string {
		id := mention.FindStringSubmatch(m)[1]
		if id == botUser || (botUser == "" && ev.Type == "app_mention" && strings.HasPrefix(strings.TrimSpace(ev.Text), m)) {
			return ""
		}
		return m
	})
	text = strings.TrimSpace(entities.Replace(text))
	files := attachments(ev.Files)
	if text == "" && len(files) == 0 {
		return connectors.Inbound{}, false
	}
	// Replies in a channel go in the thread, starting one if need be. In a
	// direct message a top-level reply reads more naturally.
	thread := ev.ThreadTS
	if thread == "" && !direct {
		thread = ev.TS
	}
	// channel+ts names the message itself, so the app_mention and message
	// events Slack can send for one post collapse into one, as do retries.
	id := env.EventID
	if ev.TS != "" {
		id = ev.Channel + "/" + ev.TS
	}
	return connectors.Inbound{
		Target:    connectors.Target{Conversation: ev.Channel, Thread: thread},
		Text:      text,
		MessageID: id,
		Direct:    direct,
		Files:     files,
	}, true
}

// lookup fills in the sender's email and the channel's name. Failures leave
// them empty: without an email the message is refused upstream, which is
// the right outcome when Slack will not say who sent it.
func (a *Adapter) lookup(ctx context.Context, conn connectors.Connection, in *connectors.Inbound, user string, ws workspace) {
	token := web.Value(conn, "bot_token")
	if token == "" {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, lookupTimeout)
	defer cancel()
	var wg sync.WaitGroup
	wg.Go(func() { in.Sender = a.person(ctx, conn.ID, token, user, ws) })
	if !in.Direct {
		wg.Go(func() { in.ConversationLabel = a.channelName(ctx, conn.ID, token, in.Target.Conversation) })
	}
	wg.Wait()
}

// person looks up who sent a message. Someone from another workspace, as in
// a Slack Connect channel, is marked Outside: their workspace's admins set
// their email, so it says nothing about who they are here.
func (a *Adapter) person(ctx context.Context, connID, token, user string, ws workspace) connectors.Person {
	key := connID + "/" + user
	if p, ok := a.people.Get(key, time.Now()); ok {
		return p
	}
	var r struct {
		User struct {
			TeamID         string `json:"team_id"`
			EnterpriseUser struct {
				EnterpriseID string `json:"enterprise_id"`
			} `json:"enterprise_user"`
			Profile struct {
				Email string `json:"email"`
			} `json:"profile"`
		} `json:"user"`
	}
	if a.call(ctx, token, "users.info", url.Values{"user": {user}}, nil, &r) != nil {
		return connectors.Person{}
	}
	u := r.User
	inside := (ws.team != "" && u.TeamID == ws.team) ||
		(ws.enterprise != "" && (u.EnterpriseUser.EnterpriseID == ws.enterprise || u.TeamID == ws.enterprise))
	p := connectors.Person{Email: u.Profile.Email}
	if !inside {
		p = connectors.Person{Outside: true}
	}
	a.people.Put(key, p, time.Now())
	return p
}

func (a *Adapter) channelName(ctx context.Context, connID, token, channel string) string {
	key := connID + "/" + channel
	if l, ok := a.labels.Get(key, time.Now()); ok {
		return l
	}
	var r struct {
		Channel struct {
			Name string `json:"name"`
		} `json:"channel"`
	}
	if a.call(ctx, token, "conversations.info", url.Values{"channel": {channel}}, nil, &r) != nil || r.Channel.Name == "" {
		return ""
	}
	l := "#" + r.Channel.Name
	a.labels.Put(key, l, time.Now())
	return l
}

// maxChannels bounds the picker's list. Paging stops there, so a huge
// workspace still answers quickly.
const maxChannels = 2000

func (a *Adapter) Channels(ctx context.Context, conn connectors.Connection) ([]connectors.Channel, error) {
	token, err := botToken(conn)
	if err != nil {
		return nil, err
	}
	var out []connectors.Channel
	cursor := ""
	for len(out) < maxChannels {
		q := url.Values{
			"types":            {"public_channel,private_channel"},
			"exclude_archived": {"true"},
			"limit":            {"200"},
		}
		if cursor != "" {
			q.Set("cursor", cursor)
		}
		var r struct {
			Channels []struct {
				ID        string `json:"id"`
				Name      string `json:"name"`
				IsPrivate bool   `json:"is_private"`
			} `json:"channels"`
			Meta struct {
				NextCursor string `json:"next_cursor"`
			} `json:"response_metadata"`
		}
		// users.conversations, unlike conversations.list, lists only the
		// channels the bot is in: the only ones it can post in.
		if err := a.call(ctx, token, "users.conversations", q, nil, &r); err != nil {
			return nil, err
		}
		for _, c := range r.Channels {
			out = append(out, connectors.Channel{ID: c.ID, Name: "#" + c.Name, Private: c.IsPrivate})
		}
		if cursor = r.Meta.NextCursor; cursor == "" {
			break
		}
	}
	return out, nil
}

// Direct returns the person's user id. chat.postMessage takes it as a
// channel and posts in their direct messages with the bot, so no scope to
// open that conversation is needed.
func (a *Adapter) Direct(ctx context.Context, conn connectors.Connection, email string) (connectors.Channel, error) {
	token, err := botToken(conn)
	if err != nil {
		return connectors.Channel{}, err
	}
	var r struct {
		User struct {
			ID string `json:"id"`
		} `json:"user"`
	}
	err = a.call(ctx, token, "users.lookupByEmail", url.Values{"email": {email}}, nil, &r)
	if ae, ok := errors.AsType[*apiError](err); ok && ae.Code == "users_not_found" {
		return connectors.Channel{}, fmt.Errorf("Slack has nobody with the email %s", email) //nolint:staticcheck
	}
	if err != nil {
		return connectors.Channel{}, err
	}
	return connectors.Channel{ID: r.User.ID, Name: "Direct messages", Direct: true}, nil
}

// botToken is the connection's bot token, which every call to Slack needs.
func botToken(conn connectors.Connection) (string, error) {
	token := web.Value(conn, "bot_token")
	if token == "" {
		return "", errors.New("slack: the bot token is missing")
	}
	return token, nil
}

func (a *Adapter) Send(ctx context.Context, conn connectors.Connection, to connectors.Target, text string) (string, error) {
	token, err := botToken(conn)
	if err != nil {
		return "", err
	}
	if to.Conversation == "" || to.Conversation == connectors.AnyTarget {
		return "", errors.New("slack: no channel to post to")
	}
	var first string
	for _, part := range connectors.Split(text, maxMessage) {
		msg := map[string]any{
			"channel": to.Conversation,
			"text":    markup.Mrkdwn(part, true),
			"mrkdwn":  true,
		}
		if to.Thread != "" {
			msg["thread_ts"] = to.Thread
		}
		var r struct {
			TS string `json:"ts"`
		}
		if err := a.call(ctx, token, "chat.postMessage", nil, msg, &r); err != nil {
			return first, err
		}
		first = cmp.Or(first, r.TS)
	}
	return first, nil
}

// maxMessage is the most of an answer one message takes. Slack cuts text
// past 40,000 characters; parts this size also leave room for escaping.
const maxMessage = 12000
