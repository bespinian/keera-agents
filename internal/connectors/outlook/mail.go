package outlook

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"html"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/bespinian/keera-agents/internal/connectors"
	"github.com/bespinian/keera-agents/internal/connectors/internal/apitool"
	"github.com/bespinian/keera-agents/internal/connectors/internal/exchange"
	"github.com/bespinian/keera-agents/internal/connectors/internal/mailtext"
	"github.com/bespinian/keera-agents/internal/connectors/internal/microsoft"
	"github.com/bespinian/keera-agents/internal/connectors/internal/web"
)

const (
	// maxBody bounds a message body read, in bytes, so one long thread
	// does not fill the model's context.
	maxBody       = 20000
	messageFields = "id,from,toRecipients,subject,receivedDateTime,isRead,bodyPreview"
)

func (a *Adapter) toolSet() apitool.Set {
	recipients := `"to":{"type":"array","items":{"type":"string"},"description":"Email addresses."},
				"cc":{"type":"array","items":{"type":"string"}},
				"bcc":{"type":"array","items":{"type":"string"}}`
	attachments := `"attachments":{"type":"array","items":{"type":"string"},"description":"Paths of files in your workspace to attach, ` +
		`such as out/offer.pdf; up to 3 MiB in all."}`
	return apitool.Set{
		{
			Name: "list_messages",
			Description: "List messages in a mail folder, newest first, with a short preview. " +
				"Search finds words in the subject, body and addresses.",
			Parameters: apitool.Schema(`{"type":"object","properties":{
				"folder":{"type":"string","description":"A well-known folder (inbox, sentitems, drafts, archive, deleteditems, junkemail) or a folder id. Default inbox."},
				"search":{"type":"string","description":"Words to search for."},
				"unread_only":{"type":"boolean"},
				"limit":{"type":"integer","description":"At most 100. Default 25."}}}`),
			Run: exchange.Run(a.listMessages),
		},
		{
			Name:        "list_folders",
			Description: "List the mailbox's mail folders, with their ids and counts: those at the top, or those inside a folder.",
			Parameters: apitool.Schema(`{"type":"object","properties":{
				"parent":{"type":"string","description":"A folder id, or a well-known folder such as inbox, to list the folders inside it."}}}`),
			Run: exchange.Run(a.listFolders),
		},
		{
			Name:        "read_message",
			Description: "Read one message: its addresses, body as text and attachments, which read_attachment reads.",
			Parameters: apitool.Schema(`{"type":"object","required":["id"],"properties":{
				"id":{"type":"string","description":"The message's id, from list_messages."}}}`),
			Run: exchange.Run(a.readMessage),
		},
		{
			Name: "read_attachment",
			Description: "Read an attachment of a message: a PDF, Word document, Excel workbook, PowerPoint presentation " +
				"or text file as its text, an image as a picture you see. Long files are read in parts.",
			Parameters: apitool.Schema(`{"type":"object","required":["id","attachment"],"properties":{
				"id":{"type":"string","description":"The message's id."},
				"attachment":{"type":"string","description":"The attachment's id, from read_message."},
				` + connectors.ReadParams + `}}`),
			Run: exchange.Run(a.readAttachment),
		},
		{
			Name:        "send_message",
			Description: "Send a new email from the mailbox, as plain text, with files from your workspace attached if given.",
			Parameters: apitool.Schema(`{"type":"object","required":["to","subject","body"],"properties":{` + recipients + `,
				"subject":{"type":"string"},
				"body":{"type":"string","description":"Plain text."},` + attachments + `}}`),
			Write: true,
			Files: "attachments",
			Run:   exchange.Run(a.sendMessage),
		},
		{
			Name:        "reply",
			Description: "Reply to a message, above the quoted original.",
			Parameters: apitool.Schema(`{"type":"object","required":["id","body"],"properties":{
				"id":{"type":"string","description":"The message's id."},
				"body":{"type":"string"},
				"reply_all":{"type":"boolean","description":"Reply to everyone on the message, not only its sender."},
				"cc":{"type":"array","items":{"type":"string"},"description":"Others to copy, such as a colleague to bring in."},` + attachments + `}}`),
			Write: true,
			Files: "attachments",
			Run:   exchange.Run(a.reply),
		},
		{
			Name:        "forward",
			Description: "Forward a message, with its attachments, and a note above it.",
			Parameters: apitool.Schema(`{"type":"object","required":["id","to"],"properties":{
				"id":{"type":"string","description":"The message's id."},` + recipients + `,
				"body":{"type":"string","description":"A note above the forwarded message, in plain text."}}}`),
			Write: true,
			Run:   exchange.Run(a.forward),
		},
		{
			Name: "create_draft",
			Description: "Save an email as a draft in the Drafts folder, for a person to check and send. " +
				"Give reply_to to draft a reply to that message instead, to its sender, or to everyone with reply_all.",
			Parameters: apitool.Schema(`{"type":"object","required":["body"],"properties":{` + recipients + `,
				"subject":{"type":"string","description":"Needed unless it replies."},
				"body":{"type":"string","description":"Plain text."},
				"reply_to":{"type":"string","description":"The id of the message it answers."},
				"reply_all":{"type":"boolean"},` + attachments + `}}`),
			Write: true,
			Files: "attachments",
			Run:   exchange.Run(a.createDraft),
		},
		{
			Name:        "move_message",
			Description: "Move a message to another folder. Its id changes; the new one is returned.",
			Parameters: apitool.Schema(`{"type":"object","required":["id","folder"],"properties":{
				"id":{"type":"string","description":"The message's id."},
				"folder":{"type":"string","description":"A well-known folder (inbox, archive, deleteditems, junkemail) or a folder id from list_folders, which also lists the folders inside others."}}}`),
			Write: true,
			Run:   exchange.Run(a.moveMessage),
		},
	}
}

