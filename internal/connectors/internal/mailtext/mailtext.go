// Package mailtext holds what the mail adapters share: reading a body sent
// in an older charset or as HTML, keeping a body short enough for the
// model, checking the addresses an agent writes to, and telling mail no
// person wrote.
package mailtext

import (
	"fmt"
	"html"
	"net/mail"
	"regexp"
	"strings"

	"github.com/bespinian/keera-agents/internal/connectors/internal/web"
)

// maxRecipients is per field: an agent writing to more is more likely a
// mistake.
const maxRecipients = 50

var blankLines = regexp.MustCompile(`\n[ \t]*(\n[ \t]*){2,}`)

// Body keeps a body to n bytes, and to no more than one blank line in
// a row, as text converted from HTML often has.
func Body(s string, n int) string {
	s = strings.TrimSpace(blankLines.ReplaceAllString(strings.ReplaceAll(s, "\r\n", "\n"), "\n\n"))
	return web.Cut(s, n, "\n[cut]")
}

// Addresses checks the addresses the model gives in one field, such as
// "to". Each may name the person too, such as "Ada <ada@example.com>".
func Addresses(field string, list []string) ([]*mail.Address, error) {
	if len(list) > maxRecipients {
		return nil, fmt.Errorf("%s has more than %d addresses", field, maxRecipients)
	}
	out := make([]*mail.Address, 0, len(list))
	for _, s := range list {
		addr, err := mail.ParseAddress(strings.TrimSpace(s))
		if err != nil {
			return nil, fmt.Errorf("%q in %s is not an email address", s, field)
		}
		out = append(out, addr)
	}
	return out, nil
}

var (
	hidden = regexp.MustCompile(`(?is)<(script|style|head)\b.*?</(script|style|head)>`)
	breaks = regexp.MustCompile(`(?i)<br\s*/?>|</(p|div|li|tr|h[1-6]|blockquote)>`)
	items  = regexp.MustCompile(`(?i)<li\b[^>]*>`)
	tags   = regexp.MustCompile(`<[^>]*>`)
	spaces = regexp.MustCompile(`[ \t\x{a0}]+`)
)

// HTML turns an HTML body into text good enough to read: paragraphs, line
// breaks and list items kept, everything else dropped.
func HTML(s string) string {
	s = hidden.ReplaceAllString(s, "")
	s = breaks.ReplaceAllString(s, "\n")
	s = items.ReplaceAllString(s, "- ")
	s = html.UnescapeString(tags.ReplaceAllString(s, ""))
	return spaces.ReplaceAllString(s, " ")
}

// AutomaticHeaders are the headers Automatic reads.
var AutomaticHeaders = []string{"Auto-Submitted", "Precedence", "X-Autoreply", "X-Autorespond", "List-Unsubscribe"}

// Automatic reports whether a message is one no person wrote: an
// out-of-office reply, a bounce, a newsletter or a mailing list's. Answering
// such mail can start a loop of replies. header returns a header's value,
// or empty; from is the sender's address.
func Automatic(from string, header func(name string) string) bool {
	// RFC 3834: anything but "no" is sent by a machine.
	if v := strings.ToLower(strings.TrimSpace(header("Auto-Submitted"))); v != "" && v != "no" {
		return true
	}
	switch strings.ToLower(strings.TrimSpace(header("Precedence"))) {
	case "bulk", "list", "junk", "auto_reply":
		return true
	}
	if header("X-Autoreply") != "" || header("X-Autorespond") != "" || header("List-Unsubscribe") != "" {
		return true
	}
	from = strings.ToLower(from)
	if a, err := mail.ParseAddress(from); err == nil {
		from = a.Address
	}
	local, _, _ := strings.Cut(from, "@")
	return local == "mailer-daemon" || local == "postmaster"
}
