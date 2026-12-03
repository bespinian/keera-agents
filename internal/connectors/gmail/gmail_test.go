package gmail

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/bespinian/keera-agents/internal/connectors"
	"github.com/bespinian/keera-agents/internal/connectors/internal/workspace/workspacetest"
)

const users = "/gmail/v1/users/me"

func b64(s string) string { return base64.RawURLEncoding.EncodeToString([]byte(s)) }

// setup fakes a mailbox with a plain and HTML message, an HTML-only one, and
// records what is sent.
func setup(t *testing.T) (*workspacetest.Fake, *Adapter, *[]map[string]any) {
	f := workspacetest.New(t)
	var posted []map[string]any
	f.Handle("GET "+users+"/profile", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"emailAddress":"ada@acme.com"}`))
	})
	f.Handle("GET "+users+"/messages", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("q") != "in:inbox" {
			t.Errorf("q = %s", r.URL.Query().Get("q"))
		}
		if r.URL.Query().Get("pageToken") == "p2" {
			_, _ = w.Write([]byte(`{"messages":[{"id":"m2"}],"resultSizeEstimate":3}`))
			return
		}
		_, _ = w.Write([]byte(`{"messages":[{"id":"m1"},{"id":"m2"}],"resultSizeEstimate":3,"nextPageToken":"p2"}`))
	})
	m1 := map[string]any{
		"id": "m1", "threadId": "t1", "labelIds": []string{"INBOX", "UNREAD"}, "snippet": "Please pay &amp; thanks",
		"payload": map[string]any{
			"mimeType": "multipart/mixed",
			"headers": []map[string]string{
				{"name": "From", "value": "Bob <bob@example.com>"},
				{"name": "To", "value": "ada@acme.com, Cy <cy@example.com>"},
				{"name": "Cc", "value": "dee@example.com"},
				{"name": "Subject", "value": "Invoice"},
				{"name": "Date", "value": "Tue, 3 Nov 2026 09:00:00 +0100"},
				{"name": "Message-ID", "value": "<m1@example.com>"},
			},
			"parts": []map[string]any{
				{"mimeType": "multipart/alternative", "parts": []map[string]any{
					{"mimeType": "text/plain", "body": map[string]any{"data": b64("Hello\r\n\r\n\r\n\r\nPlease pay.")}},
					{"mimeType": "text/html", "body": map[string]any{"data": b64("<p>Hello</p>")}},
				}},
				{"partId": "1", "mimeType": "application/pdf", "filename": "invoice.pdf", "body": map[string]any{"size": 9, "attachmentId": "a1"}},
				{"partId": "2", "mimeType": "text/plain", "filename": "note.txt", "body": map[string]any{"size": 2, "data": b64("hi")}},
				{"partId": "3", "mimeType": "video/mp4", "filename": "big.mp4", "body": map[string]any{"size": 99 << 20, "attachmentId": "a3"}},
			},
		},
	}
	m2 := map[string]any{
		"id": "m2", "threadId": "t2", "labelIds": []string{"INBOX"},
		"payload": map[string]any{
			"mimeType": "text/html", "headers": []map[string]string{{"name": "Subject", "value": "News"}},
			"body": map[string]any{"data": b64(`<style>p{}</style><h1>Big &amp; news</h1><ul><li>one</li><li>two</li></ul>`)},
		},
	}
	// m3 is one the mailbox sent itself.
	m3 := map[string]any{
		"id": "m3", "threadId": "t3",
		"payload": map[string]any{
			"mimeType": "text/plain",
			"headers": []map[string]string{
				{"name": "From", "value": "Ada <ada@acme.com>"},
				{"name": "To", "value": "Bob <bob@example.com>, cy@example.com"},
				{"name": "Cc", "value": "dee@example.com"},
				{"name": "Subject", "value": "Offer"},
				{"name": "Date", "value": "Mon, 2 Nov 2026 10:00:00 +0100"},
				{"name": "Message-ID", "value": "<m3@acme.com>"},
			},
			"body": map[string]any{"data": b64("Here is our offer.")},
		},
	}
	f.Handle("GET "+users+"/messages/{id}", func(w http.ResponseWriter, r *http.Request) {
		switch r.PathValue("id") {
		case "m1":
			_ = json.NewEncoder(w).Encode(m1)
		case "m2":
			_ = json.NewEncoder(w).Encode(m2)
		case "m3":
			_ = json.NewEncoder(w).Encode(m3)
		case "m4":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": "m4", "threadId": "t4",
				"payload": map[string]any{
					"mimeType": "multipart/mixed",
					"headers": []map[string]string{
						{"name": "From", "value": "Bob <bob@example.com>"},
						{"name": "Subject", "value": "Invoice 7"},
						{"name": "Date", "value": "Tue, 3 Nov 2026 09:00:00 +0100"},
					},
					"parts": []map[string]any{
						{"mimeType": "text/plain", "body": map[string]any{"data": b64("Please pay.")}},
						{"partId": "1", "mimeType": "application/pdf", "filename": "invoice 7.pdf", "body": map[string]any{"size": 4, "data": b64("%PDF")}},
					},
				},
			})
		default:
			workspacetest.Error(w, http.StatusNotFound, "Requested entity was not found.")
		}
	})
	f.Handle("GET "+users+"/messages/m1/attachments/a1", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"size": 9, "data": b64("%PDF-1.4\n")})
	})
	f.Handle("GET "+users+"/threads/t1", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"messages": []any{m1}})
	})
	f.Handle("GET "+users+"/labels", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"labels":[{"id":"INBOX","name":"INBOX","type":"system"},{"id":"UNREAD","name":"UNREAD","type":"system"},
			{"id":"Label_7","name":"Invoices","type":"user"}]}`))
	})
	record := func(reply string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			in := workspacetest.JSON(r)
			in["path"] = r.URL.Path
			posted = append(posted, in)
			_, _ = w.Write([]byte(reply))
		}
	}
	f.Handle("POST "+users+"/messages/send", record(`{"id":"s1","threadId":"t1"}`))
	f.Handle("POST "+users+"/drafts", record(`{"id":"d1","message":{"id":"s2","threadId":"t1"}}`))
	f.Handle("POST "+users+"/messages/m1/modify", record(`{"id":"m1","labelIds":["Label_7"]}`))
	f.Handle("POST "+users+"/threads/t1/modify", record(`{"id":"t1"}`))
	return f, New(f.Options()), &posted
}

