package gmail

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/bespinian/keera-agents/internal/connectors/internal/workspace/workspacetest"
)

// The first check only starts the cursor. Later ones read the oldest new
// mail, oldest first, and mark mail no person wrote.
func TestNewMail(t *testing.T) {
	f := workspacetest.New(t)
	var q string
	f.Handle("GET "+users+"/messages", func(w http.ResponseWriter, r *http.Request) {
		q = r.URL.Query().Get("q")
		if r.URL.Query().Get("pageToken") == "" {
			// Newest first, over two pages: 25 in all.
			var page []map[string]string
			for i := 25; i > 5; i-- {
				page = append(page, map[string]string{"id": fmt.Sprintf("m%d", i)})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"messages": page, "nextPageToken": "p2"})
			return
		}
		_, _ = w.Write([]byte(`{"messages":[{"id":"m5"},{"id":"m4"},{"id":"m3"},{"id":"m2"},{"id":"m1"}]}`))
	})
	f.Handle("GET "+users+"/messages/{id}", func(w http.ResponseWriter, r *http.Request) {
		var n int
		_, _ = fmt.Sscanf(r.PathValue("id"), "m%d", &n)
		headers := []map[string]string{{"name": "From", "value": "Bob <bob@example.com>"}, {"name": "Subject", "value": "Help"}}
		if n == 2 {
			headers = append(headers, map[string]string{"name": "Auto-Submitted", "value": "auto-replied"})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": r.PathValue("id"), "internalDate": fmt.Sprint((1797400000 + int64(n)) * 1000),
			"payload": map[string]any{"headers": headers},
		})
	})
	a := New(f.Options())
	ctx := context.Background()
	conn := shared(f)

	mail, cursor, err := a.NewMail(ctx, conn, "ada@acme.com", "")
	if err != nil || len(mail) != 0 || cursor == "" || q != "" {
		t.Fatalf("first check: %v, %q, %v, asked %q", mail, cursor, err, q)
	}

	mail, cursor, err = a.NewMail(ctx, conn, "ada@acme.com", "1797400000")
	if err != nil || len(mail) != maxNew || cursor != "1797400020" {
		t.Fatalf("NewMail = %d mails, %q, %v", len(mail), cursor, err)
	}
	if q != "in:inbox -from:me after:1797399999" {
		t.Errorf("q = %q", q)
	}
	// The oldest 20 of 25, oldest first.
	if mail[0].ID != "m1" || mail[19].ID != "m20" || mail[0].From != "Bob <bob@example.com>" {
		t.Errorf("mail from %+v to %+v", mail[0], mail[19])
	}
	if mail[0].Automatic || !mail[1].Automatic {
		t.Errorf("automatic: %v, %v", mail[0].Automatic, mail[1].Automatic)
	}
}