type message struct {
	ID               string               `json:"id"`
	Subject          string               `json:"subject"`
	From             *exchange.Recipient  `json:"from"`
	ToRecipients     []exchange.Recipient `json:"toRecipients"`
	CcRecipients     []exchange.Recipient `json:"ccRecipients"`
	ReceivedDateTime time.Time            `json:"receivedDateTime"`
	IsRead           bool                 `json:"isRead"`
	BodyPreview      string               `json:"bodyPreview"`
	Body             struct {
		Content string `json:"content"`
	} `json:"body"`
	ConversationID string `json:"conversationId"`
	WebLink        string `json:"webLink"`
	Attachments    []struct {
		ID          string `json:"id"`
		Name        string `json:"name"`
		Size        int64  `json:"size"`
		ContentType string `json:"contentType"`
	} `json:"attachments"`
}

// Brief is a message in a list.
type Brief struct {
	ID       string    `json:"id"`
	From     string    `json:"from,omitempty"`
	To       []string  `json:"to,omitempty"`
	Subject  string    `json:"subject"`
	Received time.Time `json:"received"`
	IsRead   bool      `json:"is_read"`
	Preview  string    `json:"preview,omitempty"`
}

func (m message) brief() Brief {
	b := Brief{
		ID: m.ID, To: exchange.Names(m.ToRecipients), Subject: m.Subject,
		Received: m.ReceivedDateTime, IsRead: m.IsRead, Preview: m.BodyPreview,
	}
	if m.From != nil {
		b.From = m.From.String()
	}
	return b
}