func shared(f *workspacetest.Fake) connectors.Connection {
	return f.Conn(connectors.Gmail, "")
}

func call(t *testing.T, a *Adapter, conn connectors.Connection, target, tool, args string) (string, error) {
	t.Helper()
	out, err := a.Call(context.Background(), conn, target, tool, json.RawMessage(args))
	if err != nil {
		return "", err
	}
	b, _ := json.Marshal(out)
	return string(b), nil
}

// sentMessage decodes the raw message of a send or draft.
func sentMessage(t *testing.T, payload map[string]any) string {
	t.Helper()
	raw, _ := payload["raw"].(string)
	if m, ok := payload["message"].(map[string]any); ok {
		raw, _ = m["raw"].(string)
	}
	b, err := base64.URLEncoding.DecodeString(raw)
	if err != nil {
		t.Fatalf("raw: %v", err)
	}
	return string(b)
}

func TestTarget(t *testing.T) {
	f, a, _ := setup(t)
	ctx := context.Background()
	if got, err := a.Target(ctx, shared(f), " Ada@Acme.com "); err != nil || got != "ada@acme.com" {
		t.Errorf("Target = %q, %v", got, err)
	}
	if _, err := a.Target(ctx, shared(f), workspacetest.Outsider); err == nil || !strings.Contains(err.Error(), "domain-wide delegation") {
		t.Errorf("a mailbox without delegation: %v", err)
	}
	// A check that could not run is no answer, so the mailbox is refused.
	broken := shared(f)
	broken.Secrets = map[string]string{"service_account_json": "{}"}
	if _, err := a.Target(ctx, broken, "ada@acme.com"); err == nil {
		t.Error("a bad key passed")
	}
	user := f.UserConn(connectors.Gmail, "ws-token")
	if got, err := a.Target(ctx, user, "me"); err != nil || got != "me" {
		t.Errorf("Target(me) = %q, %v", got, err)
	}
}

