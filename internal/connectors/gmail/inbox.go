package gmail

import (
	"context"
	"net/http"
	"net/mail"
	"net/url"
	"slices"
	"strconv"
	"time"

	"github.com/bespinian/keera-agents/internal/connectors"
	"github.com/bespinian/keera-agents/internal/connectors/internal/mailtext"
	"github.com/bespinian/keera-agents/internal/connectors/internal/workspace"
)

var _ connectors.Inbox = (*Adapter)(nil)

const (
	// maxNew bounds the mail one check returns; the rest comes next time.
	maxNew = 20
	// maxListed bounds the ids one check lists, newest first, to find the
	// oldest new ones.
	maxListed = 500
)

// NewMail lists the inbox's mail received since the cursor, in seconds
// since 1970. The cursor's own second is asked again, as mail of that
// second may arrive after a check; the caller makes one task per message.
func (a *Adapter) NewMail(ctx context.Context, conn connectors.Connection, target, cursor string) ([]connectors.Mail, string, error) {
	s, err := workspace.Person(conn, target, "mailbox")
	if err != nil {
		return nil, "", err
	}
	since, err := strconv.ParseInt(cursor, 10, 64)
	if err != nil {
		// A new watch, or a cursor of another kind: start from now.
		return nil, strconv.FormatInt(time.Now().Unix(), 10), nil
	}
	// Gmail lists the newest first, so all new ids are listed, up to a
	// bound, and the oldest are read.
	var ids []string
	q := url.Values{"q": {"in:inbox -from:me after:" + strconv.FormatInt(since-1, 10)}, "maxResults": {"100"}}
	for len(ids) < maxListed {
		var list struct {
			Messages []struct {
				ID string `json:"id"`
			} `json:"messages"`
			Next string `json:"nextPageToken"`
		}
		if err := a.call(ctx, s, http.MethodGet, "/messages", q, nil, &list); err != nil {
			return nil, "", err
		}
		for _, m := range list.Messages {
			ids = append(ids, m.ID)
		}
		if list.Next == "" {
			break
		}
		q.Set("pageToken", list.Next)
	}
	more := len(ids) > maxNew
	ids = ids[max(0, len(ids)-maxNew):]
	headers := append([]string{"From", "Subject"}, mailtext.AutomaticHeaders...)
	out := []connectors.Mail{}
	next := since
	for _, id := range ids {
		m, err := a.get(ctx, s, id, "metadata", headers...)
		if err != nil {
			return nil, "", err
		}
		ms, _ := strconv.ParseInt(m.InternalDate, 10, 64)
		received := time.UnixMilli(ms).UTC()
		from := m.Payload.header("From")
		address := from
		if addr, err := mail.ParseAddress(from); err == nil {
			address = addr.Address
		}
		out = append(out, connectors.Mail{
			ID: m.ID, From: from, Subject: m.Payload.header("Subject"), Received: received,
			Automatic: mailtext.Automatic(address, m.Payload.header),
		})
		next = max(next, received.Unix())
	}
	slices.SortStableFunc(out, func(x, y connectors.Mail) int { return x.Received.Compare(y.Received) })
	// More mail than one check takes, all of one second, would be asked
	// for again and again; the next check starts after it instead.
	if more && next == since {
		next++
	}
	return out, strconv.FormatInt(next, 10), nil
}