// searchUnsafe is what would end the quoted $search early.
var searchUnsafe = strings.NewReplacer(`"`, " ", `\`, " ")

func (a *Adapter) listMessages(ctx context.Context, app microsoft.App, box string, in struct {
	Folder     string `json:"folder"`
	Search     string `json:"search"`
	UnreadOnly bool   `json:"unread_only"`
	Limit      int    `json:"limit"`
},
) (any, error) {
	if in.Folder == "" {
		in.Folder = "inbox"
	}
	folder, err := exchange.ID("folder", in.Folder)
	if err != nil {
		return nil, err
	}
	limit := apitool.Limit(in.Limit, 25, 100)
	q := map[string]string{"$select": messageFields, "$top": strconv.Itoa(limit)}
	switch search := strings.TrimSpace(searchUnsafe.Replace(in.Search)); {
	case search != "":
		// Graph sorts search results itself and takes no $filter with
		// them, so unread is filtered here, from as many results as a
		// search gives, or the read ones would crowd the unread out.
		q["$search"] = `"` + web.Cut(search, 200, "") + `"`
		if in.UnreadOnly {
			q["$top"] = strconv.Itoa(maxSearch)
		}
	case in.UnreadOnly:
		// Graph wants the $orderby property in the $filter, first.
		q["$filter"] = "receivedDateTime ge 1900-01-01T00:00:00Z and isRead eq false"
		q["$orderby"] = "receivedDateTime desc"
	default:
		q["$orderby"] = "receivedDateTime desc"
	}
	var r struct {
		Value []message `json:"value"`
	}
	if err := a.box.Call(ctx, app, box, http.MethodGet, "/mailFolders/"+folder+"/messages", q, nil, &r); err != nil {
		return nil, err
	}
	out := []Brief{}
	for _, m := range r.Value {
		if (!in.UnreadOnly || !m.IsRead) && len(out) < limit {
			out = append(out, m.brief())
		}
	}
	return out, nil
}

// maxSearch is the most results Graph's search of messages gives.
const maxSearch = 250

// Folder is a mail folder. Folders is how many folders are inside it,
// which list_folders lists with it as the parent.
type Folder struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Unread  int    `json:"unread"`
	Total   int    `json:"total"`
	Folders int    `json:"folders,omitempty"`
}

func (a *Adapter) listFolders(ctx context.Context, app microsoft.App, box string, in struct {
	Parent string `json:"parent"`
},
) (any, error) {
	var r struct {
		Value []struct {
			ID               string `json:"id"`
			DisplayName      string `json:"displayName"`
			UnreadItemCount  int    `json:"unreadItemCount"`
			TotalItemCount   int    `json:"totalItemCount"`
			ChildFolderCount int    `json:"childFolderCount"`
		} `json:"value"`
	}
	path := "/mailFolders"
	if in.Parent != "" {
		parent, err := exchange.ID("folder", in.Parent)
		if err != nil {
			return nil, err
		}
		path += "/" + parent + "/childFolders"
	}
	q := map[string]string{"$select": "id,displayName,unreadItemCount,totalItemCount,childFolderCount", "$top": "100"}
	if err := a.box.Call(ctx, app, box, http.MethodGet, path, q, nil, &r); err != nil {
		return nil, err
	}
	out := make([]Folder, len(r.Value))
	for i, f := range r.Value {
		out[i] = Folder{ID: f.ID, Name: f.DisplayName, Unread: f.UnreadItemCount, Total: f.TotalItemCount, Folders: f.ChildFolderCount}
	}
	return out, nil
}

// Message is one message read whole.
type Message struct {
	Brief
	Cc           []string     `json:"cc,omitempty"`
	Conversation string       `json:"conversation_id,omitempty"`
	Body         string       `json:"body"`
	Attachments  []Attachment `json:"attachments,omitempty"`
	WebLink      string       `json:"web_link,omitempty"`
}

type Attachment struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Type string `json:"type,omitempty"`
	Size int64  `json:"size"`
}

func (a *Adapter) readMessage(ctx context.Context, app microsoft.App, box string, in struct {
	ID string `json:"id"`
},
) (any, error) {
	mid, err := exchange.ID("message", in.ID)
	if err != nil {
		return nil, err
	}
	q := map[string]string{
		"$select": "id,from,toRecipients,ccRecipients,subject,receivedDateTime,isRead,body,conversationId,webLink",
		"$expand": "attachments($select=id,name,size,contentType)",
	}
	var m message
	if err := a.box.Call(ctx, app, box, http.MethodGet, "/messages/"+mid, q, nil, &m, exchange.TextBody); err != nil {
		return nil, err
	}
	out := Message{
		Brief: m.brief(), Cc: exchange.Names(m.CcRecipients), Conversation: m.ConversationID,
		Body: mailtext.Body(m.Body.Content, maxBody), WebLink: m.WebLink,
	}
	out.Preview = ""
	for _, at := range m.Attachments {
		out.Attachments = append(out.Attachments, Attachment{ID: at.ID, Name: at.Name, Type: at.ContentType, Size: at.Size})
	}
	return out, nil
}

func (a *Adapter) readAttachment(ctx context.Context, app microsoft.App, box string, in struct {
	ID         string `json:"id"`
	Attachment string `json:"attachment"`
},
) (any, error) {
	mid, err := exchange.ID("message", in.ID)
	if err != nil {
		return nil, err
	}
	aid, err := exchange.ID("attachment", in.Attachment)
	if err != nil {
		return nil, err
	}
	path := "/messages/" + mid + "/attachments/" + aid
	var at struct {
		Type        string `json:"@odata.type"`
		Name        string `json:"name"`
		ContentType string `json:"contentType"`
		Size        int64  `json:"size"`
	}
	if err := a.box.Call(ctx, app, box, http.MethodGet, path, map[string]string{"$select": "name,contentType,size"}, nil, &at); err != nil {
		return nil, err
	}
	switch at.Type {
	case "#microsoft.graph.fileAttachment":
	case "#microsoft.graph.itemAttachment":
		return nil, fmt.Errorf("%s is an attached email or event, which you cannot read", at.Name)
	default:
		return nil, fmt.Errorf("%s is a link to a file stored elsewhere, such as OneDrive, which you cannot read here", at.Name)
	}
	if at.Size > connectors.MaxReadBytes {
		return nil, web.FileTooLarge("outlook", at.Name, connectors.MaxReadBytes)
	}
	b, err := a.box.Get(ctx, app, box, path+"/$value", connectors.MaxReadBytes)
	if errors.Is(err, web.ErrTooLarge) {
		return nil, web.FileTooLarge("outlook", at.Name, connectors.MaxReadBytes)
	}
	if err != nil {
		return nil, err
	}
	return connectors.Download{
		File:    connectors.File{ID: in.Attachment, Name: at.Name, MimeType: at.ContentType, Size: int64(len(b))},
		Content: b,
	}, nil
}

// newMail is a message an agent writes.
type newMail struct {
	To          []string            `json:"to"`
	Cc          []string            `json:"cc"`
	Bcc         []string            `json:"bcc"`
	Subject     string              `json:"subject"`
	Body        string              `json:"body"`
	Attachments []connectors.Upload `json:"attachments"`
}

// message is the mail as Graph takes it, without the fields not given.
func (n newMail) message() (map[string]any, error) {
	msg := map[string]any{"body": exchange.Body{ContentType: "Text", Content: n.Body}}
	if n.Subject != "" {
		msg["subject"] = n.Subject
	}
	for _, f := range []struct {
		name, field string
		list        []string
	}{{"to", "toRecipients", n.To}, {"cc", "ccRecipients", n.Cc}, {"bcc", "bccRecipients", n.Bcc}} {
		rs, err := exchange.Recipients(f.name, f.list)
		if err != nil {
			return nil, err
		}
		if len(rs) > 0 {
			msg[f.field] = rs
		}
	}
	files, err := fileAttachments(n.Attachments)
	if err != nil {
		return nil, err
	}
	if len(files) > 0 {
		msg["attachments"] = files
	}
	return msg, nil
}

// maxSend bounds a message's attachments in all: what Graph takes in the
// one request that sends it.
const maxSend = 3 << 20

// fileAttachments are files as Graph attaches them.
func fileAttachments(files []connectors.Upload) ([]map[string]any, error) {
	out := []map[string]any{}
	total := 0
	for _, f := range files {
		if strings.TrimSpace(f.Name) == "" || strings.ContainsAny(f.Name, "/\\\r\n") {
			return nil, fmt.Errorf("%q is not a file's name", web.Short(f.Name, 80))
		}
		if total += len(f.Data); total > maxSend {
			return nil, fmt.Errorf("the attachments are larger than %d MiB in all", maxSend>>20)
		}
		out = append(out, map[string]any{
			"@odata.type": "#microsoft.graph.fileAttachment", "name": f.Name,
			"contentType": connectors.UploadType(f.Name), "contentBytes": base64.StdEncoding.EncodeToString(f.Data),
		})
	}
	return out, nil
}

func (a *Adapter) sendMessage(ctx context.Context, app microsoft.App, box string, in newMail) (any, error) {
	if len(in.To) == 0 {
		return nil, errors.New("give to, at least one address")
	}
	if err := apitool.Need("subject", in.Subject); err != nil {
		return nil, err
	}
	msg, err := in.message()
	if err != nil {
		return nil, err
	}
	req := map[string]any{"message": msg, "saveToSentItems": true}
	if err := a.box.Call(ctx, app, box, http.MethodPost, "/sendMail", nil, req, nil); err != nil {
		return nil, err
	}
	return map[string]any{"sent": true, "to": exchange.Names(msg["toRecipients"].([]exchange.Recipient))}, nil
}

// comment is text as Graph puts it into the HTML of a reply or forward,
// above the quote: escaped, with its line breaks kept.
func comment(text string) string {
	return strings.ReplaceAll(html.EscapeString(text), "\n", "<br>\n")
}

// replyDraft drafts a reply to message mid, with Graph's own recipients and
// quote, adds cc and files to it, and returns its id.
func (a *Adapter) replyDraft(ctx context.Context, app microsoft.App, box, mid string, all bool, body string, cc []string, files []connectors.Upload) (message, error) {
	action := "/createReply"
	if all {
		action = "/createReplyAll"
	}
	var d message
	if err := a.box.Call(ctx, app, box, http.MethodPost, "/messages/"+mid+action, nil, map[string]string{"comment": comment(body)}, &d); err != nil {
		return d, err
	}
	did, err := exchange.ID("draft", d.ID)
	if err != nil {
		return d, err
	}
	d.ID = did
	if len(cc) > 0 {
		extra, err := exchange.Recipients("cc", cc)
		if err != nil {
			return d, err
		}
		patch := map[string]any{"ccRecipients": append(d.CcRecipients, extra...)}
		if err := a.box.Call(ctx, app, box, http.MethodPatch, "/messages/"+did, nil, patch, nil); err != nil {
			return d, err
		}
	}
	atts, err := fileAttachments(files)
	if err != nil {
		return d, err
	}
	for _, at := range atts {
		if err := a.box.Call(ctx, app, box, http.MethodPost, "/messages/"+did+"/attachments", nil, at, nil); err != nil {
			return d, err
		}
	}
	return d, nil
}

func (a *Adapter) reply(ctx context.Context, app microsoft.App, box string, in struct {
	ID          string              `json:"id"`
	Body        string              `json:"body"`
	ReplyAll    bool                `json:"reply_all"`
	Cc          []string            `json:"cc"`
	Attachments []connectors.Upload `json:"attachments"`
},
) (any, error) {
	mid, err := exchange.ID("message", in.ID)
	if err != nil {
		return nil, err
	}
	if err := apitool.Need("body", in.Body); err != nil {
		return nil, err
	}
	if len(in.Cc) == 0 && len(in.Attachments) == 0 {
		action := "/reply"
		if in.ReplyAll {
			action = "/replyAll"
		}
		if err := a.box.Call(ctx, app, box, http.MethodPost, "/messages/"+mid+action, nil, map[string]string{"comment": comment(in.Body)}, nil); err != nil {
			return nil, err
		}
		return map[string]any{"sent": true, "reply_all": in.ReplyAll}, nil
	}
	// Setting cc on a reply would replace those reply all copies, so the
	// reply is drafted, added to, then sent.
	d, err := a.replyDraft(ctx, app, box, mid, in.ReplyAll, in.Body, in.Cc, in.Attachments)
	if err != nil {
		return nil, err
	}
	if err := a.box.Call(ctx, app, box, http.MethodPost, "/messages/"+d.ID+"/send", nil, nil, nil); err != nil {
		return nil, err
	}
	return map[string]any{"sent": true, "reply_all": in.ReplyAll, "attachments": len(in.Attachments)}, nil
}

// forward sends a message on, with its attachments, below a note.
func (a *Adapter) forward(ctx context.Context, app microsoft.App, box string, in struct {
	ID   string   `json:"id"`
	To   []string `json:"to"`
	Cc   []string `json:"cc"`
	Bcc  []string `json:"bcc"`
	Body string   `json:"body"`
},
) (any, error) {
	mid, err := exchange.ID("message", in.ID)
	if err != nil {
		return nil, err
	}
	if len(in.To) == 0 {
		return nil, errors.New("give to, at least one address")
	}
	msg, err := newMail{To: in.To, Cc: in.Cc, Bcc: in.Bcc}.message()
	if err != nil {
		return nil, err
	}
	// The note goes in as the comment; a body would replace the original.
	delete(msg, "body")
	req := map[string]any{"comment": comment(in.Body), "message": msg}
	if err := a.box.Call(ctx, app, box, http.MethodPost, "/messages/"+mid+"/forward", nil, req, nil); err != nil {
		return nil, err
	}
	return map[string]any{"sent": true, "to": exchange.Names(msg["toRecipients"].([]exchange.Recipient))}, nil
}

func (a *Adapter) createDraft(ctx context.Context, app microsoft.App, box string, in struct {
	newMail
	ReplyTo  string `json:"reply_to"`
	ReplyAll bool   `json:"reply_all"`
},
) (any, error) {
	if err := apitool.Need("body", in.Body); err != nil {
		return nil, err
	}
	if strings.TrimSpace(in.ReplyTo) != "" {
		mid, err := exchange.ID("message", in.ReplyTo)
		if err != nil {
			return nil, err
		}
		d, err := a.replyDraft(ctx, app, box, mid, in.ReplyAll, in.Body, in.Cc, in.Attachments)
		if err != nil {
			return nil, err
		}
		return map[string]any{"draft": true, "id": d.ID, "web_link": d.WebLink}, nil
	}
	if err := apitool.Need("subject", in.Subject); err != nil {
		return nil, err
	}
	msg, err := in.message()
	if err != nil {
		return nil, err
	}
	var d message
	if err := a.box.Call(ctx, app, box, http.MethodPost, "/messages", nil, msg, &d); err != nil {
		return nil, err
	}
	return map[string]any{"draft": true, "id": d.ID, "web_link": d.WebLink}, nil
}

func (a *Adapter) moveMessage(ctx context.Context, app microsoft.App, box string, in struct {
	ID     string `json:"id"`
	Folder string `json:"folder"`
},
) (any, error) {
	mid, err := exchange.ID("message", in.ID)
	if err != nil {
		return nil, err
	}
	if _, err := exchange.ID("folder", in.Folder); err != nil {
		return nil, err
	}
	var m message
	req := map[string]string{"destinationId": strings.TrimSpace(in.Folder)}
	if err := a.box.Call(ctx, app, box, http.MethodPost, "/messages/"+mid+"/move", nil, req, &m); err != nil {
		return nil, err
	}
	return map[string]any{"moved": true, "id": m.ID, "folder": in.Folder}, nil
}