func TestRead(t *testing.T) {
	f, a, _ := setup(t)
	// A search reads on with the next it returned.
	if out, err := call(t, a, shared(f), "ada@acme.com", "search_messages", `{"next":"p2"}`); err != nil || strings.Contains(out, `"next"`) ||
		!strings.Contains(out, `"id":"m2"`) {
		t.Fatalf("next page = %s, %v", out, err)
	}
	if _, err := call(t, a, shared(f), "ada@acme.com", "search_messages", `{"next":"a b"}`); err == nil {
		t.Fatal("a made-up next passed")
	}
	out, err := call(t, a, shared(f), "ada@acme.com", "search_messages", `{}`)
	if !strings.Contains(out, `"next":"p2"`) {
		t.Errorf("no next: %s", out)
	}
	if err != nil || !strings.Contains(out, `"preview":"Please pay \u0026 thanks"`) || !strings.Contains(out, `"unread":true`) ||
		!strings.Contains(out, `"subject":"News"`) {
		t.Errorf("search = %s, %v", out, err)
	}
	out, err = call(t, a, shared(f), "ada@acme.com", "read_message", `{"id":"m1"}`)
	if err != nil || !strings.Contains(out, `"body":"Hello\n\nPlease pay."`) || !strings.Contains(out, `"name":"invoice.pdf"`) ||
		!strings.Contains(out, `"cc":"dee@example.com"`) {
		t.Errorf("read_message = %s, %v", out, err)
	}
	// Without a plain part, the HTML is read as text.
	out, err = call(t, a, shared(f), "ada@acme.com", "read_message", `{"id":"m2"}`)
	if err != nil || !strings.Contains(out, `"body":"Big \u0026 news\n- one\n- two"`) {
		t.Errorf("an HTML message = %s, %v", out, err)
	}
	if _, err := call(t, a, shared(f), "ada@acme.com", "read_message", `{"id":"../labels"}`); err == nil {
		t.Error("a path as an id passed")
	}
	out, err = call(t, a, shared(f), "ada@acme.com", "read_thread", `{"thread_id":"t1"}`)
	if err != nil || !strings.Contains(out, `"subject":"Invoice"`) {
		t.Errorf("read_thread = %s, %v", out, err)
	}
}

func TestReadAttachment(t *testing.T) {
	f, a, _ := setup(t)
	ctx := context.Background()
	read := func(args string) (connectors.Download, error) {
		out, err := a.Call(ctx, shared(f), "ada@acme.com", "read_attachment", json.RawMessage(args))
		dl, _ := out.(connectors.Download)
		return dl, err
	}
	// Fetched by Gmail's attachment id, which read_message does not show.
	dl, err := read(`{"id":"m1","attachment":"1"}`)
	if err != nil || dl.File.Name != "invoice.pdf" || dl.File.MimeType != "application/pdf" || string(dl.Content) != "%PDF-1.4\n" {
		t.Errorf("a PDF = %+v, %v", dl, err)
	}
	// Small ones come inline, and a name finds one too.
	if dl, err := read(`{"id":"m1","attachment":"NOTE.txt"}`); err != nil || string(dl.Content) != "hi" {
		t.Errorf("an inline one = %+v, %v", dl, err)
	}
	if _, err := read(`{"id":"m1","attachment":"3"}`); err == nil || !strings.Contains(err.Error(), "larger than") {
		t.Errorf("a large one: %v", err)
	}
	if _, err := read(`{"id":"m1","attachment":"9"}`); err == nil || !strings.Contains(err.Error(), "no attachment") {
		t.Errorf("a missing one: %v", err)
	}
	out, _ := call(t, a, shared(f), "ada@acme.com", "read_message", `{"id":"m1"}`)
	if !strings.Contains(out, `{"id":"1","name":"invoice.pdf"`) {
		t.Errorf("read_message lists no attachment ids: %s", out)
	}
}

