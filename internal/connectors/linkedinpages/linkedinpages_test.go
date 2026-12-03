package linkedinpages

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/bespinian/keera-agents/internal/connectors"
	li "github.com/bespinian/keera-agents/internal/connectors/internal/linkedin"
)

type fake struct {
	// sent is each request's body, by method and escaped path.
	sent map[string]map[string]any
	// query is each GET's query, by path.
	query map[string]string
	// deleted are the posts deleted.
	deleted []string
	// uploaded is the image uploaded, with the token it came with.
	uploaded, uploadAuth string
}

func newFake(t *testing.T) (*fake, *Adapter) {
	f := &fake{sent: map[string]map[string]any{}, query: map[string]string{}}
	mux := http.NewServeMux()
	reply := func(status int, body string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "Bearer tok" {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"status":401,"code":"INVALID_ACCESS_TOKEN","message":"Invalid access token"}`))
				return
			}
			if strings.HasPrefix(r.URL.Path, "/rest/") && r.Header.Get("LinkedIn-Version") != li.Version {
				t.Errorf("%s without a version", r.URL.Path)
			}
			key := r.Method + " " + r.URL.EscapedPath()
			f.query[key] = r.URL.RawQuery
			if b, _ := io.ReadAll(r.Body); len(b) > 0 {
				var in map[string]any
				if err := json.Unmarshal(b, &in); err != nil {
					t.Errorf("%s: %v", key, err)
				}
				f.sent[key] = in
			}
			if r.Method == http.MethodPost {
				w.Header().Set("X-RestLi-Id", "urn:li:share:900")
			}
			w.WriteHeader(status)
			_, _ = w.Write([]byte(body))
		}
	}
	mux.HandleFunc("GET /rest/organizationAcls", reply(200, `{"elements":[
		{"organization":"urn:li:organization:42","role":"ADMINISTRATOR","state":"APPROVED"},
		{"organizationalTarget":"urn:li:organization:43","role":"ANALYST","state":"APPROVED"}]}`))
	mux.HandleFunc("GET /rest/organizations", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("vanityName") == "acme" {
			reply(200, `{"elements":[{"id":42,"vanityName":"acme"}]}`)(w, r)
			return
		}
		reply(200, `{"elements":[]}`)(w, r)
	})
	mux.HandleFunc("GET /rest/organizations/42", reply(200, `{"id":42,"localizedName":"Acme","vanityName":"acme","localizedWebsite":"https://acme.example"}`))
	mux.HandleFunc("GET /rest/networkSizes/{urn}", reply(200, `{"firstDegreeSize":1234}`))
	mux.HandleFunc("GET /rest/organizationalEntityShareStatistics", reply(200, `{"elements":[{"totalShareStatistics":
		{"impressionCount":500,"uniqueImpressionsCount":300,"clickCount":20,"likeCount":10,"commentCount":3,"shareCount":2,"engagement":0.07}}]}`))
	mux.HandleFunc("GET /rest/posts", reply(200, `{"elements":[
		{"id":"urn:li:share:1","author":"urn:li:organization:42","commentary":"Hi","lifecycleState":"PUBLISHED","publishedAt":1700000000000,
		 "content":{"article":{"source":"https://acme.example/a","title":"A"}}},
		{"id":"urn:li:ugcPost:2","author":"urn:li:organization:42","commentary":"Ho"}],"paging":{"start":0,"count":2}}`))
	mux.HandleFunc("POST /rest/posts", reply(201, ``))
	mux.HandleFunc("POST /rest/images", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("action") != "initializeUpload" {
			t.Errorf("images %s", r.URL.RawQuery)
		}
		reply(200, `{"value":{"uploadUrl":"http://`+r.Host+`/upload/img1","image":"urn:li:image:C4D"}}`)(w, r)
	})
	mux.HandleFunc("PUT /upload/img1", func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		f.uploaded, f.uploadAuth = string(b), r.Header.Get("Authorization")
		w.WriteHeader(http.StatusCreated)
	})
	mux.HandleFunc("GET /rest/posts/{urn}", func(w http.ResponseWriter, r *http.Request) {
		switch r.PathValue("urn") {
		case "urn:li:share:1":
			reply(200, `{"id":"urn:li:share:1","author":"urn:li:organization:42"}`)(w, r)
		case "urn:li:share:7":
			reply(200, `{"id":"urn:li:share:7","author":"urn:li:organization:99"}`)(w, r)
		case "urn:li:share:9":
			reply(200, `{"id":"urn:li:share:9","author":"urn:li:organization:42"}`)(w, r)
		default:
			reply(404, `{"status":404,"message":"Not found"}`)(w, r)
		}
	})
	mux.HandleFunc("DELETE /rest/posts/{urn}", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("urn") == "urn:li:share:9" {
			reply(403, `{"status":403,"code":"ACCESS_DENIED","message":"Not enough permissions"}`)(w, r)
			return
		}
		f.deleted = append(f.deleted, r.PathValue("urn"))
		reply(204, ``)(w, r)
	})
	mux.HandleFunc("GET /rest/socialActions/{urn}/comments", func(w http.ResponseWriter, r *http.Request) {
		// A comment's replies are listed under the comment.
		if r.PathValue("urn") == "urn:li:comment:(urn:li:activity:5,6)" {
			reply(200, `{"elements":[{"commentUrn":"urn:li:comment:(urn:li:activity:5,8)","actor":"urn:li:person:p1","message":{"text":"Still broken"}}]}`)(w, r)
			return
		}
		reply(200, `{"elements":[
			{"commentUrn":"urn:li:comment:(urn:li:activity:5,6)","actor":"urn:li:person:p1","message":{"text":"Nice"},"created":{"time":1700000000000},
			 "commentsSummary":{"aggregatedTotalComments":2}},
			{"commentUrn":"urn:li:comment:(urn:li:activity:5,7)","actor":"urn:li:organization:42","message":{"text":"Thanks"},
			 "parentComment":"urn:li:comment:(urn:li:activity:5,6)"}]}`)(w, r)
	})
	mux.HandleFunc("POST /rest/socialActions/{urn}/comments", reply(201, ``))
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected %s %s", r.Method, r.URL)
		w.WriteHeader(http.StatusNotFound)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return f, New(connectors.Options{Endpoints: map[string]string{"api": srv.URL, "oauth": srv.URL}})
}

func conn(token string) connectors.Connection {
	return connectors.Connection{Kind: connectors.LinkedInPages, Secrets: map[string]string{"access_token": token}}
}

func call(t *testing.T, a *Adapter, tool, args string) (any, error) {
	t.Helper()
	return a.Call(context.Background(), conn("tok"), "42", tool, json.RawMessage(args))
}

func TestDescriptor(t *testing.T) {
	a := New(connectors.Options{})
	d := a.Descriptor()
	if d.Kind != connectors.LinkedInPages || d.TargetLabel == "" || d.AnyTarget || !strings.Contains(a.SignIn().Setup, "{callback}") {
		t.Fatalf("descriptor = %+v", d)
	}
	write := map[string]bool{}
	for _, tool := range a.Tools() {
		write[tool.Name] = tool.Write
	}
	if write["get_page"] || write["page_stats"] || write["list_posts"] || write["list_comments"] ||
		!write["create_post"] || !write["delete_post"] || !write["comment"] {
		t.Fatalf("write = %v", write)
	}
}

func TestCheck(t *testing.T) {
	f, a := newFake(t)
	if err := a.Check(context.Background(), conn("tok")); err != nil {
		t.Fatal(err)
	}
	if q := f.query["GET /rest/organizationAcls"]; !strings.Contains(q, "q=roleAssignee") || !strings.Contains(q, "state=APPROVED") {
		t.Fatalf("query = %s", q)
	}
	if err := a.Check(context.Background(), conn("old")); err == nil || !strings.Contains(err.Error(), "60 days") {
		t.Fatalf("old token: %v", err)
	}
}

func TestTarget(t *testing.T) {
	_, a := newFake(t)
	ctx := context.Background()
	for in, want := range map[string]string{
		"42":                                     "42",
		"urn:li:organization:42":                 "42",
		"https://www.linkedin.com/company/acme/": "42",
		"https://www.linkedin.com/company/42/admin": "42",
		"acme": "42",
		"43":   "43",
	} {
		if got, err := a.Target(ctx, conn("tok"), in); err != nil || got != want {
			t.Errorf("Target(%q) = %q, %v", in, got, err)
		}
	}
	for in, msg := range map[string]string{
		"99":                               "not an admin",
		"nobody":                           "no company page",
		"https://example.com/company/acme": "address",
		"https://www.linkedin.com/in/ada":  "address",
		"acme corp":                        "not a LinkedIn company page",
		connectors.AnyTarget:               "not a LinkedIn company page",
	} {
		if _, err := a.Target(ctx, conn("tok"), in); err == nil || !strings.Contains(err.Error(), msg) {
			t.Errorf("Target(%q): %v", in, err)
		}
	}
}

func TestPage(t *testing.T) {
	f, a := newFake(t)
	out, err := call(t, a, "get_page", `{}`)
	if p := out.(Page); err != nil || p.Name != "Acme" || p.WebURL != "https://www.linkedin.com/company/acme/" {
		t.Fatalf("page = %+v, %v", out, err)
	}
	out, err = call(t, a, "page_stats", `{}`)
	if s := out.(Stats); err != nil || s.Followers != 1234 || s.Impressions != 500 || s.Engagement != 0.07 {
		t.Fatalf("stats = %+v, %v", out, err)
	}
	if _, ok := f.query["GET /rest/networkSizes/urn%3Ali%3Aorganization%3A42"]; !ok {
		t.Fatalf("queries = %v", f.query)
	}
	if !strings.Contains(f.query["GET /rest/organizationalEntityShareStatistics"], "organizationalEntity=urn%3Ali%3Aorganization%3A42") {
		t.Fatalf("stats query = %v", f.query)
	}
	// A binding to everything names no page.
	if _, err := a.Call(context.Background(), conn("tok"), connectors.AnyTarget, "get_page", nil); err == nil {
		t.Fatal("no page passed")
	}
}

func TestListPosts(t *testing.T) {
	f, a := newFake(t)
	out, err := call(t, a, "list_posts", `{"limit":2}`)
	if err != nil {
		t.Fatal(err)
	}
	r := out.(Posts)
	if len(r.Posts) != 2 || r.Next != 2 || r.Posts[0].Link != "https://acme.example/a" || r.Posts[0].Published.Year() != 2023 {
		t.Fatalf("posts = %+v", r)
	}
	q := f.query["GET /rest/posts"]
	if !strings.Contains(q, "author=urn%3Ali%3Aorganization%3A42") || !strings.Contains(q, "count=2") || !strings.Contains(q, "q=author") {
		t.Fatalf("query = %s", q)
	}
}

func TestCreatePost(t *testing.T) {
	f, a := newFake(t)
	out, err := call(t, a, "create_post", `{"text":"Hello (world) #news","link":"https://acme.example/b"}`)
	if err != nil || out.(Post).ID != "urn:li:share:900" {
		t.Fatalf("create = %v, %v", out, err)
	}
	sent := f.sent["POST /rest/posts"]
	if sent["author"] != "urn:li:organization:42" || sent["commentary"] != `Hello \(world\) {hashtag|\#|news}` || sent["visibility"] != "PUBLIC" {
		t.Fatalf("sent %v", sent)
	}
	if src := sent["content"].(map[string]any)["article"].(map[string]any)["source"]; src != "https://acme.example/b" {
		t.Fatalf("article = %v", src)
	}
}

func TestDeletePost(t *testing.T) {
	f, a := newFake(t)
	if _, err := call(t, a, "delete_post", `{"post":"urn:li:share:1"}`); err != nil {
		t.Fatal(err)
	}
	if _, err := call(t, a, "delete_post", `{"post":"urn:li:share:7"}`); err == nil || !strings.Contains(err.Error(), "not a post of the page") {
		t.Fatalf("another page's post: %v", err)
	}
	if _, err := call(t, a, "delete_post", `{"post":"urn:li:share:8"}`); err == nil || !strings.Contains(err.Error(), "no post") {
		t.Fatalf("missing post: %v", err)
	}
	// A refusal names the page role, which an analyst lacks, not only the
	// scopes.
	if _, err := call(t, a, "delete_post", `{"post":"urn:li:share:9"}`); err == nil || !strings.Contains(err.Error(), "content admin") {
		t.Fatalf("refused: %v", err)
	}
	if len(f.deleted) != 1 || f.deleted[0] != "urn:li:share:1" {
		t.Fatalf("deleted = %v", f.deleted)
	}
}

func TestComments(t *testing.T) {
	f, a := newFake(t)
	out, err := call(t, a, "list_comments", `{"post":"urn:li:share:1"}`)
	if err != nil {
		t.Fatal(err)
	}
	r := out.(Comments)
	// The reply to the first comment comes after it.
	if len(r.Comments) != 3 || r.Next != 0 || r.Comments[0].FromPage || !r.Comments[2].FromPage ||
		r.Comments[1].Text != "Still broken" || r.Comments[1].ReplyTo != "urn:li:comment:(urn:li:activity:5,6)" ||
		r.Comments[2].ReplyTo != "urn:li:comment:(urn:li:activity:5,6)" {
		t.Fatalf("comments = %+v", r)
	}

	if _, err := call(t, a, "comment", `{"post":"urn:li:share:1","text":"Thanks!"}`); err != nil {
		t.Fatal(err)
	}
	sent := f.sent["POST /rest/socialActions/urn%3Ali%3Ashare%3A1/comments"]
	if sent["actor"] != "urn:li:organization:42" || sent["object"] != "urn:li:share:1" || sent["parentComment"] != nil {
		t.Fatalf("sent %v", sent)
	}
	reply := "urn:li:comment:(urn:li:activity:5,6)"
	if _, err := call(t, a, "comment", `{"post":"urn:li:share:1","text":"Glad you like it","reply_to":"`+reply+`"}`); err != nil {
		t.Fatal(err)
	}
	sent = f.sent["POST /rest/socialActions/urn%3Ali%3Acomment%3A%28urn%3Ali%3Aactivity%3A5%2C6%29/comments"]
	if sent["parentComment"] != reply || sent["object"] != "urn:li:share:1" {
		t.Fatalf("reply sent %v (have %v)", sent, f.sent)
	}

	for _, bad := range []string{
		`{"post":"urn:li:share:7","text":"hi"}`,
		`{"post":"urn:li:share:1","text":""}`,
		`{"post":"urn:li:share:1","text":"hi","reply_to":"urn:li:comment:(x)"}`,
		`{"post":"urn:li:share:1","text":"` + strings.Repeat("x", 1251) + `"}`,
	} {
		if _, err := call(t, a, "comment", bad); err == nil {
			t.Errorf("%.60s passed", bad)
		}
	}
}

// An image from the agent's workspace is uploaded for the page, and posted
// with what it shows.
func TestPostImage(t *testing.T) {
	f, a := newFake(t)
	out, err := call(t, a, "create_post", `{"text":"Our chart","image":[{"name":"chart.png","data":"iVBORw=="}],"image_alt":"Sales by month"}`)
	if err != nil || out.(Post).ID != "urn:li:share:900" {
		t.Fatalf("create_post = %+v, %v", out, err)
	}
	if owner := f.sent["POST /rest/images"]["initializeUploadRequest"].(map[string]any)["owner"]; owner != "urn:li:organization:42" {
		t.Errorf("owner = %v", owner)
	}
	if f.uploaded == "" || f.uploadAuth != "Bearer tok" {
		t.Errorf("uploaded %q with %q", f.uploaded, f.uploadAuth)
	}
	media := f.sent["POST /rest/posts"]["content"].(map[string]any)["media"].(map[string]any)
	if media["id"] != "urn:li:image:C4D" || media["altText"] != "Sales by month" {
		t.Errorf("media = %v", media)
	}
	for args, want := range map[string]string{
		`{"text":"x","image":[{"name":"notes.txt","data":""}]}`:                             "not a JPEG",
		`{"text":"x","link":"https://acme.example/a","image":[{"name":"a.png","data":""}]}`: "not both",
		`{"text":"x","image":[{"name":"a.png","data":""},{"name":"b.png","data":""}]}`:      "one image",
	} {
		if _, err := call(t, a, "create_post", args); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", args, err, want)
		}
	}
}
