package outlook

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/bespinian/keera-agents/internal/connectors"
)

// The first check only starts the cursor. Later ones ask for the mail
// received since, oldest first, and mark mail no person wrote.
func TestNewMail(t *testing.T) {
	var query string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/login/tenant-1/oauth2/v2.0/token":
			_, _ = w.Write([]byte(`{"access_token":"tok","expires_in":3600}`))
		case "/graph/users/" + box + "/mailFolders/inbox/messages":
			query = r.URL.RawQuery
			_, _ = w.Write([]byte(`{"value":[
				{"id":"m1","subject":"Help","from":{"emailAddress":{"name":"Bob","address":"bob@example.com"}},
				 "receivedDateTime":"2026-12-16T09:00:05Z"},
				{"id":"m2","subject":"Out of office","from":{"emailAddress":{"address":"cy@example.com"}},
				 "receivedDateTime":"2026-12-16T09:01:00Z",
				 "internetMessageHeaders":[{"name":"Auto-Submitted","value":"auto-replied"}]}]}`))
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	a := New(connectors.Options{Endpoints: map[string]string{"login": srv.URL + "/login", "graph": srv.URL + "/graph"}})
	ctx := context.Background()

	mail, cursor, err := a.NewMail(ctx, conn("pw"), box, "")
	if err != nil || len(mail) != 0 || cursor == "" || query != "" {
		t.Fatalf("first check: %v, %q, %v, asked %q", mail, cursor, err, query)
	}

	mail, cursor, err = a.NewMail(ctx, conn("pw"), box, "2026-12-16T09:00:00Z")
	if err != nil || cursor != "2026-12-16T09:01:00Z" || len(mail) != 2 {
		t.Fatalf("NewMail = %+v, %q, %v", mail, cursor, err)
	}
	if mail[0].ID != "m1" || mail[0].From != "Bob <bob@example.com>" || mail[0].Automatic || !mail[1].Automatic {
		t.Errorf("mail = %+v", mail)
	}
	for _, want := range []string{"receivedDateTime%20ge%202026-12-16T09%3A00%3A00Z", "receivedDateTime%20asc", "internetMessageHeaders"} {
		if !strings.Contains(query, want) {
			t.Errorf("query %s lacks %s", query, want)
		}
	}
}