func TestSend(t *testing.T) {
	f, a, posted := setup(t)
	box := "ada@acme.com"
	_, err := call(t, a, shared(f), box, "send_message",
		`{"to":["Bob <bob@example.com>"],"bcc":["eve@example.com"],"subject":"Grüezi\r\nBcc: spy@evil.com","body":"Line 1\nLine 2"}`)
	if err != nil {
		t.Fatal(err)
	}
	msg := sentMessage(t, (*posted)[0])
	for _, want := range []string{
		"To: \"Bob\" <bob@example.com>\r\n", "Bcc: <eve@example.com>\r\n", "Subject: =?utf-8?q?Gr=C3=BCezi_Bcc:_spy@evil.com?=\r\n",
		"Content-Type: text/plain; charset=\"UTF-8\"\r\n", "\r\n\r\nLine 1\r\nLine 2",
	} {
		if !strings.Contains(msg, want) {
			t.Errorf("message lacks %q:\n%s", want, msg)
		}
	}
	if strings.Count(msg, "Bcc:") != 2 {
		t.Errorf("the subject added a header:\n%s", msg)
	}
	if _, err := call(t, a, shared(f), box, "send_message", `{"to":["not an address"],"subject":"x","body":"y"}`); err == nil {
		t.Error("a bad address passed")
	}

	// A reply to all goes to the sender, copies the others but the mailbox,
	// and stays in the thread.
	if _, err := call(t, a, shared(f), box, "reply", `{"id":"m1","body":"Paid.","reply_all":true}`); err != nil {
		t.Fatal(err)
	}
	reply := (*posted)[1]
	msg = sentMessage(t, reply)
	if reply["threadId"] != "t1" || !strings.Contains(msg, "To: \"Bob\" <bob@example.com>\r\n") ||
		!strings.Contains(msg, "Cc: \"Cy\" <cy@example.com>, <dee@example.com>\r\n") || strings.Contains(msg, "ada@acme.com") ||
		!strings.Contains(msg, "Subject: Re: Invoice\r\n") || !strings.Contains(msg, "In-Reply-To: <m1@example.com>\r\n") ||
		!strings.Contains(msg, "Paid.\r\n\r\nOn Tue, 3 Nov 2026") || !strings.Contains(msg, "> Please pay.") {
		t.Errorf("reply:\n%s", msg)
	}

	if _, err := call(t, a, shared(f), box, "create_draft", `{"reply_to":"m1","body":"Will pay soon."}`); err != nil {
		t.Fatal(err)
	}
	msg = sentMessage(t, (*posted)[2])
	if !strings.Contains(msg, "To: \"Bob\" <bob@example.com>\r\n") || strings.Contains(msg, "Cc:") {
		t.Errorf("draft:\n%s", msg)
	}

	// Labels change the conversation, as Gmail shows it, unless asked for
	// the one message.
	out, err := call(t, a, shared(f), box, "change_labels", `{"id":"m1","add":["invoices"],"remove":["INBOX","UNREAD"]}`)
	if err != nil || !strings.Contains(out, `"thread_id":"t1"`) {
		t.Fatalf("change_labels = %s, %v", out, err)
	}
	if mod := (*posted)[3]; !strings.HasSuffix(mod["path"].(string), "/threads/t1/modify") ||
		strings.Join(toStrings(mod["addLabelIds"]), ",") != "Label_7" ||
		strings.Join(toStrings(mod["removeLabelIds"]), ",") != "INBOX,UNREAD" {
		t.Errorf("modify = %v", mod)
	}
	out, err = call(t, a, shared(f), box, "change_labels", `{"id":"m1","message_only":true,"remove":["UNREAD"]}`)
	if err != nil || !strings.Contains(out, "Label_7") || !strings.HasSuffix((*posted)[4]["path"].(string), "/messages/m1/modify") {
		t.Fatalf("message_only = %s, %v", out, err)
	}
	if _, err := call(t, a, shared(f), box, "change_labels", `{"id":"m1","add":["Nope"]}`); err == nil {
		t.Error("an unknown label passed")
	}

	// A reply to all on a message the mailbox sent goes to whom it went to,
	// as a follow-up does.
	if _, err := call(t, a, shared(f), box, "reply", `{"id":"m3","body":"Any news?","reply_all":true}`); err != nil {
		t.Fatal(err)
	}
	msg = sentMessage(t, (*posted)[len(*posted)-1])
	if !strings.Contains(msg, "To: \"Bob\" <bob@example.com>, <cy@example.com>\r\n") ||
		!strings.Contains(msg, "Cc: <dee@example.com>\r\n") {
		t.Errorf("follow-up:\n%s", msg)
	}
}

