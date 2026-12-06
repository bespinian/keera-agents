package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/bespinian/keera-agents/internal/gateway"
	"github.com/bespinian/keera-agents/internal/store"
)

var (
	admin    = Principal{UserID: "usr_root", Email: "root@acme.ch", OrgID: "org_a", CanAdminOrg: true}
	operator = Principal{UserID: "usr_op", Email: "op@keera.ch", OrgID: "org_a", Role: "operator", Unrestricted: true}
	owner    = Principal{UserID: "usr_ada", Email: "ada@acme.ch", OrgID: "org_a"}
	member   = Principal{UserID: "usr_bob", Email: "bob@acme.ch", OrgID: "org_a"}
	outsider = Principal{UserID: "usr_eve", Email: "eve@bravo.ch", OrgID: "org_b", CanAdminOrg: true}
)

func TestOnlyTheOwnerAndAdministratorsEditAnAgent(t *testing.T) {
	a := store.Agent{OrgID: "org_a", OwnerID: "usr_ada"}
	for _, tc := range []struct {
		name string
		p    Principal
		want bool
	}{
		{"owner", owner, true},
		{"administrator", admin, true},
		{"operator", operator, true},
		{"member", member, false},
	} {
		if got := canEdit(tc.p, a); got != tc.want {
			t.Errorf("%s: canEdit = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestWhoSeesATask(t *testing.T) {
	asked := store.Task{OrgID: "org_a", RequestedByID: "usr_bob", RequestedBy: "bob@acme.ch", AgentOwnerID: "usr_ada"}
	// A chat message from someone the gateway did not know has an email
	// only.
	byEmail := store.Task{OrgID: "org_a", RequestedBy: "bob@acme.ch", AgentOwnerID: "usr_ada"}
	others := store.Task{OrgID: "org_a", RequestedByID: "usr_cy", RequestedBy: "cy@acme.ch", AgentOwnerID: "usr_ada"}
	for _, tc := range []struct {
		name string
		p    Principal
		t    store.Task
		want bool
	}{
		{"who asked", member, asked, true},
		{"who asked, by email", member, byEmail, true},
		{"the agent's owner", owner, others, true},
		{"an administrator", admin, others, true},
		{"another member", member, others, false},
		{"an administrator of another organisation", outsider, asked, false},
	} {
		if got := canSeeTask(tc.p, tc.t); got != tc.want {
			t.Errorf("%s: canSeeTask = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestVisibleToNarrowsOnlyMembers(t *testing.T) {
	q := store.TaskQuery{OrgID: "org_a"}
	if got := visibleTo(admin, q); got.ViewerID != "" || got.ViewerEmail != "" {
		t.Errorf("an administrator's query was narrowed: %+v", got)
	}
	if got := visibleTo(member, q); got.ViewerID != "usr_bob" || got.ViewerEmail != "bob@acme.ch" {
		t.Errorf("a member's query was not narrowed: %+v", got)
	}
}

func TestOnlyTheOwnerConnectsToAWorkspace(t *testing.T) {
	ws := store.Agent{Kind: store.KindWorkspace, OrgID: "org_a", OwnerID: "usr_ada"}
	if v := viewWorkspace(owner, ws); !v.CanEdit || !v.CanConnect {
		t.Errorf("owner: %+v", v)
	}
	if v := viewWorkspace(admin, ws); !v.CanEdit || v.CanConnect {
		t.Errorf("administrator: can edit %v, can connect %v", v.CanEdit, v.CanConnect)
	}
}

func TestAgentViewSaysWhoMayGiveWork(t *testing.T) {
	a := store.Agent{OrgID: "org_a", OwnerID: "usr_ada", OwnerEmail: "ada@acme.ch", Name: "Scout", Access: store.AccessOwner}
	if v := viewAgent(member, a, store.AgentLoad{}, 0); v.CanEdit || v.CanGive {
		t.Errorf("a member, on an agent for its owner only: %+v", v)
	}
	// An administrator changes it, but gives it work only as its rule
	// says.
	if v := viewAgent(admin, a, store.AgentLoad{}, 0); !v.CanEdit || v.CanGive {
		t.Errorf("an administrator: can edit %v, can give %v", v.CanEdit, v.CanGive)
	}
	a.Access, a.AllowedEmails = store.AccessPeople, []string{"bob@acme.ch"}
	if v := viewAgent(member, a, store.AgentLoad{}, 0); !v.CanGive {
		t.Error("a member on the list may not give work")
	}
}

// The gateway key id links to the key in Keera Gateway, which only those who
// may change the agent see there.
func TestOnlyEditorsGetTheGatewayKeyID(t *testing.T) {
	a := store.Agent{OrgID: "org_a", OwnerID: "usr_ada", GatewayKeyID: "key_1"}
	for _, tc := range []struct {
		name string
		p    Principal
		want string
	}{
		{"owner", owner, "key_1"},
		{"administrator", admin, "key_1"},
		{"member", member, ""},
	} {
		if got := viewAgent(tc.p, a, store.AgentLoad{}, 0).GatewayKeyID; got != tc.want {
			t.Errorf("%s: agent key id = %q, want %q", tc.name, got, tc.want)
		}
	}
	a.Kind = store.KindWorkspace
	if got := viewWorkspace(owner, a).GatewayKeyID; got != "key_1" {
		t.Errorf("workspace owner: key id = %q, want key_1", got)
	}
}

// An operator views any organisation the gateway has; anyone else only their
// own, and naming another is refused rather than ignored.
func TestViewOrg(t *testing.T) {
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/control/v1/orgs" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{"data":[{"id":"org_a","name":"A"},{"id":"org_b","name":"Bank B"}]}`))
	}))
	defer gw.Close()
	s := testServer(t)
	s.gw = gateway.New(gw.URL, "")

	member := Principal{Token: "t1", UserID: "usr_m", OrgID: "org_a", Role: "member"}
	op := Principal{Token: "t2", UserID: "usr_op", OrgID: "org_a", Role: "operator", Unrestricted: true}
	for _, tc := range []struct {
		name    string
		p       Principal
		orgID   string
		status  int
		wantOrg string
	}{
		{"a member, own", member, "org_a", 0, "org_a"},
		{"a member, none", member, "", 0, "org_a"},
		{"a member, another", member, "org_b", http.StatusForbidden, ""},
		{"an operator, another", op, "org_b", 0, "org_b"},
		{"an operator, unknown", op, "org_x", http.StatusNotFound, ""},
	} {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("GET", "/api/v1/agents?"+url.Values{"org_id": {tc.orgID}}.Encode(), nil)
		p := tc.p
		err := s.viewOrg(r, &p)
		ok := err == nil
		s.answer(w, err)
		switch {
		case tc.status != 0 && (ok || w.Code != tc.status):
			t.Errorf("%s: ok %v, %d; want %d", tc.name, ok, w.Code, tc.status)
		case tc.status == 0 && (!ok || p.OrgID != tc.wantOrg):
			t.Errorf("%s: ok %v, in %q; want %q", tc.name, ok, p.OrgID, tc.wantOrg)
		}
	}
	if p := op; s.viewOrg(httptest.NewRequest("GET", "/?org_id=org_b", nil), &p) != nil || p.OrgName != "Bank B" {
		t.Errorf("an operator in org_b sees the name %q", p.OrgName)
	}
}

// Each replica caches who a sign-in is. After a switch on one, another must
// not go on serving the organisation the person left.
func TestASwitchReachesEveryReplica(t *testing.T) {
	org := "org_a"
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/control/v1/me":
			_, _ = fmt.Fprintf(w, `{"user_id":"usr_1","role":"admin","org_id":%q}`, org)
		case "/control/v1/me/org":
			org = "org_b"
			_, _ = w.Write([]byte(`{}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer gw.Close()
	one, two := testServer(t), testServer(t)
	one.gw, two.gw = gateway.New(gw.URL, ""), gateway.New(gw.URL, "")

	rec := httptest.NewRecorder()
	if err := one.setSession(rec, session{Token: "tok", Expires: time.Now().Add(time.Hour).Unix(), Org: "org_a"}); err != nil {
		t.Fatal(err)
	}
	cookie := rec.Result().Cookies()[0]
	inOrg := func(s *Server) string {
		var got string
		h := s.signedIn(func(w http.ResponseWriter, r *http.Request, p Principal) error {
			got = p.OrgID
			return nil
		})
		r := httptest.NewRequest("GET", "/api/v1/agents", nil)
		r.AddCookie(cookie)
		h.ServeHTTP(httptest.NewRecorder(), r)
		return got
	}
	if got := inOrg(two); got != "org_a" {
		t.Fatalf("before the switch, in %q", got)
	}

	r := httptest.NewRequest("POST", "/api/v1/me/org", strings.NewReader(`{"org_id":"org_b"}`))
	r.Header.Set("X-CSRF-Token", csrfFor("tok"))
	r.AddCookie(cookie)
	rec = httptest.NewRecorder()
	one.signedIn(one.switchOrg).ServeHTTP(rec, r)
	if rec.Code != http.StatusOK || len(rec.Result().Cookies()) == 0 {
		t.Fatalf("switch: %d, %s", rec.Code, rec.Body)
	}
	cookie = rec.Result().Cookies()[0]

	if got := inOrg(two); got != "org_b" {
		t.Errorf("the other replica still serves %q after the switch", got)
	}
}
