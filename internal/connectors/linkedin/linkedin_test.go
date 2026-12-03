package linkedin

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/bespinian/keera-agents/internal/connectors"
)

type fake struct {
	// sent is each request's body, by method and path.
	sent map[string]map[string]any
	// paths are the escaped paths asked for.
	paths []string
	// uploaded is the image uploaded.
	uploaded string
}

func newFake(t *testing.T) (*fake, *Adapter) {
	f := &fake{sent: map[string]map[string]any{}}
	mux := http.NewServeMux()
	auth := func(h http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			switch r.Header.Get("Authorization") {
			case "Bearer tok":
			case "Bearer noscope":
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(`{"status":403,"code":"ACCESS_DENIED","message":"Not enough permissions"}`))
				return
			default:
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"status":401,"code":"INVALID_ACCESS_TOKEN","message":"Invalid access token"}`))
				return
			}
			f.paths = append(f.paths, r.URL.EscapedPath())
			if b, _ := io.ReadAll(r.Body); len(b) > 0 {
				var in map[string]any
				if err := json.Unmarshal(b, &in); err != nil {
					t.Errorf("%s: %v", r.URL.Path, err)
				}
				f.sent[r.Method+" "+r.URL.Path] = in
			}
			h(w, r)
		}
	}
	mux.HandleFunc("GET /v2/userinfo", auth(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"sub":"abc","name":"Ada Lovelace","email":"ada@example.com"}`))
	}))
	mux.HandleFunc("POST /v2/ugcPosts", auth(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-RestLi-Id", "urn:li:share:7123")
		w.WriteHeader(http.StatusCreated)
	}))
	mux.HandleFunc("POST /v2/assets", auth(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"value":{"asset":"urn:li:digitalmediaAsset:C5D","uploadMechanism":{
			"com.linkedin.digitalmedia.uploading.MediaUploadHttpRequest":{"uploadUrl":"http://` + r.Host + `/upload/a1"}}}}`))
	}))
	mux.HandleFunc("PUT /upload/a1", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		b, _ := io.ReadAll(r.Body)
		f.uploaded = string(b)
		w.WriteHeader(http.StatusCreated)
	})
	mux.HandleFunc("DELETE /v2/ugcPosts/{urn}", auth(func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("urn") == "urn:li:share:404" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected %s %s", r.Method, r.URL)
		w.WriteHeader(http.StatusNotFound)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return f, New(connectors.Options{Endpoints: map[string]string{"api": srv.URL, "oauth": srv.URL}})
}

func conn(token string) connectors.Connection {
	return connectors.Connection{Kind: connectors.LinkedIn, Secrets: map[string]string{"access_token": token}}
}

func TestDescriptor(t *testing.T) {
	a := New(connectors.Options{})
	d := a.Descriptor()
	if d.Kind != connectors.LinkedIn || d.TargetLabel != "" || !strings.Contains(a.SignIn().Setup, "{callback}") {
		t.Fatalf("descriptor = %+v", d)
	}
	write := map[string]bool{}
	for _, tool := range a.Tools() {
		write[tool.Name] = tool.Write
	}
	if write["profile"] || !write["create_post"] || !write["delete_post"] {
		t.Fatalf("write = %v", write)
	}
}

func TestCheck(t *testing.T) {
	_, a := newFake(t)
	ctx := context.Background()
	if err := a.Check(ctx, conn("tok")); err != nil {
		t.Fatal(err)
	}
	if err := a.Check(ctx, conn("old")); err == nil || !strings.Contains(err.Error(), "60 days") {
		t.Fatalf("old token: %v", err)
	}
	if err := a.Check(ctx, conn("noscope")); err == nil || !strings.Contains(err.Error(), "w_member_social") {
		t.Fatalf("missing scope: %v", err)
	}
	if err := a.Check(ctx, conn("")); err == nil {
		t.Fatal("no token passed")
	}
	// A person's sign-in that has run out says so, and who must connect again.
	user := connectors.Connection{Kind: connectors.LinkedIn, PerUser: true, Token: "old", Account: "ada@example.com"}
	if err := a.Check(ctx, user); err == nil || !strings.Contains(err.Error(), "ada@example.com") {
		t.Fatalf("old sign-in: %v", err)
	}
}

func call(t *testing.T, a *Adapter, tool, args string) (any, error) {
	t.Helper()
	return a.Call(context.Background(), conn("tok"), connectors.AnyTarget, tool, json.RawMessage(args))
}

func TestProfile(t *testing.T) {
	_, a := newFake(t)
	out, err := call(t, a, "profile", `{}`)
	if p := out.(Profile); err != nil || p.ID != "urn:li:person:abc" || p.Email != "ada@example.com" {
		t.Fatalf("profile = %+v, %v", out, err)
	}
}

func TestCreatePost(t *testing.T) {
	f, a := newFake(t)
	out, err := call(t, a, "create_post", `{"text":" Hello (world) #news ","link":"https://example.com/a","link_title":"A"}`)
	if err != nil {
		t.Fatal(err)
	}
	if p := out.(Post); p.ID != "urn:li:share:7123" || p.WebURL != "https://www.linkedin.com/feed/update/urn:li:share:7123/" {
		t.Fatalf("post = %+v", p)
	}
	sent := f.sent["POST /v2/ugcPosts"]
	if sent["author"] != "urn:li:person:abc" || sent["lifecycleState"] != "PUBLISHED" {
		t.Fatalf("sent %v", sent)
	}
	if v := sent["visibility"].(map[string]any)["com.linkedin.ugc.MemberNetworkVisibility"]; v != "PUBLIC" {
		t.Fatalf("visibility = %v", v)
	}
	content := sent["specificContent"].(map[string]any)["com.linkedin.ugc.ShareContent"].(map[string]any)
	// The old API takes text as it is: no escaping.
	if content["shareCommentary"].(map[string]any)["text"] != "Hello (world) #news" || content["shareMediaCategory"] != "ARTICLE" {
		t.Fatalf("content = %v", content)
	}
	media := content["media"].([]any)[0].(map[string]any)
	if media["originalUrl"] != "https://example.com/a" || media["title"].(map[string]any)["text"] != "A" || media["description"] != nil {
		t.Fatalf("media = %v", media)
	}

	if _, err := call(t, a, "create_post", `{"text":"hi","visibility":"CONNECTIONS"}`); err != nil {
		t.Fatal(err)
	}
	sent = f.sent["POST /v2/ugcPosts"]
	content = sent["specificContent"].(map[string]any)["com.linkedin.ugc.ShareContent"].(map[string]any)
	if content["shareMediaCategory"] != "NONE" || content["media"] != nil ||
		sent["visibility"].(map[string]any)["com.linkedin.ugc.MemberNetworkVisibility"] != "CONNECTIONS" {
		t.Fatalf("sent %v", sent)
	}

	for _, bad := range []string{
		`{"text":""}`, `{"text":"hi","visibility":"SECRET"}`, `{"text":"hi","link":"ftp://x"}`,
		`{"text":"` + strings.Repeat("x", 3001) + `"}`,
	} {
		if _, err := call(t, a, "create_post", bad); err == nil {
			t.Errorf("%.40s passed", bad)
		}
	}
}

func TestDeletePost(t *testing.T) {
	f, a := newFake(t)
	if _, err := call(t, a, "delete_post", `{"post":"https://www.linkedin.com/feed/update/urn:li:share:7123/"}`); err != nil {
		t.Fatal(err)
	}
	if got := f.paths[len(f.paths)-1]; got != "/v2/ugcPosts/urn%3Ali%3Ashare%3A7123" {
		t.Fatalf("path = %s", got)
	}
	if _, err := call(t, a, "delete_post", `{"post":"urn:li:share:404"}`); err == nil || !strings.Contains(err.Error(), "no post") {
		t.Fatalf("missing post: %v", err)
	}
	if _, err := call(t, a, "delete_post", `{"post":"7123"}`); err == nil {
		t.Fatal("a bare number passed")
	}
}

// An image from the agent's workspace is registered for the person, and
// posted as an image share.
func TestPostImage(t *testing.T) {
	f, a := newFake(t)
	if _, err := call(t, a, "create_post", `{"text":"Our chart","image":[{"name":"chart.jpg","data":"/9j/"}],"image_alt":"Sales"}`); err != nil {
		t.Fatal(err)
	}
	reg := f.sent["POST /v2/assets"]["registerUploadRequest"].(map[string]any)
	if reg["owner"] != "urn:li:person:abc" || f.uploaded == "" {
		t.Errorf("registered %v, uploaded %q", reg, f.uploaded)
	}
	content := f.sent["POST /v2/ugcPosts"]["specificContent"].(map[string]any)["com.linkedin.ugc.ShareContent"].(map[string]any)
	media := content["media"].([]any)[0].(map[string]any)
	if content["shareMediaCategory"] != "IMAGE" || media["media"] != "urn:li:digitalmediaAsset:C5D" {
		t.Errorf("content = %v", content)
	}
}
