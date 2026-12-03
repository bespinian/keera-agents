package github

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bespinian/keera-agents/internal/connectors"
)

type fake struct {
	srv   *httptest.Server
	posts map[string]map[string]any
	// logs is where GitHub sends a job's log, on another server.
	logs string
	// deleted are the paths DELETE was asked for.
	deleted []string
}

func newFake(t *testing.T) (*fake, *Adapter) {
	f := &fake{posts: map[string]map[string]any{}}
	mux := http.NewServeMux()
	reply := func(body string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "Bearer tok" {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"message":"Bad credentials"}`))
				return
			}
			if r.Method == http.MethodPost || r.Method == http.MethodPatch {
				var in map[string]any
				_ = json.NewDecoder(r.Body).Decode(&in)
				f.posts[r.Method+" "+r.URL.Path] = in
				if r.Method == http.MethodPost {
					f.posts[r.URL.Path] = in
					w.WriteHeader(http.StatusCreated)
				}
			}
			if r.Method == http.MethodDelete {
				f.deleted = append(f.deleted, r.URL.Path)
			}
			_, _ = w.Write([]byte(body))
		}
	}
	mux.HandleFunc("GET /api/user", reply(`{"login":"keera-bot"}`))
	mux.HandleFunc("GET /api/repos/acme/web", reply(
		`{"full_name":"acme/web","default_branch":"main","html_url":"https://github.com/acme/web","private":true,"permissions":{"push":true}}`))
	mux.HandleFunc("GET /api/repos/acme/docs", reply(`{"full_name":"acme/docs","permissions":{"push":false}}`))
	mux.HandleFunc("GET /api/repos/acme/web/issues", reply(`[
		{"number":2,"title":"Fix login","body":"long","state":"open","user":{"login":"ada"},"labels":[{"name":"bug"}]},
		{"number":3,"title":"A pull request","state":"open","pull_request":{}}]`))
	mux.HandleFunc("GET /api/repos/acme/web/issues/2", reply(`{"number":2,"title":"Fix login","body":"It fails.","state":"open"}`))
	mux.HandleFunc("GET /api/repos/acme/web/issues/2/comments", reply(`[{"body":"Me too","user":{"login":"bob"}}]`))
	mux.HandleFunc("GET /api/repos/acme/web/pulls/3", reply(`{"number":3,"title":"PR","state":"open","head":{"ref":"keera/fix","sha":"abc"}}`))
	mux.HandleFunc("POST /api/repos/acme/web/issues", reply(`{"number":10,"title":"Flaky","state":"open","body":"long"}`))
	mux.HandleFunc("PATCH /api/repos/acme/web/issues/2", reply(`{}`))
	mux.HandleFunc("POST /api/repos/acme/web/issues/2/labels", reply(`[]`))
	mux.HandleFunc("DELETE /api/repos/acme/web/issues/2/labels/bug", reply(``))
	mux.HandleFunc("DELETE /api/repos/acme/web/issues/2/labels/gone", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"message":"Label does not exist"}`))
	})
	mux.HandleFunc("POST /api/repos/acme/web/pulls/3/reviews", reply(`{}`))
	mux.HandleFunc("GET /api/repos/acme/web/commits/abc/check-runs", reply(`{"check_runs":[
		{"id":54,"name":"lint","status":"completed","conclusion":"success"},
		{"id":55,"name":"test","status":"completed","conclusion":"failure","html_url":"https://github.com/acme/web/runs/55"}]}`))
	mux.HandleFunc("GET /api/repos/acme/web/commits/abc/status", reply(`{"statuses":[{"context":"deploy/preview","state":"pending"}]}`))
	mux.HandleFunc("GET /api/repos/acme/web/actions/jobs/55/logs", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		http.Redirect(w, r, f.logs+"/log?sig=1", http.StatusFound)
	})
	mux.HandleFunc("GET /api/repos/acme/web/issues/3/comments", reply(`[{"body":"Thanks","user":{"login":"ada"},"created_at":"2026-11-03T10:00:00Z"}]`))
	mux.HandleFunc("GET /api/repos/acme/web/pulls/3/comments", reply(`[{"body":"Rename this","user":{"login":"bob"},
		"created_at":"2026-11-02T10:00:00Z","path":"login.go","line":null,"original_line":12}]`))
	mux.HandleFunc("GET /api/repos/acme/web/pulls/3/reviews", reply(`[
		{"body":"","user":{"login":"bob"},"state":"COMMENTED","submitted_at":"2026-11-02T10:00:00Z"},
		{"body":"Almost","user":{"login":"bob"},"state":"CHANGES_REQUESTED","submitted_at":"2026-11-02T10:01:00Z"}]`))
	mux.HandleFunc("POST /api/repos/acme/web/issues/2/comments", reply(`{}`))
	mux.HandleFunc("POST /api/repos/acme/web/pulls", reply(
		`{"number":4,"title":"Fix login","state":"open","html_url":"https://github.com/acme/web/pull/4","head":{"ref":"keera/fix-login"}}`))
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected %s %s", r.Method, r.URL)
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"message":"Not Found"}`))
	})
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	a := New(connectors.Options{Endpoints: map[string]string{"api": f.srv.URL + "/api", "git": "https://git.test"}})
	return f, a
}

func conn(token string) connectors.Connection {
	return connectors.Connection{Kind: connectors.GitHub, Secrets: map[string]string{"token": token}}
}

func TestCheck(t *testing.T) {
	_, a := newFake(t)
	ctx := context.Background()
	if err := a.Check(ctx, conn("tok")); err != nil {
		t.Fatal(err)
	}
	if err := a.Check(ctx, conn("wrong")); err == nil || !strings.Contains(err.Error(), "does not accept the token") {
		t.Fatalf("wrong token: %v", err)
	}
	if err := a.Check(ctx, conn("")); err == nil {
		t.Fatal("no token passed")
	}
	bad := conn("tok")
	bad.Config = map[string]string{"base_url": "http://github.example.com"}
	if err := a.Check(ctx, bad); err == nil || !strings.Contains(err.Error(), "https://") {
		t.Fatalf("plain http enterprise URL: %v", err)
	}
}

func TestRepo(t *testing.T) {
	_, a := newFake(t)
	ctx := context.Background()
	r, err := a.Repo(ctx, conn("tok"), " acme/web.git ")
	if err != nil || r.Path != "acme/web" || r.DefaultBranch != "main" {
		t.Fatalf("Repo = %+v, %v", r, err)
	}
	if _, err := a.Repo(ctx, conn("tok"), "acme/docs"); err == nil || !strings.Contains(err.Error(), "not push") {
		t.Fatalf("read-only repo: %v", err)
	}
	for _, bad := range []string{"acme", "acme/web/extra", "../etc", "acme/..", "acme/we b"} {
		if _, err := a.Repo(ctx, conn("tok"), bad); err == nil {
			t.Errorf("%q passed", bad)
		}
	}
}

func TestRemote(t *testing.T) {
	_, a := newFake(t)
	r, err := a.Remote(context.Background(), conn("tok"), "acme/web")
	if err != nil || r.URL != "https://git.test/acme/web.git" || r.User != "x-access-token" || r.Password != "tok" {
		t.Fatalf("Remote = %+v, %v", r, err)
	}
	enterprise := conn("tok")
	enterprise.Config = map[string]string{"base_url": "https://github.example.com/"}
	if r, _ := a.Remote(context.Background(), enterprise, "acme/web"); r.URL != "https://github.example.com/acme/web.git" {
		t.Fatalf("enterprise remote = %s", r.URL)
	}
}

func TestIssues(t *testing.T) {
	f, a := newFake(t)
	ctx := context.Background()
	list, err := a.Issues(ctx, conn("tok"), "acme/web", "open", false)
	if err != nil || len(list) != 1 || list[0].Number != 2 || list[0].Body != "" || list[0].Labels[0] != "bug" {
		t.Fatalf("Issues = %+v, %v", list, err)
	}
	i, err := a.Issue(ctx, conn("tok"), "acme/web", 2, false)
	if err != nil || i.Body != "It fails." || len(i.Comments) != 1 || i.Comments[0].Author != "bob" {
		t.Fatalf("Issue = %+v, %v", i, err)
	}
	pr, err := a.Issue(ctx, conn("tok"), "acme/web", 3, true)
	if err != nil || !pr.Change || pr.Branch != "keera/fix" {
		t.Fatalf("pull request = %+v, %v", pr, err)
	}
	// A pull request's reviews and comments on its code come with it, in
	// order; a review that only holds code comments adds nothing.
	want := []connectors.Comment{
		{Author: "bob", Body: "Rename this", At: time.Date(2026, 11, 2, 10, 0, 0, 0, time.UTC), Path: "login.go", Line: 12},
		{Author: "bob", Body: "Almost", At: time.Date(2026, 11, 2, 10, 1, 0, 0, time.UTC), Review: "changes requested"},
		{Author: "ada", Body: "Thanks", At: time.Date(2026, 11, 3, 10, 0, 0, 0, time.UTC)},
	}
	if !slices.Equal(pr.Comments, want) {
		t.Fatalf("pull request comments = %+v", pr.Comments)
	}
	if err := a.Comment(ctx, conn("tok"), "acme/web", 2, false, "Fixed"); err != nil {
		t.Fatal(err)
	}
	if got := f.posts["/api/repos/acme/web/issues/2/comments"]["body"]; got != "Fixed" {
		t.Fatalf("comment body = %v", got)
	}
}

func TestOpenChange(t *testing.T) {
	f, a := newFake(t)
	out, err := a.OpenChange(context.Background(), conn("tok"), "acme/web", connectors.Change{
		Branch: "keera/fix-login", Base: "main", Title: "Fix login", Body: "Closes #2", Draft: true,
	})
	if err != nil || out.Number != 4 || !out.Change || out.WebURL == "" {
		t.Fatalf("OpenChange = %+v, %v", out, err)
	}
	sent := f.posts["/api/repos/acme/web/pulls"]
	if sent["head"] != "keera/fix-login" || sent["base"] != "main" || sent["draft"] != true || sent["body"] != "Closes #2" {
		t.Fatalf("sent %v", sent)
	}
}

// A person's token is used for the API and for git, and errors name their
// account.
func TestPerUser(t *testing.T) {
	_, a := newFake(t)
	ctx := context.Background()
	user := connectors.Connection{
		Kind: connectors.GitHub, PerUser: true, Token: "tok", Account: "ada",
		Config: map[string]string{"client_id": "Iv1.x"}, Secrets: map[string]string{"client_secret": "pw"},
	}
	if r, err := a.Repo(ctx, user, "acme/web"); err != nil || r.DefaultBranch != "main" {
		t.Fatalf("Repo = %+v, %v", r, err)
	}
	if _, err := a.Repo(ctx, user, "acme/docs"); err == nil || !strings.Contains(err.Error(), "ada may read") {
		t.Errorf("no push: %v", err)
	}
	if r, err := a.Remote(ctx, user, "acme/web"); err != nil || r.Password != "tok" {
		t.Errorf("Remote = %+v, %v", r, err)
	}
	user.Config["base_url"] = "https://ghe.example"
	u, err := a.SignInURL(user, "https://k/cb", "st", "ch")
	if err != nil || !strings.HasPrefix(u, "https://ghe.example/login/oauth/authorize?") {
		t.Errorf("SignInURL = %s, %v", u, err)
	}
	user.Token = ""
	if _, err := a.Remote(ctx, user, "acme/web"); err == nil {
		t.Error("a remote for nobody")
	}
}

// A busy repository's newest items can all be pull requests, and a long
// thread's newest comments are on its last page.
func TestIssuesBusy(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/repos/acme/busy/issues", func(w http.ResponseWriter, r *http.Request) {
		var items []string
		if r.URL.Query().Get("page") == "1" {
			for i := range 100 {
				items = append(items, fmt.Sprintf(`{"number":%d,"pull_request":{}}`, 1000+i))
			}
		} else {
			items = append(items, `{"number":7,"title":"Old bug","state":"open"}`, `{"number":8,"pull_request":{}}`)
		}
		_, _ = w.Write([]byte("[" + strings.Join(items, ",") + "]"))
	})
	mux.HandleFunc("GET /api/repos/acme/busy/issues/7", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"number":7,"title":"Old bug","state":"open","comments":150}`))
	})
	mux.HandleFunc("GET /api/repos/acme/busy/issues/7/comments", func(w http.ResponseWriter, r *http.Request) {
		first := map[string]int{"1": 1, "2": 101}[r.URL.Query().Get("page")]
		var items []string
		for n := first; first > 0 && n < first+100 && n <= 150; n++ {
			items = append(items, fmt.Sprintf(`{"body":"c%d"}`, n))
		}
		_, _ = w.Write([]byte("[" + strings.Join(items, ",") + "]"))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	a := New(connectors.Options{Endpoints: map[string]string{"api": srv.URL + "/api"}})
	ctx := context.Background()
	list, err := a.Issues(ctx, conn("tok"), "acme/busy", "open", false)
	if err != nil || len(list) != 1 || list[0].Number != 7 {
		t.Fatalf("Issues = %+v, %v", list, err)
	}
	i, err := a.Issue(ctx, conn("tok"), "acme/busy", 7, false)
	if err != nil || len(i.Comments) != maxComments || i.Comments[0].Body != "c51" || i.Comments[99].Body != "c150" {
		t.Fatalf("Issue = %d comments, %v", len(i.Comments), err)
	}
}

// Issues are opened and changed, pull requests reviewed, and a failed
// check's log read from where GitHub keeps it, without the token.
func TestWork(t *testing.T) {
	f, _ := newFake(t)
	logs := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			t.Error("the token went to the log's server")
		}
		_, _ = w.Write([]byte("\x1b[32mok\x1b[0m setup\r\n--- FAIL: TestLogin\n"))
	}))
	t.Cleanup(logs.Close)
	f.logs = logs.URL
	a := New(connectors.Options{HTTP: logs.Client(), Endpoints: map[string]string{"api": f.srv.URL + "/api", "git": "https://git.test"}})
	ctx := context.Background()

	title, labels := "Flaky", []string{"bug"}
	i, err := a.CreateIssue(ctx, conn("tok"), "acme/web", connectors.IssueEdit{Title: &title, AddLabels: labels, Assignees: &[]string{"ada"}})
	if err != nil || i.Number != 10 || i.Body != "" {
		t.Fatalf("CreateIssue = %+v, %v", i, err)
	}
	if got := f.posts["/api/repos/acme/web/issues"]; got["title"] != "Flaky" || got["labels"].([]any)[0] != "bug" || got["assignees"].([]any)[0] != "ada" {
		t.Errorf("created %v", got)
	}

	_, err = a.EditIssue(ctx, conn("tok"), "acme/web", 2, false, connectors.IssueEdit{
		State: "closed", AddLabels: []string{"fixed"}, RemoveLabels: []string{"bug", "gone"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := f.posts["PATCH /api/repos/acme/web/issues/2"]; got["state"] != "closed" || len(got) != 1 {
		t.Errorf("patched %v", got)
	}
	if got := f.posts["/api/repos/acme/web/issues/2/labels"]; got["labels"].([]any)[0] != "fixed" {
		t.Errorf("labels %v", got)
	}
	// A label it did not have is no error.
	if len(f.deleted) != 1 {
		t.Errorf("deleted %v", f.deleted)
	}

	if err := a.Review(ctx, conn("tok"), "acme/web", 3, "request_changes", "Rename it."); err != nil {
		t.Fatal(err)
	}
	if got := f.posts["/api/repos/acme/web/pulls/3/reviews"]; got["event"] != "REQUEST_CHANGES" || got["body"] != "Rename it." {
		t.Errorf("review %v", got)
	}
	if err := a.Review(ctx, conn("tok"), "acme/web", 3, "comment", " "); err == nil {
		t.Error("an empty comment passed")
	}

	c, err := a.Checks(ctx, conn("tok"), "acme/web", "", 3)
	if err != nil {
		t.Fatal(err)
	}
	if c.Commit != "abc" || c.State != "failure" || len(c.Checks) != 3 || c.Checks[1].Log != "ok setup\n--- FAIL: TestLogin\n" ||
		c.Checks[0].Log != "" || c.Checks[2].State != "pending" {
		t.Fatalf("Checks = %+v", c)
	}
}
