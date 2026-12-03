package outlook

import (
	"context"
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
			Description: "Send a new email from the mailbox. The body is sent as plain text.",
			Parameters: apitool.Schema(`{"type":"object","required":["to","subject","body"],"properties":{
				"to":{"type":"array","items":{"type":"string"},"description":"Email addresses."},
				"cc":{"type":"array","items":{"type":"string"}},
				"subject":{"type":"string"},
				"body":{"type":"string","description":"Plain text."}}}`),
			Write: true,
			Run:   exchange.Run(a.sendMessage),
		},
		{
			Name:        "reply",
			Description: "Reply to a message, above the quoted original.",
			Parameters: apitool.Schema(`{"type":"object","required":["id","body"],"properties":{
				"id":{"type":"string","description":"The message's id."},
				"body":{"type":"string"},
				"reply_all":{"type":"boolean","description":"Reply to everyone on the message, not only its sender."}}}`),
			Write: true,
			Run:   exchange.Run(a.reply),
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

func (a *Adapter) sendMessage(ctx context.Context, app microsoft.App, box string, in struct {
	To      []string `json:"to"`
	Cc      []string `json:"cc"`
	Subject string   `json:"subject"`
	Body    string   `json:"body"`
},
) (any, error) {
	if len(in.To) == 0 {
		return nil, errors.New("give to, at least one address")
	}
	if err := apitool.Need("subject", in.Subject); err != nil {
		return nil, err
	}
	to, err := exchange.Recipients("to", in.To)
	if err != nil {
		return nil, err
	}
	cc, err := exchange.Recipients("cc", in.Cc)
	if err != nil {
		return nil, err
	}
	msg := map[string]any{
		"subject":      in.Subject,
		"body":         exchange.Body{ContentType: "Text", Content: in.Body},
		"toRecipients": to,
	}
	if len(cc) > 0 {
		msg["ccRecipients"] = cc
	}
	req := map[string]any{"message": msg, "saveToSentItems": true}
	if err := a.box.Call(ctx, app, box, http.MethodPost, "/sendMail", nil, req, nil); err != nil {
		return nil, err
	}
	return map[string]any{"sent": true, "to": exchange.Names(to)}, nil
}

func (a *Adapter) reply(ctx context.Context, app microsoft.App, box string, in struct {
	ID       string `json:"id"`
	Body     string `json:"body"`
	ReplyAll bool   `json:"reply_all"`
},
) (any, error) {
	mid, err := exchange.ID("message", in.ID)
	if err != nil {
		return nil, err
	}
	if err := apitool.Need("body", in.Body); err != nil {
		return nil, err
	}
	action := "/reply"
	if in.ReplyAll {
		action = "/replyAll"
	}
	// Graph puts the comment into the HTML reply above the quote, so the
	// text is escaped and its line breaks kept.
	comment := strings.ReplaceAll(html.EscapeString(in.Body), "\n", "<br>\n")
	if err := a.box.Call(ctx, app, box, http.MethodPost, "/messages/"+mid+action, nil, map[string]string{"comment": comment}, nil); err != nil {
		return nil, err
	}
	return map[string]any{"sent": true, "reply_all": in.ReplyAll}, nil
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
