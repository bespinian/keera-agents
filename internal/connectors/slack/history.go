package slack

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/bespinian/keera-agents/internal/connectors"
	"github.com/bespinian/keera-agents/internal/connectors/internal/web"
)

// Fetch downloads a file sent with a message. Its address came in the
// signed event, and the bot token goes only to Slack's own hosts.
func (a *Adapter) Fetch(ctx context.Context, conn connectors.Connection, f connectors.Attachment, limit int64) ([]byte, error) {
	token, err := botToken(conn)
	if err != nil {
		return nil, err
	}
	u, err := url.Parse(f.Ref)
	if err != nil || !a.filesHost(u) {
		return nil, errors.New("slack: the file is not on Slack")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := web.Send(a.hc, req, "Slack", func(status int, _ []byte) error {
		return fmt.Errorf("Slack answered %d %s", status, http.StatusText(status)) //nolint:staticcheck
	})
	if err != nil {
		return nil, err
	}
	// Without files:read, Slack answers with its sign-in page.
	if ct, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type")); ct == "text/html" && !strings.HasPrefix(f.MimeType, "text/html") {
		_ = resp.Body.Close()
		return nil, errors.New("Slack did not hand the file over; the app may lack the files:read scope") //nolint:staticcheck
	}
	b, err := web.ReadBody(resp, limit)
	if errors.Is(err, web.ErrTooLarge) {
		return nil, web.FileTooLarge("slack", f.Name, limit)
	}
	return b, err
}

// filesHost reports whether u is on a host Slack serves files from.
func (a *Adapter) filesHost(u *url.URL) bool {
	if u.User != nil {
		return false
	}
	if a.files != nil && u.Scheme == a.files.Scheme && u.Host == a.files.Host {
		return true
	}
	return u.Scheme == "https" && (u.Port() == "" || u.Port() == "443") && strings.HasSuffix(strings.ToLower(u.Hostname()), ".slack.com")
}

// identity is who the bot is: its user, and the bot its app posts as.
type identity struct{ user, bot string }

func (a *Adapter) identity(ctx context.Context, connID, token string) (identity, error) {
	if id, ok := a.bots.Get(connID, time.Now()); ok {
		return id, nil
	}
	var r struct {
		UserID string `json:"user_id"`
		BotID  string `json:"bot_id"`
	}
	if err := a.call(ctx, token, "auth.test", nil, struct{}{}, &r); err != nil {
		return identity{}, err
	}
	id := identity{user: r.UserID, bot: r.BotID}
	a.bots.Put(connID, id, time.Now())
	return id, nil
}

type reply struct {
	User       string `json:"user"`
	BotID      string `json:"bot_id"`
	Username   string `json:"username"`
	Text       string `json:"text"`
	Files      []file `json:"files"`
	BotProfile struct {
		Name string `json:"name"`
	} `json:"bot_profile"`
}

// maxReplies is how many of a thread's messages are read, from its start.
// The prompt keeps the latest of them.
const maxReplies = 200

// maxNames bounds the people looked up by name for one thread; the rest
// keep their user ids.
const maxNames = 20

// Thread returns the messages of the thread in the message's channel since
// the bot last posted in it, up to the message.
func (a *Adapter) Thread(ctx context.Context, conn connectors.Connection, in connectors.Inbound) ([]connectors.Said, error) {
	channel, ts, ok := strings.Cut(in.MessageID, "/")
	// A message that starts a thread has nothing before it.
	if !ok || in.Target.Thread == "" || in.Target.Thread == ts {
		return nil, nil
	}
	token, err := botToken(conn)
	if err != nil {
		return nil, err
	}
	me, err := a.identity(ctx, conn.ID, token)
	if err != nil {
		return nil, err
	}
	var r struct {
		Messages []reply `json:"messages"`
	}
	q := url.Values{
		"channel": {channel}, "ts": {in.Target.Thread}, "latest": {ts},
		"inclusive": {"false"}, "limit": {fmt.Sprint(maxReplies)},
	}
	if err := a.call(ctx, token, "conversations.replies", q, nil, &r); err != nil {
		return nil, err
	}
	msgs := r.Messages
	for i, m := range msgs {
		if m.User == me.user || (me.bot != "" && m.BotID == me.bot) {
			msgs = r.Messages[i+1:]
		}
	}
	names := map[string]string{}
	name := func(user string) string {
		if n, ok := names[user]; ok {
			return n
		}
		n := user
		if len(names) < maxNames {
			n = cmp.Or(a.name(ctx, conn.ID, token, user), user)
		}
		names[user] = n
		return n
	}
	out := make([]connectors.Said, 0, len(msgs))
	for _, m := range msgs {
		text := mention.ReplaceAllStringFunc(m.Text, func(s string) string {
			return "@" + name(mention.FindStringSubmatch(s)[1])
		})
		text = entities.Replace(text)
		for _, f := range m.Files {
			text += "\n[file: " + cmp.Or(f.Name, f.Title, "unnamed") + "]"
		}
		author := cmp.Or(m.BotProfile.Name, m.Username)
		if m.User != "" && m.BotID == "" {
			author = name(m.User)
		}
		out = append(out, connectors.Said{Author: cmp.Or(author, "unknown"), Text: strings.TrimSpace(text)})
	}
	return out, nil
}

// name is a person's name in Slack, or "" when it cannot be had.
func (a *Adapter) name(ctx context.Context, connID, token, user string) string {
	key := connID + "/" + user
	if n, ok := a.names.Get(key, time.Now()); ok {
		return n
	}
	var r struct {
		User struct {
			RealName string `json:"real_name"`
			Name     string `json:"name"`
			Profile  struct {
				RealName    string `json:"real_name"`
				DisplayName string `json:"display_name"`
			} `json:"profile"`
		} `json:"user"`
	}
	if a.call(ctx, token, "users.info", url.Values{"user": {user}}, nil, &r) != nil {
		return ""
	}
	n := cmp.Or(r.User.RealName, r.User.Profile.RealName, r.User.Profile.DisplayName, r.User.Name)
	a.names.Put(key, n, time.Now())
	return n
}
