package linkedin

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/bespinian/keera-agents/internal/connectors"
	"github.com/bespinian/keera-agents/internal/connectors/internal/jwttest"
)

func client() connectors.Connection {
	return connectors.Connection{PerUser: true, Secrets: map[string]string{"client_id": "cid", "client_secret": "sec"}}
}

func newAccounts(t *testing.T, token http.HandlerFunc) *Accounts {
	srv := httptest.NewServer(token)
	t.Cleanup(srv.Close)
	c := New(connectors.Options{Endpoints: map[string]string{"oauth": srv.URL, "api": srv.URL}}, "openid", "w_member_social")
	return c.Accounts(nil, "", func(context.Context, connectors.Connection, string) (string, error) { return "Ada Lovelace", nil })
}

func TestSetup(t *testing.T) {
	c := New(connectors.Options{}, "openid", "profile", "w_member_social")
	setup := c.Setup([]string{"Make an app."}, "Ada")
	if !strings.HasPrefix(setup, "1. Make an app.\n2. Open") || !strings.Contains(setup, "`openid`, `profile` and `w_member_social`") ||
		!strings.Contains(setup, "sign in as Ada.\n3. Paste") || strings.HasSuffix(setup, "\n") {
		t.Fatalf("setup = %s", setup)
	}
	signIn := c.Accounts([]string{"Make an app."}, "Then more.", nil).SignIn().Setup
	if !strings.Contains(signIn, "2. Under **Auth**, add the redirect URL {callback}") || !strings.HasSuffix(signIn, "Then more.") {
		t.Fatalf("sign-in setup = %s", signIn)
	}
}

func TestSignInURL(t *testing.T) {
	a := newAccounts(t, nil)
	u, err := a.SignInURL(client(), "https://k/cb", "st", "ch")
	if err != nil {
		t.Fatal(err)
	}
	p, _ := url.Parse(u)
	if !strings.HasSuffix(p.Path, "/authorization") || p.Query().Get("scope") != "openid w_member_social" ||
		p.Query().Get("client_id") != "cid" {
		t.Fatalf("SignInURL = %s", u)
	}
	if _, err := a.SignInURL(connectors.Connection{PerUser: true}, "https://k/cb", "st", "ch"); err == nil {
		t.Fatal("no client passed")
	}
}

// A sign-in without a refresh token is kept until it runs out.
func TestHeldSignIn(t *testing.T) {
	key := jwttest.NewKey(t, "k")
	id := key.Sign(t, map[string]any{"email": "ada@example.com"})
	a := newAccounts(t, func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		if r.URL.Path != "/accessToken" || r.Form.Get("grant_type") != "authorization_code" || r.Form.Get("code") != "c" {
			t.Errorf("unexpected %s %v", r.URL.Path, r.Form)
		}
		_, _ = w.Write([]byte(`{"access_token":"acc","expires_in":5184000,"id_token":"` + id + `"}`))
	})
	g, err := a.Exchange(context.Background(), client(), "https://k/cb", "c", "v")
	if err != nil {
		t.Fatal(err)
	}
	if g.Access != "acc" || g.Account != "ada@example.com" || g.Refresh == "" {
		t.Fatalf("grant = %+v", g)
	}
	r, err := a.Refresh(context.Background(), client(), g.Refresh)
	if err != nil || r.Access != "acc" || r.Refresh != "" {
		t.Fatalf("refresh = %+v, %v", r, err)
	}
}

func TestRefreshToken(t *testing.T) {
	a := newAccounts(t, func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		switch r.Form.Get("grant_type") {
		case "authorization_code":
			_, _ = w.Write([]byte(`{"access_token":"acc","expires_in":5184000,"refresh_token":"AQX","refresh_token_expires_in":31536000}`))
		case "refresh_token":
			if r.Form.Get("refresh_token") != "AQX" {
				t.Errorf("refresh with %v", r.Form)
			}
			_, _ = w.Write([]byte(`{"access_token":"acc2","expires_in":5184000}`))
		}
	})
	g, err := a.Exchange(context.Background(), client(), "https://k/cb", "c", "v")
	if err != nil || g.Refresh != "AQX" || g.Account != "Ada Lovelace" {
		t.Fatalf("grant = %+v, %v", g, err)
	}
	r, err := a.Refresh(context.Background(), client(), "AQX")
	if err != nil || r.Access != "acc2" {
		t.Fatalf("refresh = %+v, %v", r, err)
	}
}