func toStrings(v any) []string {
	var out []string
	for _, x := range v.([]any) {
		out = append(out, x.(string))
	}
	return out
}

// A person's calls carry their own token, to their own mailbox.
func TestPerUser(t *testing.T) {
	f, a, _ := setup(t)
	user := f.UserConn(connectors.Gmail, "ws-token")
	if out, err := call(t, a, user, "me", "read_message", `{"id":"m1"}`); err != nil || !strings.Contains(out, "Invoice") {
		t.Errorf("read_message = %s, %v", out, err)
	}
	user.Token = ""
	if _, err := call(t, a, user, "me", "read_message", `{"id":"m1"}`); err == nil {
		t.Error("a call for nobody passed")
	}
	if err := a.CheckClient(context.Background(), f.UserConn(connectors.Gmail, "")); err != nil {
		t.Errorf("Check of the OAuth client = %v", err)
	}
}

// A message carries files from the agent's workspace, a reply brings in
// others, and a forward keeps the original's attachments.
func TestAttachAndForward(t *testing.T) {
	f, a, posted := setup(t)
	box := "ada@acme.com"
	_, err := call(t, a, shared(f), box, "send_message",
		`{"to":["bob@example.com"],"subject":"Offer","body":"Attached.","attachments":[{"name":"Offer Zürich.pdf","data":"JVBERi0="}]}`)
	if err != nil {
		t.Fatal(err)
	}
	msg := sentMessage(t, (*posted)[0])
	for _, want := range []string{
		"Content-Type: multipart/mixed; boundary=", "Attached.",
		"Content-Type: application/pdf; name*=utf-8''Offer%20Z%C3%BCrich.pdf",
		"Content-Disposition: attachment; filename*=utf-8''Offer%20Z%C3%BCrich.pdf", "JVBERi0=",
	} {
		if !strings.Contains(msg, want) {
			t.Errorf("message lacks %q:\n%s", want, msg)
		}
	}
	if _, err := call(t, a, shared(f), box, "send_message",
		`{"to":["bob@example.com"],"subject":"x","body":"y","attachments":[{"name":"../x","data":""}]}`); err == nil {
		t.Error("a name with a slash passed")
	}

	if _, err := call(t, a, shared(f), box, "reply", `{"id":"m1","body":"Adding Eve.","cc":["eve@example.com","bob@example.com"]}`); err != nil {
		t.Fatal(err)
	}
	msg = sentMessage(t, (*posted)[1])
	if !strings.Contains(msg, "Cc: <eve@example.com>\r\n") || strings.Count(msg, "bob@example.com") != 2 {
		t.Errorf("reply with cc:\n%s", msg)
	}

	out, err := call(t, a, shared(f), box, "forward", `{"id":"m4","to":["accounts@acme.com"],"body":"For you."}`)
	if err != nil || !strings.Contains(out, `"attachments":1`) {
		t.Fatalf("forward = %s, %v", out, err)
	}
	msg = sentMessage(t, (*posted)[2])
	for _, want := range []string{
		"To: <accounts@acme.com>", "Subject: Fwd: Invoice 7", "For you.", "---------- Forwarded message ---------",
		"From: Bob <bob@example.com>", "Please pay.", `filename="invoice 7.pdf"`, base64.StdEncoding.EncodeToString([]byte("%PDF")),
	} {
		if !strings.Contains(msg, want) {
			t.Errorf("forward lacks %q:\n%s", want, msg)
		}
	}
	// m1 has a video too large to send on.
	if _, err := call(t, a, shared(f), box, "forward", `{"id":"m1","to":["accounts@acme.com"]}`); err == nil || !strings.Contains(err.Error(), "too large to forward") {
		t.Errorf("a large forward: %v", err)
	}
}
