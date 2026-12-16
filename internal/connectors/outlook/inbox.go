package outlook

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/bespinian/keera-agents/internal/connectors"
	"github.com/bespinian/keera-agents/internal/connectors/internal/exchange"
	"github.com/bespinian/keera-agents/internal/connectors/internal/mailtext"
	"github.com/bespinian/keera-agents/internal/connectors/internal/microsoft"
)

var _ connectors.Inbox = (*Adapter)(nil)

// maxNew bounds the mail one check returns; the rest comes next time.
const maxNew = 20

// NewMail lists the inbox's mail received since the cursor, a time. The
// cursor's own second is asked again, as mail of that second may arrive
// after a check; the caller makes one task per message.
func (a *Adapter) NewMail(ctx context.Context, conn connectors.Connection, target, cursor string) ([]connectors.Mail, string, error) {
	app, err := microsoft.AppOf(conn, exchange.Scope)
	if err != nil {
		return nil, "", err
	}
	box, err := exchange.Mailbox(conn, target)
	if err != nil {
		return nil, "", err
	}
	since, err := time.Parse(time.RFC3339, cursor)
	if err != nil {
		// A new watch, or a cursor of another kind: start from now.
		return nil, time.Now().UTC().Format(time.RFC3339), nil
	}
	q := map[string]string{
		// Graph wants the $orderby property in the $filter.
		"$filter":  "receivedDateTime ge " + since.UTC().Format(time.RFC3339),
		"$orderby": "receivedDateTime asc",
		"$top":     strconv.Itoa(maxNew),
		"$select":  "id,subject,from,receivedDateTime,internetMessageHeaders",
	}
	var r struct {
		Value []struct {
			ID               string              `json:"id"`
			Subject          string              `json:"subject"`
			From             *exchange.Recipient `json:"from"`
			ReceivedDateTime time.Time           `json:"receivedDateTime"`
			Headers          []struct {
				Name  string `json:"name"`
				Value string `json:"value"`
			} `json:"internetMessageHeaders"`
		} `json:"value"`
	}
	if err := a.box.Call(ctx, app, box, http.MethodGet, "/mailFolders/inbox/messages", q, nil, &r); err != nil {
		return nil, "", err
	}
	out := []connectors.Mail{}
	next := since
	for _, m := range r.Value {
		var from, address string
		if m.From != nil {
			from, address = m.From.String(), m.From.EmailAddress.Address
		}
		header := func(name string) string {
			for _, h := range m.Headers {
				if strings.EqualFold(h.Name, name) {
					return h.Value
				}
			}
			return ""
		}
		out = append(out, connectors.Mail{
			ID: m.ID, From: from, Subject: m.Subject, Received: m.ReceivedDateTime,
			Automatic: mailtext.Automatic(address, header),
		})
		if m.ReceivedDateTime.After(next) {
			next = m.ReceivedDateTime
		}
	}
	// A full page all of one second would be asked for again and again;
	// the next check starts after it instead.
	if len(r.Value) == maxNew && next.Equal(since) {
		next = next.Add(time.Second)
	}
	return out, next.UTC().Format(time.RFC3339), nil
}
