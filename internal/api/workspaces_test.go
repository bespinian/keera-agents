package api

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bespinian/keera-agents/internal/store"
)

// edKey is an ed25519 public key line, made the way ssh-keygen makes one.
func edKey(comment string) string {
	typ := "ssh-ed25519"
	blob := binary.BigEndian.AppendUint32(nil, uint32(len(typ)))
	blob = append(blob, typ...)
	blob = binary.BigEndian.AppendUint32(blob, 32)
	blob = append(blob, make([]byte, 32)...)
	return strings.TrimSpace(typ + " " + base64.StdEncoding.EncodeToString(blob) + " " + comment)
}

func TestParsePublicKey(t *testing.T) {
	line, comment, fp, err := parsePublicKey("  " + edKey("ada@laptop") + "\n")
	if err != nil {
		t.Fatal(err)
	}
	if line != edKey("ada@laptop") || comment != "ada@laptop" || !strings.HasPrefix(fp, "SHA256:") {
		t.Errorf("line %q, comment %q, fingerprint %q", line, comment, fp)
	}
	for name, in := range map[string]string{
		"empty":         "",
		"private key":   "-----BEGIN OPENSSH PRIVATE KEY-----",
		"two keys":      edKey("a") + "\n" + edKey("b"),
		"unknown type":  "ssh-dss AAAAB3NzaC1kc3M=",
		"not base64":    "ssh-ed25519 !!!",
		"type mismatch": "ssh-rsa " + strings.Fields(edKey(""))[1],
		"with options":  `command="ls" ` + edKey(""),
	} {
		if _, _, _, err := parsePublicKey(in); err == nil {
			t.Errorf("%s: accepted %q", name, in)
		}
	}
}

func TestConnectLogNotesOncePerHour(t *testing.T) {
	var l connectLog
	now := time.Now()
	if !l.first("wks_1|web", now) || l.first("wks_1|web", now.Add(time.Minute)) {
		t.Fatal("a second connection within the hour was noted")
	}
	if !l.first("wks_1|ssh", now) || !l.first("wks_1|web", now.Add(61*time.Minute)) {
		t.Fatal("another port, or the next hour, was not noted")
	}
}

func TestOnlyTheOwnerChangesAWorkspaceImage(t *testing.T) {
	s := &Server{}
	ws := store.Agent{
		Kind: store.KindWorkspace, Name: "dev", OwnerID: "usr_ada", OwnerEmail: "ada@example.ch",
		Experience: store.ExperienceTerminal, Access: store.AccessOwner,
		Image: "registry/workspace:1",
	}
	admin := Principal{UserID: "usr_root", CanAdminOrg: true}
	owner := Principal{UserID: "usr_ada", CanAdminOrg: true}
	image := func(s string) workspaceInput { return workspaceInput{Image: &s} }

	a := ws
	if err := s.applyWorkspace(context.Background(), admin, &a, image("evil/image:1")); err == nil {
		t.Fatal("an administrator changed someone else's image")
	}
	a = ws
	if err := s.applyWorkspace(context.Background(), admin, &a, image(" registry/workspace:1 ")); err != nil {
		t.Fatalf("the same image was refused: %v", err)
	}
	a = ws
	if err := s.applyWorkspace(context.Background(), owner, &a, image("registry/workspace:2")); err != nil ||
		a.Image != "registry/workspace:2" {
		t.Fatalf("the owner could not change it: %v, %q", err, a.Image)
	}
}

func TestDialFrontFollowsNoRedirect(t *testing.T) {
	var reached atomic.Bool
	inside := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached.Store(true)
		_, _ = io.WriteString(w, "secret")
	}))
	defer inside.Close()
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, inside.URL, http.StatusFound)
	}))
	defer front.Close()

	_, err := (&Server{}).dialFront(t.Context(), strings.TrimPrefix(front.URL, "http://"), "s", "7681")
	if err == nil || strings.Contains(err.Error(), "secret") {
		t.Fatalf("err = %v", err)
	}
	if reached.Load() {
		t.Error("the redirect was followed")
	}
}

func TestShellArg(t *testing.T) {
	for in, want := range map[string]string{
		"api":       "api",
		"my-ws_2.0": "my-ws_2.0",
		"my space":  "'my space'",
		"it's":      `'it'\''s'`,
		"":          "''",
		"$(rm -rf)": "'$(rm -rf)'",
	} {
		if got := shellArg(in); got != want {
			t.Errorf("shellArg(%q) = %s, want %s", in, got, want)
		}
	}
}

// A workspace chooses its MCP servers as an agent does, checked with the
// gateway; left out keeps them.
func TestWorkspaceMCPServers(t *testing.T) {
	s := catalogServer(t)
	for _, c := range []struct {
		name, body string
		want       []string
		fails      string
	}{
		{"left out", `{}`, nil, ""},
		{"some", `{"mcp_servers":["jira"]}`, []string{"jira"}, ""},
		{"none", `{"mcp_servers":[]}`, []string{}, ""},
		{"one it does not have", `{"mcp_servers":["nope"]}`, nil, `MCP server "nope"`},
	} {
		var in workspaceInput
		if err := json.Unmarshal([]byte(c.body), &in); err != nil {
			t.Fatal(err)
		}
		a := store.Agent{
			Kind: store.KindWorkspace, Name: "dev", OwnerID: "usr_ada", Access: store.AccessOwner,
			Experience: store.ExperienceTerminal, ProjectID: "prj_big", Model: "keera-speed",
		}
		err := s.applyWorkspace(t.Context(), admin, &a, in)
		switch {
		case c.fails == "" && err != nil:
			t.Errorf("%s: %v", c.name, err)
		case c.fails != "" && (err == nil || !strings.Contains(err.Error(), c.fails)):
			t.Errorf("%s: %v, want %q", c.name, err, c.fails)
		case c.fails == "" && ((a.MCPServers == nil) != (c.want == nil) || !slices.Equal(a.MCPServers, c.want)):
			t.Errorf("%s: servers %#v, want %#v", c.name, a.MCPServers, c.want)
		}
	}
}