func TestCheckClient(t *testing.T) {
	for answer, ok := range map[string]bool{
		`{"error":"invalid_request","error_description":"The provided refresh token is invalid"}`: true,
		`{"error":"invalid_grant"}`:  true,
		`{"error":"invalid_client"}`: false,
	} {
		a := newAccounts(t, func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(answer))
		})
		if err := a.CheckClient(context.Background(), client()); (err == nil) != ok {
			t.Errorf("%s: %v", answer, err)
		}
	}
}

func TestCall(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" || r.Header.Get("X-Restli-Protocol-Version") != "2.0.0" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"status":401,"serviceErrorCode":65600,"code":"INVALID_ACCESS_TOKEN","message":"Invalid access token"}`))
			return
		}
		wantVersion := ""
		if strings.HasPrefix(r.URL.Path, "/rest/") {
			wantVersion = Version
		}
		if r.Header.Get("LinkedIn-Version") != wantVersion {
			t.Errorf("%s: version %q", r.URL.Path, r.Header.Get("LinkedIn-Version"))
		}
		if r.URL.Query().Get("q") != "" && r.Header.Get("X-RestLi-Method") != "FINDER" {
			t.Errorf("a finder without its method")
		}
		w.Header().Set("X-RestLi-Id", "urn:li:share:1")
		w.WriteHeader(http.StatusCreated)
	}))
	t.Cleanup(srv.Close)
	c := New(connectors.Options{Endpoints: map[string]string{"api": srv.URL}}, "w_member_social")
	conn := connectors.Connection{Secrets: map[string]string{"access_token": "tok"}}
	id, err := c.Call(context.Background(), conn, http.MethodPost, "/rest/posts", map[string]string{}, nil)
	if err != nil || id != "urn:li:share:1" {
		t.Fatalf("call = %q, %v", id, err)
	}
	if err := c.Find(context.Background(), conn, "/rest/posts", url.Values{"q": {"author"}}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Call(context.Background(), conn, http.MethodGet, "/v2/userinfo", nil, nil); err != nil {
		t.Fatal(err)
	}
	conn.Secrets["access_token"] = "old"
	_, err = c.Call(context.Background(), conn, http.MethodGet, "/v2/userinfo", nil, nil)
	if err == nil || !strings.Contains(err.Error(), "60 days") {
		t.Fatalf("refused token: %v", err)
	}
}

func TestPostOf(t *testing.T) {
	for in, want := range map[string]string{
		"urn:li:share:7123":   "urn:li:share:7123",
		" urn:li:ugcPost:42 ": "urn:li:ugcPost:42",
		"https://www.linkedin.com/feed/update/urn:li:share:7123/":         "urn:li:share:7123",
		"https://www.linkedin.com/feed/update/urn%3Ali%3AugcPost%3A9?x=1": "urn:li:ugcPost:9",
	} {
		if got, err := PostOf(in); err != nil || got != want {
			t.Errorf("PostOf(%q) = %q, %v", in, got, err)
		}
	}
	for _, in := range []string{"", "7123", "urn:li:activity:7123", "urn:li:share:../x"} {
		if got, err := PostOf(in); err == nil {
			t.Errorf("PostOf(%q) = %q", in, got)
		}
	}
	if Escape("urn:li:share:1") != "urn%3Ali%3Ashare%3A1" {
		t.Fatal(Escape("urn:li:share:1"))
	}
}

func TestText(t *testing.T) {
	if got := Little(`Hello (world) #news @me \o/ a_b C# #a_b #`); got != `Hello \(world\) {hashtag|\#|news} \@me \\o/ a\_b C\# {hashtag|\#|a\_b} \#` {
		t.Fatalf("Little = %s", got)
	}
	if got := Plain(`Join us \(today\) {hashtag|\#|a\_b} @[Acme](urn:li:organization:1)`); got != "Join us (today) #a_b @Acme" {
		t.Fatalf("Plain = %s", got)
	}
	if _, err := Text("  ", 10); err == nil {
		t.Fatal("empty text passed")
	}
	if _, err := Text(strings.Repeat("ä", 11), 10); err == nil {
		t.Fatal("long text passed")
	}
	if s, err := Text(" hi ", 10); err != nil || s != "hi" {
		t.Fatalf("Text = %q, %v", s, err)
	}
	for l, ok := range map[Link]bool{
		{}:                                  true,
		{URL: "https://example.com/a"}:      true,
		{URL: "javascript:alert(1)"}:        false,
		{Title: "no link"}:                  false,
		{URL: "https://", Title: "no host"}: false,
	} {
		if err := l.Check(); (err == nil) != ok {
			t.Errorf("%+v: %v", l, err)
		}
	}
}
