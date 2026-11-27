package oauth

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/bespinian/keera-agents/internal/connectors"
)

func TestAccounts(t *testing.T) {
	refresh := "r1"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"access_token":"a","expires_in":3600,"refresh_token":"` + refresh + `"}`))
	}))
	defer srv.Close()
	asked := 0
	s := NewAccounts(AccountsConfig{
		Service: "Acme", HTTP: srv.Client(),
		App: func(connectors.Connection) (App, error) { return App{TokenURL: srv.URL}, nil },
		Who: func(context.Context, connectors.Connection, string) (string, error) {
			asked++
			return "ada@acme.ch", nil
		},
		Lifetime: 15 * time.Minute,
	})
	ctx := context.Background()
	g, err := s.Exchange(ctx, connectors.Connection{}, "https://k/cb", "c", "v")
	if err != nil || g.Account != "ada@acme.ch" || asked != 1 || time.Until(g.Expiry) > 15*time.Minute {
		t.Fatalf("Exchange = %+v, %v after %d asks", g, err, asked)
	}
	if g, err := s.Refresh(ctx, connectors.Connection{}, "r1"); err != nil || time.Until(g.Expiry) > 15*time.Minute {
		t.Fatalf("Refresh = %+v, %v", g, err)
	}
	// Without a refresh token, agents could not keep working as the person.
	refresh = ""
	if _, err := s.Exchange(ctx, connectors.Connection{}, "https://k/cb", "c", "v"); err == nil ||
		!strings.Contains(err.Error(), "no refresh token came from Acme") {
		t.Errorf("no refresh token: %v", err)
	}
}

// A sign-in without a refresh token is kept until it runs out.
func TestKeepAccess(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"access_token":"a","expires_in":3600}`))
	}))
	defer srv.Close()
	s := NewAccounts(AccountsConfig{
		Service: "Acme", HTTP: srv.Client(), KeepAccess: true,
		App: func(connectors.Connection) (App, error) { return App{TokenURL: srv.URL}, nil },
	})
	ctx := context.Background()
	g, err := s.Exchange(ctx, connectors.Connection{}, "https://k/cb", "c", "v")
	if err != nil || g.Access != "a" || !strings.HasPrefix(g.Refresh, heldPrefix) {
		t.Fatalf("Exchange = %+v, %v", g, err)
	}
	r, err := s.Refresh(ctx, connectors.Connection{}, g.Refresh)
	if err != nil || r.Access != "a" || r.Refresh != "" || !r.Expiry.Equal(g.Expiry.Truncate(time.Second)) {
		t.Fatalf("Refresh = %+v, %v", r, err)
	}
	old := hold(connectors.Grant{Access: "a", Expiry: time.Now().Add(-time.Minute)})
	for _, refresh := range []string{old, heldPrefix + "{"} {
		if _, err := s.Refresh(ctx, connectors.Connection{}, refresh); err == nil || !strings.Contains(err.Error(), "run out") {
			t.Errorf("Refresh(%q) = %v", refresh, err)
		}
	}
}
